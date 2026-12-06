import assert from "node:assert/strict";
import test from "node:test";

import {
	cronTiming,
	intervalTiming,
	Stormedo,
	StormedoError,
} from "../dist/index.js";

test("retries one network failure without changing the logical send", async (t) => {
	const originalFetch = globalThis.fetch;
	t.after(() => {
		globalThis.fetch = originalFetch;
	});

	const calls = [];
	globalThis.fetch = async (input, init) => {
		calls.push({ input: String(input), init });
		if (calls.length === 1) {
			throw new TypeError("connection reset");
		}
		return apiResponse({
			id: "req_123",
			project_id: "prj_123",
			replayed_from_request_id: null,
			status: "scheduled",
			scheduled_at: "2026-08-22T10:05:00Z",
			created_at: "2026-08-22T10:00:00Z",
		});
	};

	const stormedo = new Stormedo("sm_key_test_secret", {
		baseUrl: "https://api.stormedo.test/",
	});
	await stormedo.send("https://example.com/webhook", {
		body: { event: "created" },
	});

	assert.equal(calls.length, 2);
	const firstKey = new Headers(calls[0].init.headers).get("idempotency-key");
	const secondKey = new Headers(calls[1].init.headers).get("idempotency-key");
	assert.ok(firstKey);
	assert.equal(secondKey, firstKey);
	assert.equal(calls[1].init.body, calls[0].init.body);
});

test("keeps Stormedo credentials separate from raw destination credentials", async (t) => {
	const originalFetch = globalThis.fetch;
	t.after(() => {
		globalThis.fetch = originalFetch;
	});

	let call;
	globalThis.fetch = async (input, init) => {
		call = { input: String(input), init };
		return apiResponse({
			id: "req_raw",
			project_id: "prj_123",
			replayed_from_request_id: null,
			status: "queued",
			scheduled_at: null,
			created_at: "2026-08-22T10:00:00Z",
		});
	};

	const stormedo = new Stormedo("sm_key_test_secret", {
		baseUrl: "https://api.stormedo.test/",
	});
	await stormedo.send("https://example.com/events", {
		rawBody: "event=created",
		contentType: "application/x-www-form-urlencoded",
		headers: { Authorization: "Bearer destination-token" },
		delay: { minutes: 5 },
		timeout: { seconds: 30 },
		maxAttempts: 3,
	});

	const headers = new Headers(call.init.headers);
	const endpoint = new URL(call.input);
	assert.equal(headers.get("authorization"), "Bearer sm_key_test_secret");
	assert.equal(
		headers.get("x-forward-authorization"),
		"Bearer destination-token",
	);
	assert.equal(
		headers.get("content-type"),
		"application/x-www-form-urlencoded",
	);
	assert.equal(call.init.body, "event=created");
	assert.equal(endpoint.searchParams.get("delay"), "300s");
	assert.equal(endpoint.searchParams.get("timeout"), "30s");
	assert.equal(endpoint.searchParams.get("max_attempts"), "3");
	assert.equal(endpoint.searchParams.has("retry"), false);
});

test("serializes typed batch timing and retry inputs", async (t) => {
	const originalFetch = globalThis.fetch;
	t.after(() => {
		globalThis.fetch = originalFetch;
	});

	let call;
	const deliverAt = new Date(Date.now() + 60_000);
	globalThis.fetch = async (input, init) => {
		call = { input: String(input), init };
		return apiResponse({
			requests: [
				{
					id: "req_batch",
					project_id: "prj_123",
					replayed_from_request_id: null,
					status: "scheduled",
					scheduled_at: deliverAt.toISOString(),
					created_at: "2026-08-22T10:00:00Z",
				},
			],
		});
	};

	const stormedo = new Stormedo("sm_key_test_secret", {
		baseUrl: "https://api.stormedo.test/",
	});
	await stormedo.sendBatch(
		[
			{
				url: "https://example.com/orders",
				body: { orderId: "ord_123" },
				deliverAt,
				timeout: { seconds: 30 },
				maxAttempts: 4,
				idempotencyKey: "order-ord_123",
			},
		],
		{ idempotencyKey: "daily-orders" },
	);

	assert.deepEqual(JSON.parse(call.init.body), {
		requests: [
			{
				url: "https://example.com/orders",
				body: { orderId: "ord_123" },
				deliver_at: deliverAt.toISOString(),
				timeout: "30s",
				retry: { max_attempts: 4, backoff: "exponential" },
				idempotency_key: "order-ord_123",
			},
		],
	});
	assert.equal(
		new Headers(call.init.headers).get("idempotency-key"),
		"daily-orders",
	);
});

