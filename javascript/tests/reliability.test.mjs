import assert from "node:assert/strict";
import { once } from "node:events";
import { createServer } from "node:http";
import test from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { CompactSign, exportJWK, generateKeyPair } from "jose";
import {
	Stormedo,
	StormedoError,
	DeliveryVerifier,
	DeliveryVerificationError,
} from "../dist/index.js";

const enqueued = {
	id: "req_test",
	project_id: "prj_test",
	replayed_from_request_id: null,
	status: "queued",
	scheduled_at: null,
	created_at: "2026-09-13T00:00:00Z",
};
const envelope = (data) => ({
	success: true,
	data,
	error: null,
	request_id: "api_test",
});
async function server(t, handler) {
	const instance = createServer(handler);
	instance.listen(0, "127.0.0.1");
	await once(instance, "listening");
	t.after(async () => {
		instance.closeAllConnections();
		await new Promise((resolve) => instance.close(resolve));
	});
	return `http://127.0.0.1:${instance.address().port}`;
}

test("retries a truncated acknowledgement with the same body and key", async (t) => {
	const calls = [];
	const url = await server(t, async (req, res) => {
		const chunks = [];
		for await (const chunk of req) chunks.push(chunk);
		calls.push({
			body: Buffer.concat(chunks).toString(),
			key: req.headers["idempotency-key"],
		});
		res.writeHead(202, { "Content-Type": "application/json" });
		if (calls.length === 1) {
			res.write('{"success":');
			setTimeout(() => res.destroy(), 20);
		} else res.end(JSON.stringify(envelope(enqueued)));
	});
	const result = await new Stormedo("test-token", { baseUrl: url }).send(
		"https://receiver.example/hook",
		{ body: { event: "created" } },
	);
	assert.equal(result.id, enqueued.id);
	assert.equal(calls.length, 2);
	assert.ok(calls[0].key);
	assert.deepEqual(calls[1], calls[0]);
});

test("reports exhausted response-body transport failures as network errors", async (t) => {
	let calls = 0;
	const url = await server(t, (_req, res) => {
		calls++;
		res.writeHead(202);
		res.write("{");
		setTimeout(() => res.destroy(), 20);
	});
	await assert.rejects(
		new Stormedo("test-token", { baseUrl: url }).send(
			"https://receiver.example/hook",
		),
		(error) => error instanceof StormedoError && error.code === "network_error",
	);
	assert.equal(calls, 2);
});

test("does not retry cancellation before or during response reading", async (t) => {
	let calls = 0;
	let headers;
	const sent = new Promise((resolve) => {
		headers = resolve;
	});
	const url = await server(t, (_req, res) => {
		calls++;
		res.writeHead(202);
		res.write("{");
		headers();
	});
	const sdk = new Stormedo("test-token", { baseUrl: url });
	const aborted = new AbortController();
	aborted.abort();
	const isAborted = (error) =>
		error instanceof StormedoError && error.code === "request_aborted";
	await assert.rejects(
		sdk.send("https://receiver.example/hook", { signal: aborted.signal }),
		isAborted,
	);
	assert.equal(calls, 0);
	const controller = new AbortController();
	const result = sdk.send("https://receiver.example/hook", {
		signal: controller.signal,
	});
	const rejected = assert.rejects(result, isAborted);
	await sent;
	await delay(30);
	controller.abort();
	await rejected;
	assert.equal(calls, 1);
});

