import { base64url, importJWK } from "jose";

import { DeliveryVerificationError, verificationError } from "./errors.js";

const MAX_JWKS_BYTES = 64 * 1024;
const MAX_JWKS_KEYS = 8;
const JWKS_TIMEOUT_MS = 5_000;
const JWKS_REFRESH_COOLDOWN_MS = 30_000;
const MAX_SHARED_JWKS_CACHES = 128;
const BASE64URL = /^[A-Za-z0-9_-]+$/;

type VerificationKey = Awaited<ReturnType<typeof importJWK>>;

interface CachedKeySet {
	readonly keys: ReadonlyMap<string, VerificationKey>;
	readonly expiresAt: number;
	readonly generation: number;
	readonly etag?: string;
}

interface PublicJwk {
	readonly kty: "OKP";
	readonly crv: "Ed25519";
	readonly alg: "EdDSA";
	readonly use: "sig";
	readonly kid: string;
	readonly x: string;
}

const sharedCaches = new Map<string, ProjectJwksCache>();

export function getProjectJwksCache(url: string | URL): ProjectJwksCache {
	const validatedUrl = validateJwksUrl(url);
	const cacheKey = validatedUrl.href;
	const existing = sharedCaches.get(cacheKey);
	if (existing !== undefined) {
		sharedCaches.delete(cacheKey);
		sharedCaches.set(cacheKey, existing);
		return existing;
	}

	const cache = new ProjectJwksCache(validatedUrl);
	sharedCaches.set(cacheKey, cache);
	if (sharedCaches.size > MAX_SHARED_JWKS_CACHES) {
		const oldestCacheKey = sharedCaches.keys().next().value;
		if (oldestCacheKey !== undefined) {
			sharedCaches.delete(oldestCacheKey);
		}
	}
	return cache;
}

export class ProjectJwksCache {
	readonly #url: URL;
	#cached: CachedKeySet | undefined;
	#refreshing: Promise<CachedKeySet> | undefined;
	#generation = 0;
	#lastRefreshAttemptAt = Number.NEGATIVE_INFINITY;

	constructor(url: URL) {
		this.#url = url;
	}

	async getKey(kid: string): Promise<VerificationKey> {
		let keySet = await this.#currentKeySet();
		const cachedKey = keySet.keys.get(kid);
		if (cachedKey !== undefined) {
			return cachedKey;
		}

		if (this.#refreshing !== undefined) {
			keySet = await this.#refreshing;
		} else {
			if (Date.now() - this.#lastRefreshAttemptAt < JWKS_REFRESH_COOLDOWN_MS) {
				throw verificationError("unknown_signing_key");
			}
			const previousGeneration = keySet.generation;
			keySet = await this.#refresh(true, previousGeneration);
		}
		const refreshedKey = keySet.keys.get(kid);
		if (refreshedKey === undefined) {
			throw verificationError("unknown_signing_key");
		}
		return refreshedKey;
	}

	async #currentKeySet(): Promise<CachedKeySet> {
		if (this.#cached !== undefined && Date.now() < this.#cached.expiresAt) {
			return this.#cached;
		}
		return this.#refresh(false, this.#cached?.generation ?? 0);
	}

	async #refresh(
		force: boolean,
		previousGeneration: number,
	): Promise<CachedKeySet> {
		if (
			force &&
			this.#cached !== undefined &&
			this.#cached.generation > previousGeneration
		) {
			return this.#cached;
		}
		if (
			!force &&
			this.#cached !== undefined &&
			Date.now() < this.#cached.expiresAt
		) {
			return this.#cached;
		}
		if (this.#refreshing !== undefined) {
			return this.#refreshing;
		}

		const refresh = this.#fetchKeySet();
		this.#refreshing = refresh;
		try {
			return await refresh;
		} finally {
			if (this.#refreshing === refresh) {
				this.#refreshing = undefined;
			}
		}
	}

	async #fetchKeySet(): Promise<CachedKeySet> {
		this.#lastRefreshAttemptAt = Date.now();
		const headers = new Headers({ Accept: "application/json" });
		if (this.#cached?.etag !== undefined) {
			headers.set("If-None-Match", this.#cached.etag);
		}

		const controller = new AbortController();
		const timeout = setTimeout(() => controller.abort(), JWKS_TIMEOUT_MS);
		let response: Response | undefined;
		try {
			response = await fetch(this.#url, {
				headers,
				redirect: "error",
				signal: controller.signal,
			});
			const expiresAt = cacheExpiry(response.headers.get("cache-control"));
			if (response.status === 304) {
				if (this.#cached === undefined) {
					throw verificationError("invalid_jwks");
				}
				this.#cached = {
					...this.#cached,
					expiresAt,
					generation: this.#nextGeneration(),
				};
				return this.#cached;
			}
			if (!response.ok) {
				throw verificationError("jwks_unavailable");
			}

			const body = await readBoundedBody(response);
			const keys = await parseKeySet(body);
			const etag = response.headers.get("etag");
			this.#cached = {
				keys,
				expiresAt,
				generation: this.#nextGeneration(),
				...(etag === null ? {} : { etag }),
			};
			return this.#cached;
		} catch (error) {
			if (error instanceof DeliveryVerificationError) {
				throw error;
			}
			throw verificationError("jwks_unavailable");
		} finally {
			controller.abort();
			clearTimeout(timeout);
			if (response?.body) {
				await response.body.cancel().catch(() => {});
			}
		}
	}

	#nextGeneration(): number {
		this.#generation += 1;
		return this.#generation;
	}
}

