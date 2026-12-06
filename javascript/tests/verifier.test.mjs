import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { createServer } from "node:http";
import test from "node:test";

import { CompactSign, exportJWK, generateKeyPair, SignJWT } from "jose";

import {
	DeliveryVerificationError,
	DeliveryVerifier,
} from "../dist/index.js";

const ISSUER = "https://api.stormedo.example";
const PRODUCTION_ISSUER = "https://api.stormedo.com";
const PROJECT_ID = "prj_test_project";
const REQUEST_ID = "req_test_request";
const DESTINATION = "https://receiver.example.com/customers/123?event=created";
const METHOD = "PATCH";
let nextJwksServerId = 0;

test("distinguishes authentication from complete payload verification", async (context) => {
	const signing = await signingFixture("key_active");
	const jwks = await jwksServer(context, () => [signing.publicJwk]);
	const rawBody = Uint8Array.from([0, 159, 146, 150, 10]);
	const token = await deliveryToken(signing, rawBody);
	const verifier = new DeliveryVerifier(PROJECT_ID, {
		issuer: ISSUER,
		jwksUrl: jwks.url,
	});

	const authenticated = await verifier.authenticateDelivery({
		signature: token,
		requestId: REQUEST_ID,
		expectedUrl: DESTINATION,
		method: METHOD,
	});
	assert.equal(authenticated.payloadIntegrity, "unchecked");

	const verified = await verifier.verifyDelivery({
		signature: token,
		requestId: REQUEST_ID,
		expectedUrl: DESTINATION,
		method: METHOD,
		rawBody,
	});
	assert.equal(verified.payloadIntegrity, "verified");
	assert.equal(jwks.requestCount(), 1);

	await assert.rejects(
		verifier.verifyDelivery({
			signature: token,
			requestId: REQUEST_ID,
			expectedUrl: DESTINATION,
			method: METHOD,
			rawBody: Uint8Array.from([...rawBody, 1]),
		}),
		(error) => verificationCode(error, "body_mismatch"),
	);

	const emptyBody = new Uint8Array();
	const emptyToken = await deliveryToken(signing, emptyBody);
	const emptyDelivery = await verifier.verifyDelivery({
		signature: emptyToken,
		requestId: REQUEST_ID,
		expectedUrl: DESTINATION,
		method: METHOD,
		rawBody: emptyBody,
	});
	assert.equal(emptyDelivery.payloadIntegrity, "verified");
});

test("derives production verifier configuration from the project ID", async (context) => {
	const signing = await signingFixture("key_active");
	const rawBody = new TextEncoder().encode("payload");
	const token = await deliveryToken(signing, rawBody, {
		iss: PRODUCTION_ISSUER,
	});
	let requestedUrl;
	context.mock.method(globalThis, "fetch", async (url) => {
		requestedUrl = String(url);
		return new Response(JSON.stringify({ keys: [signing.publicJwk] }), {
			headers: {
				"cache-control": "public, max-age=60",
				"content-type": "application/json",
			},
		});
	});
	const verifier = new DeliveryVerifier(PROJECT_ID);

	const delivery = await verifier.verifyDelivery({
		signature: token,
		requestId: REQUEST_ID,
		expectedUrl: DESTINATION,
		method: METHOD,
		rawBody,
	});

	assert.equal(delivery.payloadIntegrity, "verified");
	assert.equal(
		requestedUrl,
		`${PRODUCTION_ISSUER}/projects/${PROJECT_ID}/delivery-signing-keys/jwks.json`,
	);
});

test("shares cached signing keys across verifier instances", async (context) => {
	const signing = await signingFixture("key_active");
	const jwks = await jwksServer(context, () => [signing.publicJwk]);
	const rawBody = new TextEncoder().encode("payload");
	const token = await deliveryToken(signing, rawBody);
	const options = { issuer: ISSUER, jwksUrl: jwks.url };

	const verifiers = [
		new DeliveryVerifier(PROJECT_ID, options),
		new DeliveryVerifier(PROJECT_ID, options),
	];
	await Promise.all(
		verifiers.map((verifier) =>
			verifier.verifyDelivery({
				signature: token,
				requestId: REQUEST_ID,
				expectedUrl: DESTINATION,
				method: METHOD,
				rawBody,
			}),
		),
	);

	assert.equal(jwks.requestCount(), 1);
});