test("rejects invalid batches before submission", async () => {
	const stormedo = new Stormedo("sm_key_test_secret", {
		baseUrl: "https://api.stormedo.test/",
	});
	await assert.rejects(stormedo.sendBatch([]), RangeError);
	await assert.rejects(
		stormedo.sendBatch([
			{ url: "https://example.com/first", idempotencyKey: "duplicate" },
			{ url: "https://example.com/second", idempotencyKey: "duplicate" },
		]),
		TypeError,
	);
});

test("preserves structured API failures for callers", async (t) => {
	const originalFetch = globalThis.fetch;
	t.after(() => {
		globalThis.fetch = originalFetch;
	});

	globalThis.fetch = async () =>
		apiResponse(
			null,
			{
				code: "validation_error",
				message: "Please check your input and try again.",
				details: { url: ["URL is invalid"] },
			},
			422,
		);

	const stormedo = new Stormedo("sm_key_test_secret", {
		baseUrl: "https://api.stormedo.test/",
	});

	await assert.rejects(
		stormedo.send("not-a-url"),
		(error) =>
			error instanceof StormedoError &&
			error.code === "validation_error" &&
			error.status === 422 &&
			error.requestId === "server-request-id" &&
			Reflect.get(error.details, "url")[0] === "URL is invalid",
	);
});

test("accepts a successful empty response when deleting a schedule", async (t) => {
	const originalFetch = globalThis.fetch;
	t.after(() => {
		globalThis.fetch = originalFetch;
	});

	let method;
	globalThis.fetch = async (_input, init) => {
		method = init.method;
		return new Response(null, { status: 204 });
	};

	const stormedo = new Stormedo("sm_key_test_secret", {
		baseUrl: "https://api.stormedo.test/",
	});
	await stormedo.deleteSchedule("sch_123");

	assert.equal(method, "DELETE");
});

test("creates an interval schedule from native SDK inputs", async (t) => {
	const originalFetch = globalThis.fetch;
	t.after(() => {
		globalThis.fetch = originalFetch;
	});

	let call;
	const startsAt = new Date(Date.now() + 60_000);
	globalThis.fetch = async (input, init) => {
		call = { input: String(input), init };
		return apiResponse(
			{
				id: "sch_123",
				name: "sync-inventory",
				timing: {
					type: "interval",
					every_seconds: 5_400,
					starts_at: startsAt.toISOString(),
				},
				status: "active",
				url: "https://example.com/inventory/sync",
				method: "PUT",
				max_attempts: 4,
				timeout_seconds: 120,
				next_run_at: startsAt.toISOString(),
				last_run_at: null,
				last_run_outcome: null,
				created_at: "2026-08-22T10:00:00Z",
				updated_at: "2026-08-22T10:00:00Z",
			},
			null,
			201,
		);
	};

	const stormedo = new Stormedo("sm_key_test_secret", {
		baseUrl: "https://api.stormedo.test/",
	});
	const schedule = await stormedo.createSchedule({
		name: "sync-inventory",
		timing: intervalTiming({ hours: 1, minutes: 30, startsAt }),
		url: "https://example.com/inventory/sync",
		method: "PUT",
		body: { fullSync: true },
		timeout: { minutes: 2 },
		maxAttempts: 4,
	});

	assert.equal(call.input, "https://api.stormedo.test/schedules");
	assert.deepEqual(JSON.parse(call.init.body), {
		name: "sync-inventory",
		timing: {
			type: "interval",
			every_seconds: 5_400,
			starts_at: startsAt.toISOString(),
		},
		request: {
			url: "https://example.com/inventory/sync",
			method: "PUT",
			body: { fullSync: true },
			timeout: "120s",
			retry: { max_attempts: 4 },
		},
	});
	assert.equal(schedule.method, "PUT");
	assert.equal(schedule.maxAttempts, 4);
	assert.equal(schedule.timeoutSeconds, 120);
});