test("rejects malformed data with response context without retrying", async (t) => {
	const sdk = new Stormedo("test-token");
	const cases = [
		[() => sdk.send("https://receiver.example/hook"), {}],
		[() => sdk.send("https://receiver.example/hook"), { ...enqueued, id: 7 }],
		[() => sdk.listRequests(), { items: {} }],
		[
			() => sdk.listRequestAttempts("req_test"),
			[{ attempt_number: 1, retry: [] }],
		],
		[
			() => sdk.sendBatch([{ url: "https://receiver.example/hook" }]),
			{ requests: [null] },
		],
		[() => sdk.cancelRequest("req_test"), { id: "req_test", status: true }],
		[() => sdk.getSchedule("sch_test"), { request: {} }],
	];
	let calls = 0;
	for (const [call, data] of cases) {
		t.mock.method(globalThis, "fetch", async () => {
			calls++;
			return Response.json(envelope(data), { status: 202 });
		});
		await assert.rejects(
			call(),
			(error) =>
				error instanceof StormedoError &&
				error.code === "invalid_response" &&
				error.status === 202 &&
				error.requestId === "api_test",
		);
		t.mock.restoreAll();
	}
	assert.equal(calls, cases.length);
	t.mock.method(
		globalThis,
		"fetch",
		async () =>
			new Response("{", {
				status: 202,
				headers: { "x-request-id": "header_id" },
			}),
	);
	await assert.rejects(
		sdk.send("https://receiver.example/hook"),
		(error) =>
			error.code === "invalid_response" && error.requestId === "header_id",
	);
});

test("accepts additive response fields while validating nested attempts", async (t) => {
	const summary = {
		id: "req_test",
		replayed_from_request_id: null,
		schedule_id: null,
		url: "https://receiver.example/hook",
		method: "POST",
		queue: "default",
		status: "queued",
		scheduled_at: null,
		created_at: "2026-09-13T00:00:00Z",
		started_at: null,
		completed_at: null,
		future_field: true,
	};
	const page = {
		items: [summary],
		next_cursor: null,
		history_retention_days: 7,
		history_cutoff_at: "2026-09-06T00:00:00Z",
		has_hidden_history: false,
		future_field: true,
	};
	let responseData = page;
	t.mock.method(globalThis, "fetch", async () =>
		Response.json(envelope(responseData)),
	);
	const sdk = new Stormedo("test-token");
	assert.equal((await sdk.listRequests()).items[0].id, "req_test");
	const detail = {
		...summary,
		max_attempts: 3,
		max_wait_seconds: 3600,
		timeout_seconds: 50,
		metadata: {},
		content_type: null,
		headers: {},
		updated_at: summary.created_at,
		cancelled_at: null,
		attempts: [
			{
				attempt_number: 1,
				status: "failed",
				response_status_code: null,
				error_message: null,
				duration_ms: "wrong",
				started_at: summary.created_at,
				completed_at: summary.created_at,
				retry: null,
			},
		],
	};
	responseData = detail;
	await assert.rejects(
		sdk.getRequest("req_test"),
		(error) =>
			error.code === "invalid_response" && error.requestId === "api_test",
	);
});

test("preserves unknown enum values but rejects wrong types", async (t) => {
	const retry = {
		reason: "dns_failure",
		retry_after_raw: null,
		retry_after_truncated: false,
		retry_after_escaped: false,
		retry_after_status: "ignored",
		retry_after_delay_ms: null,
		backoff_delay_ms: 1000,
		selected_delay_ms: 1000,
		delay_source: "rate_limit",
		next_attempt_at: "2026-09-13T00:00:11Z",
	};
	const attempt = {
		attempt_number: 1,
		status: "skipped",
		response_status_code: null,
		error_message: null,
		duration_ms: 0,
		started_at: "2026-09-13T00:00:00Z",
		completed_at: "2026-09-13T00:00:00Z",
		retry,
	};
	const detail = {
		id: "req_test",
		replayed_from_request_id: null,
		schedule_id: null,
		url: "https://receiver.example/hook",
		method: "HEAD",
		queue: "default",
		status: "expired",
		scheduled_at: null,
		created_at: "2026-09-13T00:00:00Z",
		started_at: null,
		completed_at: null,
		max_attempts: 3,
		max_wait_seconds: 3600,
		timeout_seconds: 50,
		metadata: {},
		content_type: null,
		headers: {},
		updated_at: "2026-09-13T00:00:00Z",
		cancelled_at: null,
		attempts: [attempt],
	};
	let responseData = detail;
	t.mock.method(globalThis, "fetch", async () =>
		Response.json(envelope(responseData)),
	);
	const sdk = new Stormedo("test-token");
	const result = await sdk.getRequest("req_test");
	assert.equal(result.status, "expired");
	assert.equal(result.method, "HEAD");
	assert.equal(result.maxWaitSeconds, 3600);
	assert.equal(result.attempts[0].status, "skipped");
	assert.equal(result.attempts[0].retry?.reason, "dns_failure");
	assert.equal(result.attempts[0].retry?.retryAfterStatus, "ignored");
	assert.equal(result.attempts[0].retry?.delaySource, "rate_limit");
	for (const reason of [7, null]) {
		responseData = {
			...detail,
			attempts: [{ ...attempt, retry: { ...retry, reason } }],
		};
		await assert.rejects(
			sdk.getRequest("req_test"),
			(error) =>
				error instanceof StormedoError && error.code === "invalid_response",
		);
	}
});