test("rejects unsafe JWKS URLs", () => {
	for (const jwksUrl of [
		"http://keys.example/jwks.json",
		"https://user:secret@keys.example/jwks.json",
		"https://keys.example/jwks.json?tenant=test",
		"https://keys.example/jwks.json#keys",
	]) {
		assert.throws(
			() => new DeliveryVerifier(PROJECT_ID, { issuer: ISSUER, jwksUrl }),
			TypeError,
		);
	}
});

test("refreshes once when a valid token references an unknown key", async (context) => {
	const previous = await signingFixture("key_previous");
	const active = await signingFixture("key_active");
	let now = Date.now();
	context.mock.method(Date, "now", () => now);
	let responseNumber = 0;
	const jwks = await jwksServer(context, () => {
		responseNumber += 1;
		return responseNumber === 1 ? [previous.publicJwk] : [active.publicJwk];
	});
	const rawBody = new TextEncoder().encode('{"event":"created"}');
	const verifier = new DeliveryVerifier(PROJECT_ID, {
		issuer: ISSUER,
		jwksUrl: jwks.url,
	});

	await verifier.verifyDelivery({
		signature: await deliveryToken(previous, rawBody),
		requestId: REQUEST_ID,
		expectedUrl: DESTINATION,
		method: METHOD,
		rawBody,
	});
	now += 30_001;

	const delivery = await verifier.verifyDelivery({
		signature: await deliveryToken(active, rawBody),
		requestId: REQUEST_ID,
		expectedUrl: DESTINATION,
		method: METHOD,
		rawBody,
	});

	assert.equal(delivery.payloadIntegrity, "verified");
	assert.equal(jwks.requestCount(), 2);
	assert.equal(jwks.ifNoneMatch(1), '"test-etag"');
});

test("rejects mismatched delivery context", async (context) => {
	const signing = await signingFixture("key_active");
	const jwks = await jwksServer(context, () => [signing.publicJwk]);
	const rawBody = new TextEncoder().encode("payload");
	const token = await deliveryToken(signing, rawBody);
	const options = {
		issuer: ISSUER,
		jwksUrl: jwks.url,
	};
	const verifier = new DeliveryVerifier(PROJECT_ID, options);
	const input = {
		signature: token,
		requestId: REQUEST_ID,
		expectedUrl: DESTINATION,
		method: METHOD,
	};

	for (const [overrides, code] of [
		[{ expectedUrl: "https://receiver.example.com/other" }, "audience_mismatch"],
		[{ method: "POST" }, "method_mismatch"],
		[{ requestId: "req_other" }, "request_id_mismatch"],
	]) {
		await assert.rejects(
			verifier.authenticateDelivery({ ...input, ...overrides }),
			(error) => verificationCode(error, code),
		);
	}

	const wrongIssuerVerifier = new DeliveryVerifier(PROJECT_ID, {
		...options,
		issuer: "https://other.example",
	});
	const wrongProjectVerifier = new DeliveryVerifier("prj_other", options);

	await assert.rejects(
		wrongIssuerVerifier.authenticateDelivery(input),
		(error) => verificationCode(error, "issuer_mismatch"),
	);
	await assert.rejects(
		wrongProjectVerifier.authenticateDelivery({
			signature: token,
			requestId: REQUEST_ID,
			expectedUrl: DESTINATION,
			method: METHOD,
		}),
		(error) => verificationCode(error, "project_mismatch"),
	);
});