test("updates a schedule request method and timeout", async (t) => {
	let call;
	t.mock.method(globalThis, "fetch", async (input, init) => {
		call = { input: String(input), init };
		return apiResponse(
			{
				id: "sch_123",
				name: "purge-cache",
				timing: { type: "cron", expression: "0 * * * *", timezone: "UTC" },
				status: "active",
				url: "https://example.com/cache",
				method: "DELETE",
				max_attempts: 7,
				timeout_seconds: 45,
				next_run_at: "2026-08-22T11:00:00Z",
				last_run_at: null,
				last_run_outcome: null,
				created_at: "2026-08-22T10:00:00Z",
				updated_at: "2026-08-22T10:30:00Z",
			},
			null,
			200,
		);
	});

	const schedule = await new Stormedo("sm_key_test_secret", {
		baseUrl: "https://api.stormedo.test/",
	}).updateSchedule("sch_123", {
		request: {
			url: "https://example.com/cache",
			method: "DELETE",
			timeout: { seconds: 45 },
		},
	});

	assert.equal(call.input, "https://api.stormedo.test/schedules/sch_123");
	assert.equal(call.init.method, "PATCH");
	assert.deepEqual(JSON.parse(call.init.body), {
		request: {
			url: "https://example.com/cache",
			method: "DELETE",
			timeout: "45s",
		},
	});
	assert.equal(schedule.method, "DELETE");
	assert.equal(schedule.timeoutSeconds, 45);
});

test("parses a schedule with an unknown timing type", async (t) => {
	t.mock.method(globalThis, "fetch", async () =>
		apiResponse(
			{
				id: "sch_123",
				name: "launch",
				timing: { type: "once", run_at: "2026-09-13T00:00:00Z" },
				status: "active",
				request: {
					url: "https://example.com/launch",
					method: "GET",
					body: null,
					headers: {},
					max_attempts: 7,
					timeout_seconds: 50,
				},
				next_run_at: "2026-09-13T00:00:00Z",
				last_run_at: null,
				last_run_outcome: null,
				created_at: "2026-08-22T10:00:00Z",
				updated_at: "2026-08-22T10:00:00Z",
			},
			null,
			200,
		),
	);

	const schedule = await new Stormedo("sm_key_test_secret").getSchedule(
		"sch_123",
	);

	assert.deepEqual(schedule.timing, { type: "unknown", rawType: "once" });
	assert.equal(schedule.request.method, "GET");
	assert.equal(schedule.request.maxAttempts, 7);
	assert.equal(schedule.request.timeoutSeconds, 50);
});

test("rejects invalid schedule timing before submission", async () => {
	assert.throws(() => intervalTiming({ minutes: 0 }), RangeError);
	assert.throws(() => cronTiming("0 * *", "UTC"), TypeError);

	const stormedo = new Stormedo("sm_key_test_secret", {
		baseUrl: "https://api.stormedo.test/",
	});
	await assert.rejects(
		stormedo.createSchedule({
			name: "sync-inventory",
			timing: { type: "weekly" },
			url: "https://example.com/inventory/sync",
		}),
		TypeError,
	);
	await assert.rejects(
		stormedo.createSchedule({
			name: "sync-inventory",
			timing: cronTiming("0 * * * *", "UTC"),
			url: "https://example.com/inventory/sync",
			timeout: { minutes: 6 },
		}),
		RangeError,
	);
	await assert.rejects(
		stormedo.updateSchedule("sch_123", {
			request: {
				url: "https://example.com/inventory/sync",
				timeout: { seconds: 0 },
			},
		}),
		RangeError,
	);
});

function apiResponse(data, error = null, status = 202) {
	return new Response(
		JSON.stringify({
			success: error === null,
			data,
			error,
			meta: null,
			request_id: "server-request-id",
		}),
		{
			status,
			headers: { "Content-Type": "application/json" },
		},
	);
}