export function validateJwksUrl(url: string | URL): URL {
	let parsed: URL;
	try {
		parsed = new URL(url);
	} catch {
		throw new TypeError("jwksUrl must be an absolute URL.");
	}
	if (
		parsed.username.length > 0 ||
		parsed.password.length > 0 ||
		parsed.search.length > 0 ||
		parsed.hash.length > 0
	) {
		throw new TypeError(
			"jwksUrl must not include credentials, a query, or a fragment.",
		);
	}

	if (parsed.protocol === "https:") {
		return parsed;
	}
	if (parsed.protocol === "http:" && isLoopbackHost(parsed.hostname)) {
		return parsed;
	}
	throw new TypeError(
		"jwksUrl must use HTTPS except for loopback development.",
	);
}

async function parseKeySet(
	body: Uint8Array,
): Promise<ReadonlyMap<string, VerificationKey>> {
	let decoded: unknown;
	try {
		decoded = JSON.parse(
			new TextDecoder("utf-8", { fatal: true }).decode(body),
		);
	} catch {
		throw verificationError("invalid_jwks");
	}

	if (!isObject(decoded) || !Array.isArray(decoded.keys)) {
		throw verificationError("invalid_jwks");
	}
	if (decoded.keys.length > MAX_JWKS_KEYS) {
		throw verificationError("invalid_jwks");
	}

	const keys = new Map<string, VerificationKey>();
	for (const candidate of decoded.keys) {
		const jwk = parsePublicJwk(candidate);
		if (keys.has(jwk.kid)) {
			throw verificationError("invalid_jwks");
		}
		try {
			keys.set(jwk.kid, await importJWK(jwk, "EdDSA"));
		} catch {
			throw verificationError("invalid_jwks");
		}
	}
	return keys;
}

function parsePublicJwk(value: unknown): PublicJwk {
	if (
		!isObject(value) ||
		value.kty !== "OKP" ||
		value.crv !== "Ed25519" ||
		value.alg !== "EdDSA" ||
		value.use !== "sig" ||
		typeof value.kid !== "string" ||
		value.kid.length === 0 ||
		typeof value.x !== "string" ||
		!BASE64URL.test(value.x) ||
		"d" in value
	) {
		throw verificationError("invalid_jwks");
	}

	let publicKey: Uint8Array;
	try {
		publicKey = base64url.decode(value.x);
	} catch {
		throw verificationError("invalid_jwks");
	}
	if (publicKey.byteLength !== 32) {
		throw verificationError("invalid_jwks");
	}

	return {
		kty: "OKP",
		crv: "Ed25519",
		alg: "EdDSA",
		use: "sig",
		kid: value.kid,
		x: value.x,
	};
}

async function readBoundedBody(response: Response): Promise<Uint8Array> {
	const contentLength = response.headers.get("content-length");
	if (contentLength !== null) {
		const declaredLength = Number(contentLength);
		if (
			!Number.isSafeInteger(declaredLength) ||
			declaredLength < 0 ||
			declaredLength > MAX_JWKS_BYTES
		) {
			throw verificationError("invalid_jwks");
		}
	}
	if (response.body === null) {
		throw verificationError("invalid_jwks");
	}

	const chunks: Uint8Array[] = [];
	let length = 0;
	const reader = response.body.getReader();
	try {
		while (true) {
			const { done, value } = await reader.read();
			if (done) {
				break;
			}
			length += value.byteLength;
			if (length > MAX_JWKS_BYTES) {
				await reader.cancel();
				throw verificationError("invalid_jwks");
			}
			chunks.push(value);
		}
	} finally {
		reader.releaseLock();
	}

	const body = new Uint8Array(length);
	let offset = 0;
	for (const chunk of chunks) {
		body.set(chunk, offset);
		offset += chunk.byteLength;
	}
	return body;
}

function cacheExpiry(cacheControl: string | null): number {
	if (
		cacheControl === null ||
		/(?:^|,)\s*(?:no-store|no-cache)\b/i.test(cacheControl)
	) {
		return Date.now();
	}
	const match = /(?:^|,)\s*max-age\s*=\s*"?(\d+)"?/i.exec(cacheControl);
	if (match?.[1] === undefined) {
		return Date.now();
	}
	const seconds = Number(match[1]);
	if (!Number.isSafeInteger(seconds)) {
		return Date.now();
	}
	return Math.min(Date.now() + seconds * 1_000, Number.MAX_SAFE_INTEGER);
}

function isLoopbackHost(hostname: string): boolean {
	if (hostname === "localhost" || hostname === "::1" || hostname === "[::1]") {
		return true;
	}
	const octets = hostname.split(".");
	return (
		octets.length === 4 && octets[0] === "127" && octets.every(isIpv4Octet)
	);
}

function isIpv4Octet(value: string): boolean {
	if (!/^\d{1,3}$/.test(value)) {
		return false;
	}
	const octet = Number(value);
	return octet >= 0 && octet <= 255;
}

function isObject(value: unknown): value is Record<string, unknown> {
	return typeof value === "object" && value !== null && !Array.isArray(value);
}