test("rate-limits refreshes for unknown signing keys", async (context) => {
	const published = await signingFixture("key_published");
	const unknown = await signingFixture("key_unknown");
	let now = Date.now();
	context.mock.method(Date, "now", () => now);
	const jwks = await jwksServer(context, () => [published.publicJwk]);
	const rawBody = new TextEncoder().encode("payload");
	const verifier = new DeliveryVerifier(PROJECT_ID, {
		issuer: ISSUER,
		jwksUrl: jwks.url,
	});

	await verifier.verifyDelivery({
		signature: await deliveryToken(published, rawBody),
		requestId: REQUEST_ID,
		expectedUrl: DESTINATION,
		method: METHOD,
		rawBody,
	});
	now += 30_001;
	const unknownToken = await deliveryToken(unknown, rawBody);

	for (let attempt = 0; attempt < 2; attempt += 1) {
		await assert.rejects(
			verifier.authenticateDelivery({
				signature: unknownToken,
				requestId: REQUEST_ID,
				expectedUrl: DESTINATION,
				method: METHOD,
			}),
			(error) => verificationCode(error, "unknown_signing_key"),
		);
	}
	assert.equal(jwks.requestCount(), 2);
});

test("validates expiry and body digest shape while authenticating", async (context) => {
	const signing = await signingFixture("key_active");
	const jwks = await jwksServer(context, () => [signing.publicJwk]);
	const rawBody = new TextEncoder().encode("payload");
	const now = Math.floor(Date.now() / 1_000);
	const verifier = new DeliveryVerifier(PROJECT_ID, {
		issuer: ISSUER,
		jwksUrl: jwks.url,
	});

	const expired = await deliveryToken(signing, rawBody, {
		iat: now - 700,
		nbf: now - 760,
		exp: now - 61,
	});
	await assert.rejects(
		verifier.authenticateDelivery({
			signature: expired,
			requestId: REQUEST_ID,
			expectedUrl: DESTINATION,
			method: METHOD,
		}),
		(error) => verificationCode(error, "token_expired"),
	);

	const malformedDigest = await deliveryToken(signing, rawBody, {
		body_sha256: "invalid",
	});
	await assert.rejects(
		verifier.authenticateDelivery({
			signature: malformedDigest,
			requestId: REQUEST_ID,
			expectedUrl: DESTINATION,
			method: METHOD,
		}),
		(error) => verificationCode(error, "malformed_body_digest"),
	);
});

test("enforces the delivery token profile", async (context) => {
	const signing = await signingFixture("key_active");
	const jwks = await jwksServer(context, () => [signing.publicJwk]);
	const rawBody = new TextEncoder().encode("payload");
	const verifier = new DeliveryVerifier(PROJECT_ID, {
		issuer: ISSUER,
		jwksUrl: jwks.url,
	});

	const wrongType = await deliveryToken(signing, rawBody, {}, { typ: "JWT" });
	await assert.rejects(
		verifier.authenticateDelivery({
			signature: wrongType,
			requestId: REQUEST_ID,
			expectedUrl: DESTINATION,
			method: METHOD,
		}),
		(error) => verificationCode(error, "unsupported_token_type"),
	);

	const wrongVersion = await deliveryToken(signing, rawBody, { ver: 2 });
	await assert.rejects(
		verifier.authenticateDelivery({
			signature: wrongVersion,
			requestId: REQUEST_ID,
			expectedUrl: DESTINATION,
			method: METHOD,
		}),
		(error) => verificationCode(error, "unsupported_profile_version"),
	);

	const valid = await deliveryToken(signing, rawBody);
	const parts = valid.split(".");
	parts[2] = `${parts[2][0] === "A" ? "B" : "A"}${parts[2].slice(1)}`;
	await assert.rejects(
		verifier.authenticateDelivery({
			signature: parts.join("."),
			requestId: REQUEST_ID,
			expectedUrl: DESTINATION,
			method: METHOD,
		}),
		(error) => verificationCode(error, "invalid_signature"),
	);
});