test("bounds a shared JWKS body download and recovers on the next request", {
	timeout: 10_000,
}, async (t) => {
	const { publicKey, privateKey } = await generateKeyPair("EdDSA");
	const key = {
		...(await exportJWK(publicKey)),
		alg: "EdDSA",
		use: "sig",
		kid: "test-key",
	};
	const now = Math.floor(Date.now() / 1000);
	const claims = {
		ver: 1,
		iss: "https://api.stormedo.com",
		sub: "prj_test",
		aud: "https://receiver.example/hook",
		jti: "req_test",
		iat: now,
		nbf: now - 60,
		exp: now + 600,
		method: "POST",
		body_sha256: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
	};
	const token = await new CompactSign(
		new TextEncoder().encode(JSON.stringify(claims)),
	)
		.setProtectedHeader({
			alg: "EdDSA",
			typ: "stormedo-delivery+jwt",
			kid: key.kid,
		})
		.sign(privateKey);
	let calls = 0;
	const url = await server(t, (_req, res) => {
		calls++;
		res.writeHead(200, {
			"Content-Type": "application/json",
			"Cache-Control": "public, max-age=60",
		});
		if (calls === 1) res.write("{");
		else res.end(JSON.stringify({ keys: [key] }));
	});
	const input = {
		signature: token,
		requestId: "req_test",
		expectedUrl: claims.aud,
		method: "POST",
	};
	const verifiers = [
		new DeliveryVerifier("prj_test", { jwksUrl: url }),
		new DeliveryVerifier("prj_test", { jwksUrl: url }),
	];
	const started = Date.now();
	await Promise.all(
		verifiers.map((verifier) =>
			assert.rejects(
				verifier.authenticateDelivery(input),
				(error) =>
					error instanceof DeliveryVerificationError &&
					error.code === "jwks_unavailable",
			),
		),
	);
	assert.ok(Date.now() - started < 7000);
	assert.equal(calls, 1);
	assert.equal(
		(await verifiers[0].authenticateDelivery(input)).requestId,
		"req_test",
	);
	assert.equal(calls, 2);
});

test("never retries a lost bulk replay response", async (t) => {
	const fetch = t.mock.method(globalThis, "fetch", async () => {
		throw new Error("lost response");
	});
	await assert.rejects(new Stormedo("test").replayFailedRequests({limit: 1}), { code: "network_error" });
	assert.equal(fetch.mock.callCount(), 1);
});

test("checks submission keys, batch counts and error context", async (t) => {
	const sdk = new Stormedo("test");
	const url = "https://example.org";
	const responses = [
		envelope({ requests: [] }),
		{ success: false, data: null, error: 42, request_id: "trace" },
		envelope({ id: "req", project_id: "prj", status: "queued", created_at: "2026-01-01T00:00:00Z" }),
	];
	t.mock.method(globalThis, "fetch", async () => Response.json(responses.shift()));
	for (const idempotencyKey of ["", " ", "a\tb", "x".repeat(256)]) {
		await assert.rejects(sdk.send(url, { idempotencyKey }), TypeError);
		await assert.rejects(sdk.sendBatch([{ url, idempotencyKey }]), TypeError);
	}
	await assert.rejects(sdk.sendBatch([{ url }]), { code: "invalid_response" });
	await assert.rejects(sdk.send(url), { code: "invalid_response", requestId: "trace" });
	const result = await sdk.send(url);
	assert.equal(result.scheduledAt, null);
	assert.equal(result.replayedFromRequestId, null);
});
