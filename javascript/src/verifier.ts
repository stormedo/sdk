import { base64url, compactVerify } from "jose";

import { verificationError } from "./errors.js";
import { parseTokenJson } from "./json.js";
import { getProjectJwksCache, type ProjectJwksCache } from "./jwks.js";
import type {
	AuthenticatedDelivery,
	AuthenticateDeliveryFromHeadersInput,
	AuthenticateDeliveryInput,
	DeliveryHeaders,
	DeliveryVerifierOptions,
	VerifiedDelivery,
	VerifyDeliveryFromHeadersInput,
	VerifyDeliveryInput,
} from "./types.js";

const MAX_TOKEN_BYTES = 16 * 1024;
const MAX_REQUEST_ID_BYTES = 255;
const CLOCK_TOLERANCE_SECONDS = 60;
const DEFAULT_ISSUER = "https://api.stormedo.com";
const BASE64URL = /^[A-Za-z0-9_-]+$/;
const BODY_DIGEST = /^[A-Za-z0-9_-]{43}$/;
const UTF8 = new TextEncoder();
const SIGNATURE_HEADER = "stormedo-signature";
const REQUEST_ID_HEADER = "stormedo-request-id";

interface AuthenticatedContext {
	readonly requestId: string;
	readonly projectId: string;
	readonly destination: string;
	readonly method: string;
	readonly issuedAt: Date;
	readonly expiresAt: Date;
	readonly bodyDigest: Uint8Array;
}

export class DeliveryVerifier {
	readonly #issuer: string;
	readonly #projectId: string;
	readonly #jwks: ProjectJwksCache;

	constructor(projectId: string, options: DeliveryVerifierOptions = {}) {
		const issuer = options.issuer ?? DEFAULT_ISSUER;
		if (typeof issuer !== "string" || issuer.length === 0) {
			throw new TypeError("issuer must not be empty.");
		}
		if (typeof projectId !== "string" || projectId.length === 0) {
			throw new TypeError("projectId must not be empty.");
		}
		const jwksUrl =
			options.jwksUrl ??
			`${issuer.replace(/\/+$/, "")}/projects/${encodeURIComponent(projectId)}/delivery-signing-keys/jwks.json`;
		this.#issuer = issuer;
		this.#projectId = projectId;
		this.#jwks = getProjectJwksCache(jwksUrl);
	}

	authenticateDelivery(input: AuthenticateDeliveryInput): Promise<AuthenticatedDelivery>;
	authenticateDelivery(
		input: AuthenticateDeliveryFromHeadersInput,
	): Promise<AuthenticatedDelivery>;
	async authenticateDelivery(
		input: AuthenticateDeliveryInput | AuthenticateDeliveryFromHeadersInput,
	): Promise<AuthenticatedDelivery> {
		const authenticated = await this.#authenticate(resolveInput(input));
		return {
			requestId: authenticated.requestId,
			projectId: authenticated.projectId,
			destination: authenticated.destination,
			method: authenticated.method,
			issuedAt: authenticated.issuedAt,
			expiresAt: authenticated.expiresAt,
			payloadIntegrity: "unchecked",
		};
	}

	verifyDelivery(input: VerifyDeliveryInput): Promise<VerifiedDelivery>;
	verifyDelivery(input: VerifyDeliveryFromHeadersInput): Promise<VerifiedDelivery>;
	async verifyDelivery(
		input: VerifyDeliveryInput | VerifyDeliveryFromHeadersInput,
	): Promise<VerifiedDelivery> {
		if (!(input.rawBody instanceof Uint8Array)) {
			throw new TypeError("rawBody must be a Uint8Array.");
		}
		const authenticated = await this.#authenticate(resolveInput(input));
		const body = new Uint8Array(input.rawBody.byteLength);
		body.set(input.rawBody);
		const calculatedDigest = new Uint8Array(
			await crypto.subtle.digest("SHA-256", body.buffer),
		);
		if (!constantTimeEqual(calculatedDigest, authenticated.bodyDigest)) {
			throw verificationError("body_mismatch");
		}

		return {
			requestId: authenticated.requestId,
			projectId: authenticated.projectId,
			destination: authenticated.destination,
			method: authenticated.method,
			issuedAt: authenticated.issuedAt,
			expiresAt: authenticated.expiresAt,
			payloadIntegrity: "verified",
		};
	}