test("never trusts a token-selected key location", async (context) => {
	const signing = await signingFixture("key_active");
	const jwks = await jwksServer(context, () => [signing.publicJwk]);
	const rawBody = new TextEncoder().encode("payload");
	const token = await deliveryToken(signing, rawBody, {}, {
		jku: "https://attacker.example/jwks.json",
	});
	const verifier = new DeliveryVerifier(PROJECT_ID, {
		issuer: ISSUER,
		jwksUrl: jwks.url,
	});

	await assert.rejects(
		verifier.authenticateDelivery({
			signature: token,
			requestId: REQUEST_ID,
			expectedUrl: DESTINATION,
			method: METHOD,
		}),
		(error) => verificationCode(error, "malformed_token"),
	);
	assert.equal(jwks.requestCount(), 0);
});

test("rejects oversized tokens before fetching keys", async (context) => {
	const signing = await signingFixture("key_active");
	const jwks = await jwksServer(context, () => [signing.publicJwk]);
	const verifier = new DeliveryVerifier(PROJECT_ID, {
		issuer: ISSUER,
		jwksUrl: jwks.url,
	});

	await assert.rejects(
		verifier.authenticateDelivery({
			signature: "a".repeat(16 * 1024 + 1),
			requestId: REQUEST_ID,
			expectedUrl: DESTINATION,
			method: METHOD,
		}),
		(error) => verificationCode(error, "token_too_large"),
	);
	assert.equal(jwks.requestCount(), 0);
});

test("rejects duplicated claims after signature verification", async (context) => {
	const signing = await signingFixture("key_active");
	const jwks = await jwksServer(context, () => [signing.publicJwk]);
	const rawBody = new TextEncoder().encode("payload");
	const now = Math.floor(Date.now() / 1_000);
	const digest = createHash("sha256").update(rawBody).digest("base64url");
	const claims = `{"ver":1,"iss":"${ISSUER}","iss":"${ISSUER}","sub":"${PROJECT_ID}","aud":"${DESTINATION}","jti":"${REQUEST_ID}","iat":${now},"nbf":${now - 60},"exp":${now + 600},"method":"${METHOD}","body_sha256":"${digest}"}`;
	const token = await new CompactSign(new TextEncoder().encode(claims))
		.setProtectedHeader({
			alg: "EdDSA",
			typ: "stormedo-delivery+jwt",
			kid: signing.kid,
		})
		.sign(signing.privateKey);
	const verifier = new DeliveryVerifier(PROJECT_ID, {
		issuer: ISSUER,
		jwksUrl: jwks.url,
	});

	await assert.rejects(
		verifier.authenticateDelivery({
			signature: token,
			requestId: REQUEST_ID,
			expectedUrl: DESTINATION,
			method: METHOD,
		}),
		(error) => verificationCode(error, "malformed_token"),
	);
});

test("reads delivery headers from Fetch Headers and Node header records", async (context) => {
	const signing = await signingFixture("key_active");
	const jwks = await jwksServer(context, () => [signing.publicJwk]);
	const rawBody = new TextEncoder().encode("payload");
	const token = await deliveryToken(signing, rawBody);
	const verifier = new DeliveryVerifier(PROJECT_ID, {
		issuer: ISSUER,
		jwksUrl: jwks.url,
	});

	for (const headers of [
		new Headers({ "Stormedo-Signature": token, "Stormedo-Request-Id": REQUEST_ID }),
		{ "stormedo-signature": token, "stormedo-request-id": REQUEST_ID, host: "receiver.example.com" },
		{ "Stormedo-Signature": [token], "STORMEDO-REQUEST-ID": [REQUEST_ID], accept: undefined },
	]) {
		const authenticated = await verifier.authenticateDelivery({
			headers,
			expectedUrl: DESTINATION,
			method: METHOD,
		});
		assert.equal(authenticated.payloadIntegrity, "unchecked");
		assert.equal(authenticated.requestId, REQUEST_ID);
		const verified = await verifier.verifyDelivery({
			headers,
			expectedUrl: DESTINATION,
			method: METHOD,
			rawBody,
		});
		assert.equal(verified.payloadIntegrity, "verified");
	}

	await assert.rejects(
		verifier.authenticateDelivery({
			headers: { "stormedo-signature": token, "stormedo-request-id": "req_other" },
			expectedUrl: DESTINATION,
			method: METHOD,
		}),
		(error) => verificationCode(error, "request_id_mismatch"),
	);
});

test("rejects missing and repeated delivery headers before fetching keys", async (context) => {
	const signing = await signingFixture("key_active");
	const jwks = await jwksServer(context, () => [signing.publicJwk]);
	const token = await deliveryToken(signing, new TextEncoder().encode("payload"));
	const verifier = new DeliveryVerifier(PROJECT_ID, {
		issuer: ISSUER,
		jwksUrl: jwks.url,
	});
	const appended = new Headers({ "stormedo-request-id": REQUEST_ID });
	appended.append("stormedo-signature", token);
	appended.append("stormedo-signature", token);

	for (const [headers, code] of [
		[new Headers({ "stormedo-signature": token }), "missing_header"],
		[{ "stormedo-request-id": REQUEST_ID }, "missing_header"],
		[{ "stormedo-signature": "", "stormedo-request-id": REQUEST_ID }, "missing_header"],
		[{ "stormedo-signature": [], "stormedo-request-id": REQUEST_ID }, "missing_header"],
		[{ "stormedo-signature": undefined, "stormedo-request-id": REQUEST_ID }, "missing_header"],
		[{ "stormedo-signature": [token, token], "stormedo-request-id": REQUEST_ID }, "duplicated_header"],
		[
			{ "stormedo-signature": token, "Stormedo-Signature": token, "stormedo-request-id": REQUEST_ID },
			"duplicated_header",
		],
		[{ "stormedo-signature": `${token}, ${token}`, "stormedo-request-id": REQUEST_ID }, "duplicated_header"],
		[{ "stormedo-signature": token, "stormedo-request-id": `${REQUEST_ID},req_other` }, "duplicated_header"],
		[appended, "duplicated_header"],
	]) {
		await assert.rejects(
			verifier.authenticateDelivery({ headers, expectedUrl: DESTINATION, method: METHOD }),
			(error) => verificationCode(error, code),
		);
	}
	assert.equal(jwks.requestCount(), 0);
});

test("rejects headers passed together with header values", async () => {
	const verifier = new DeliveryVerifier(PROJECT_ID, {
		issuer: ISSUER,
		jwksUrl: "http://127.0.0.1:1/keys",
	});
	const headers = { "stormedo-signature": "a.b.c", "stormedo-request-id": REQUEST_ID };

	for (const input of [
		{ headers, signature: "a.b.c", expectedUrl: DESTINATION, method: METHOD },
		{ headers, requestId: REQUEST_ID, expectedUrl: DESTINATION, method: METHOD },
		{ headers: "stormedo-signature: a.b.c", expectedUrl: DESTINATION, method: METHOD },
	]) {
		await assert.rejects(verifier.authenticateDelivery(input), TypeError);
		await assert.rejects(
			verifier.verifyDelivery({ ...input, rawBody: new Uint8Array() }),
			TypeError,
		);
	}

	for (const input of [
		{ signature: undefined, requestId: undefined, expectedUrl: DESTINATION, method: METHOD },
		{ expectedUrl: DESTINATION, method: METHOD },
	]) {
		await assert.rejects(
			verifier.authenticateDelivery(input),
			(error) => verificationCode(error, "missing_header"),
		);
		await assert.rejects(
			verifier.verifyDelivery({ ...input, rawBody: new Uint8Array() }),
			(error) => verificationCode(error, "missing_header"),
		);
	}
});

async function signingFixture(kid) {
	const { privateKey, publicKey } = await generateKeyPair("EdDSA", {
		crv: "Ed25519",
		extractable: true,
	});
	const publicJwk = await exportJWK(publicKey);
	return {
		kid,
		privateKey,
		publicJwk: {
			...publicJwk,
			alg: "EdDSA",
			use: "sig",
			kid,
		},
	};
}