	async #authenticate(input: AuthenticateDeliveryInput): Promise<AuthenticatedContext> {
		validateHeaders(input.signature, input.requestId);
		const parts = input.signature.split(".");
		if (parts.length !== 3) {
			throw verificationError("malformed_token");
		}
		const [protectedPart, claimsPart, signaturePart] = parts;
		if (
			protectedPart === undefined ||
			claimsPart === undefined ||
			signaturePart === undefined ||
			!isBase64UrlPart(protectedPart) ||
			!isBase64UrlPart(claimsPart) ||
			!isBase64UrlPart(signaturePart)
		) {
			throw verificationError("malformed_token");
		}

		const protectedHeader = parseTokenJson(decodePart(protectedPart));
		validateProtectedHeader(protectedHeader);
		const kid = protectedHeader.kid;
		if (typeof kid !== "string" || kid.length === 0) {
			throw verificationError("malformed_token");
		}

		const key = await this.#jwks.getKey(kid);
		let payload: Uint8Array;
		try {
			const verified = await compactVerify(input.signature, key, {
				algorithms: ["EdDSA"],
			});
			payload = verified.payload;
		} catch {
			throw verificationError("invalid_signature");
		}

		const claims = parseTokenJson(payload);
		return validateClaims(
			claims,
			input,
			this.#issuer,
			this.#projectId,
			Math.floor(Date.now() / 1_000),
		);
	}
}

function resolveInput(
	input: AuthenticateDeliveryInput | AuthenticateDeliveryFromHeadersInput,
): AuthenticateDeliveryInput {
	const candidate: {
		readonly headers?: unknown;
		readonly signature?: unknown;
		readonly requestId?: unknown;
	} = input;
	if (candidate.headers === undefined) {
		if (!("signature" in candidate) && !("requestId" in candidate)) {
			throw new TypeError("Pass either headers or signature and requestId.");
		}
		return input as AuthenticateDeliveryInput;
	}
	if (candidate.signature !== undefined || candidate.requestId !== undefined) {
		throw new TypeError("Pass either headers or signature and requestId, not both.");
	}
	const headers = candidate.headers as DeliveryHeaders;
	if (typeof headers !== "object" || headers === null) {
		throw new TypeError("headers must be a Headers object or a header record.");
	}
	return {
		signature: singleHeader(headers, SIGNATURE_HEADER),
		requestId: singleHeader(headers, REQUEST_ID_HEADER),
		expectedUrl: input.expectedUrl,
		method: input.method,
	};
}

function singleHeader(headers: DeliveryHeaders, name: string): string {
	const values: unknown[] = [];
	if (typeof headers.get === "function") {
		const value = (headers as Headers).get(name);
		if (value !== null) {
			values.push(value);
		}
	} else {
		for (const [key, value] of Object.entries(headers)) {
			if (key.toLowerCase() !== name || value === undefined) {
				continue;
			}
			if (Array.isArray(value)) {
				values.push(...value);
			} else {
				values.push(value);
			}
		}
	}
	if (values.length > 1) {
		throw verificationError("duplicated_header");
	}
	const value = values[0];
	if (typeof value !== "string" || value.length === 0) {
		throw verificationError("missing_header");
	}
	if (value.includes(",")) {
		throw verificationError("duplicated_header");
	}
	return value;
}

function validateHeaders(signature: string, requestId: string): void {
	if (typeof signature !== "string" || typeof requestId !== "string") {
		throw verificationError("missing_header");
	}
	if (signature.length === 0 || requestId.length === 0) {
		throw verificationError("missing_header");
	}
	if (UTF8.encode(signature).byteLength > MAX_TOKEN_BYTES) {
		throw verificationError("token_too_large");
	}
	if (UTF8.encode(requestId).byteLength > MAX_REQUEST_ID_BYTES) {
		throw verificationError("malformed_header");
	}
}