async function deliveryToken(signing, rawBody, overrides = {}, protectedOverrides = {}) {
	const now = Math.floor(Date.now() / 1_000);
	return new SignJWT({
		ver: 1,
		iss: ISSUER,
		sub: PROJECT_ID,
		aud: DESTINATION,
		jti: REQUEST_ID,
		iat: now,
		nbf: now - 60,
		exp: now + 600,
		method: METHOD,
		body_sha256: createHash("sha256").update(rawBody).digest("base64url"),
		...overrides,
	})
		.setProtectedHeader({
			alg: "EdDSA",
			typ: "stormedo-delivery+jwt",
			kid: signing.kid,
			...protectedOverrides,
		})
		.sign(signing.privateKey);
}

async function jwksServer(context, keys) {
	nextJwksServerId += 1;
	let requests = 0;
	const ifNoneMatches = [];
	const server = createServer((request, response) => {
		requests += 1;
		ifNoneMatches.push(request.headers["if-none-match"]);
		response.writeHead(200, {
			"cache-control": "public, max-age=60, must-revalidate",
			"content-type": "application/json",
			etag: '"test-etag"',
		});
		response.end(JSON.stringify({ keys: keys(request) }));
	});
	await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
	context.after(() => new Promise((resolve) => server.close(resolve)));
	const address = server.address();
	if (address === null || typeof address === "string") {
		throw new Error("JWKS test server did not bind to a TCP port.");
	}
	return {
		url: `http://127.0.0.1:${address.port}/jwks-${nextJwksServerId}.json`,
		requestCount: () => requests,
		ifNoneMatch: (index) => ifNoneMatches[index],
	};
}

function verificationCode(error, code) {
	return error instanceof DeliveryVerificationError && error.code === code;
}

test("verifies backend-generated JSON, binary, and empty delivery fixtures", async (context) => {
  const { readFile } = await import('node:fs/promises');
  const fixture = JSON.parse(await readFile(new URL('../../fixtures/delivery-signature-fixtures.json', import.meta.url), 'utf8'));
  context.mock.method(Date, 'now', () => fixture.verified_at * 1000);
  const jwks = await jwksServer(context, () => fixture.jwks.keys);
  const verifier = new DeliveryVerifier(fixture.project_id, { issuer: fixture.issuer, jwksUrl: jwks.url });
  for (const item of fixture.cases) {
    const input = { signature: item.signature, requestId: item.request_id, expectedUrl: fixture.expected_url, method: fixture.method, rawBody: Buffer.from(item.body_base64, 'base64') };
    const verified = await verifier.verifyDelivery(input);
    assert.equal(verified.payloadIntegrity, 'verified');
    const fromHeaders = await verifier.verifyDelivery({ headers: new Headers({ 'Stormedo-Signature': item.signature, 'Stormedo-Request-Id': item.request_id }), expectedUrl: fixture.expected_url, method: fixture.method, rawBody: input.rawBody });
    assert.equal(fromHeaders.requestId, item.request_id);
    await assert.rejects(verifier.verifyDelivery({ ...input, rawBody: Buffer.concat([input.rawBody, Buffer.from([1])]) }), (error) => verificationCode(error, 'body_mismatch'));
    await assert.rejects(verifier.verifyDelivery({ ...input, expectedUrl: `${fixture.expected_url}&changed=1` }), (error) => verificationCode(error, 'audience_mismatch'));
  }
  context.mock.method(Date, 'now', () => (fixture.verified_at + 660) * 1000);
  const item = fixture.cases[0];
  await assert.rejects(verifier.verifyDelivery({ signature: item.signature, requestId: item.request_id, expectedUrl: fixture.expected_url, method: fixture.method, rawBody: Buffer.from(item.body_base64, 'base64') }), (error) => verificationCode(error, 'token_expired'));
});