function validateProtectedHeader(header: Record<string, unknown>): void {
	if (header.alg !== "EdDSA") {
		throw verificationError("unsupported_algorithm");
	}
	if (header.typ !== "stormedo-delivery+jwt") {
		throw verificationError("unsupported_token_type");
	}
	if (
		"jku" in header ||
		"jwk" in header ||
		"x5u" in header ||
		"x5c" in header ||
		"crit" in header ||
		"b64" in header
	) {
		throw verificationError("malformed_token");
	}
}

function validateClaims(
	claims: Record<string, unknown>,
	input: AuthenticateDeliveryInput,
	issuer: string,
	projectId: string,
	now: number,
): AuthenticatedContext {
	const version = requiredInteger(claims, "ver");
	if (version !== 1) {
		throw verificationError("unsupported_profile_version");
	}
	const tokenIssuer = requiredString(claims, "iss");
	const tokenProject = requiredString(claims, "sub");
	const destination = requiredString(claims, "aud");
	const requestId = requiredString(claims, "jti");
	const issuedAt = requiredInteger(claims, "iat");
	const notBefore = requiredInteger(claims, "nbf");
	const expiresAt = requiredInteger(claims, "exp");
	const method = requiredString(claims, "method");
	const encodedBodyDigest = requiredString(claims, "body_sha256");

	if (tokenIssuer !== issuer) {
		throw verificationError("issuer_mismatch");
	}
	if (tokenProject !== projectId) {
		throw verificationError("project_mismatch");
	}
	if (destination !== input.expectedUrl) {
		throw verificationError("audience_mismatch");
	}
	if (
		typeof input.method !== "string" ||
		method !== input.method.toUpperCase()
	) {
		throw verificationError("method_mismatch");
	}
	if (requestId !== input.requestId) {
		throw verificationError("request_id_mismatch");
	}
	if (issuedAt > now + CLOCK_TOLERANCE_SECONDS || notBefore > now + CLOCK_TOLERANCE_SECONDS) {
		throw verificationError("token_not_yet_valid");
	}
	if (expiresAt <= now - CLOCK_TOLERANCE_SECONDS) {
		throw verificationError("token_expired");
	}

	const bodyDigest = decodeBodyDigest(encodedBodyDigest);
	const issuedAtDate = new Date(issuedAt * 1_000);
	const expiresAtDate = new Date(expiresAt * 1_000);
	if (Number.isNaN(issuedAtDate.getTime()) || Number.isNaN(expiresAtDate.getTime())) {
		throw verificationError("malformed_token");
	}

	return {
		requestId,
		projectId: tokenProject,
		destination,
		method,
		issuedAt: issuedAtDate,
		expiresAt: expiresAtDate,
		bodyDigest,
	};
}

function requiredString(claims: Record<string, unknown>, name: string): string {
	const value = claims[name];
	if (typeof value !== "string") {
		throw verificationError("malformed_token");
	}
	return value;
}

function requiredInteger(claims: Record<string, unknown>, name: string): number {
	const value = claims[name];
	if (typeof value !== "number" || !Number.isSafeInteger(value)) {
		throw verificationError("malformed_token");
	}
	return value;
}

function decodeBodyDigest(encoded: string): Uint8Array {
	if (!BODY_DIGEST.test(encoded)) {
		throw verificationError("malformed_body_digest");
	}
	let decoded: Uint8Array;
	try {
		decoded = base64url.decode(encoded);
	} catch {
		throw verificationError("malformed_body_digest");
	}
	if (decoded.byteLength !== 32) {
		throw verificationError("malformed_body_digest");
	}
	return decoded;
}

function decodePart(part: string): Uint8Array {
	try {
		return base64url.decode(part);
	} catch {
		throw verificationError("malformed_token");
	}
}

function isBase64UrlPart(part: string): boolean {
	return part.length > 0 && BASE64URL.test(part);
}

function constantTimeEqual(left: Uint8Array, right: Uint8Array): boolean {
	let difference = left.byteLength ^ right.byteLength;
	const length = Math.max(left.byteLength, right.byteLength);
	for (let index = 0; index < length; index += 1) {
		difference |= (left[index] ?? 0) ^ (right[index] ?? 0);
	}
	return difference === 0;
}
