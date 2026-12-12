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
		maxWait: { days: 1 },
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
	assert.equal(endpoint.searchParams.get("max_wait"), "86400s");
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
				{
					id: "req_audit",
					project_id: "prj_123",
					status: "queued",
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
				maxWait: { hours: 6 },
				idempotencyKey: "order-ord_123",
			},
			{ url: "https://example.com/audit", maxWait: { hours: 2 } },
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
				retry: {
					max_attempts: 4,
					backoff: "exponential",
					max_wait: "21600s",
				},
				idempotency_key: "order-ord_123",
			},
			{
				url: "https://example.com/audit",
				retry: { backoff: "exponential", max_wait: "7200s" },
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
				max_wait_seconds: 43_200,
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
		maxWait: { hours: 12 },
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
			retry: { max_attempts: 4, max_wait: "43200s" },
		},
	});
	assert.equal(schedule.method, "PUT");
	assert.equal(schedule.maxAttempts, 4);
	assert.equal(schedule.timeoutSeconds, 120);
	assert.equal(schedule.maxWaitSeconds, 43_200);
});

test("updates a schedule request method, timeout and max wait", async (t) => {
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
				max_wait_seconds: 3_600,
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
			maxWait: { hours: 1 },
		},
	});

	assert.equal(call.input, "https://api.stormedo.test/schedules/sch_123");
	assert.equal(call.init.method, "PATCH");
	assert.deepEqual(JSON.parse(call.init.body), {
		request: {
			url: "https://example.com/cache",
			method: "DELETE",
			timeout: "45s",
			retry: { max_wait: "3600s" },
		},
	});
	assert.equal(schedule.method, "DELETE");
	assert.equal(schedule.timeoutSeconds, 45);
	assert.equal(schedule.maxWaitSeconds, 3_600);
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
					max_wait_seconds: 86_400,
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
	assert.equal(schedule.request.maxWaitSeconds, 86_400);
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

test("rejects a retry max wait outside one hour to one day", async (t) => {
	const fetch = t.mock.method(globalThis, "fetch", async () => {
		throw new Error("unexpected request");
	});
	const stormedo = new Stormedo("sm_key_test_secret", {
		baseUrl: "https://api.stormedo.test/",
	});
	await assert.rejects(
		stormedo.send("https://example.com/hook", { maxWait: { minutes: 59 } }),
		RangeError,
	);
	await assert.rejects(
		stormedo.send("https://example.com/hook", {
			rawBody: "ping",
			maxWait: { days: 1, seconds: 1 },
		}),
		RangeError,
	);
	await assert.rejects(
		stormedo.sendBatch([
			{ url: "https://example.com/hook", maxWait: { days: 2 } },
		]),
		RangeError,
	);
	await assert.rejects(
		stormedo.createSchedule({
			name: "nightly",
			timing: cronTiming("0 0 * * *", "UTC"),
			url: "https://example.com/hook",
			maxWait: { seconds: 3_599 },
		}),
		RangeError,
	);
	assert.equal(fetch.mock.callCount(), 0);
});

test("replays one page of failed requests", async (t) => {
	let call;
	t.mock.method(globalThis, "fetch", async (input, init) => {
		call = { input: String(input), init };
		return apiResponse(
			{
				replayed: [
					{ source_request_id: "req_old", request_id: "req_new" },
				],
				skipped: [
					{
						source_request_id: "req_bad",
						reason: "destination_rejected",
						message: "Destination URL must use HTTPS",
					},
				],
				stopped_by_plan_limit: false,
				has_more: true,
				next_cursor: "cur_2",
			},
			null,
			200,
		);
	});

	const result = await new Stormedo("sm_key_test_secret", {
		baseUrl: "https://api.stormedo.test/",
	}).replayFailedRequests({
		search: "billing.example.com",
		method: "POST",
		from: "2026-12-01T00:00:00Z",
		limit: 50,
	});

	assert.equal(call.input, "https://api.stormedo.test/requests/replay");
	assert.equal(call.init.method, "POST");
	assert.deepEqual(JSON.parse(call.init.body), {
		search: "billing.example.com",
		method: "POST",
		from: "2026-12-01T00:00:00Z",
		limit: 50,
	});
	assert.deepEqual(result, {
		replayed: [{ sourceRequestId: "req_old", requestId: "req_new" }],
		skipped: [
			{
				sourceRequestId: "req_bad",
				reason: "destination_rejected",
				message: "Destination URL must use HTTPS",
			},
		],
		stoppedByPlanLimit: false,
		hasMore: true,
		nextCursor: "cur_2",
	});
	await assert.rejects(
		new Stormedo("sm_key_test_secret").replayFailedRequests({ limit: 101 }),
		RangeError,
	);
});

test("replays every failed request by following the cursor", async (t) => {
	const bodies = [];
	const pages = [
		replayPage(["req_1"], true, "cur_2"),
		replayPage(["req_2"], true, "cur_3"),
		replayPage(["req_3"], false, null),
	];
	t.mock.method(globalThis, "fetch", async (_input, init) => {
		bodies.push(JSON.parse(init.body));
		return apiResponse(pages.shift(), null, 200);
	});

	const result = await new Stormedo("sm_key_test_secret", {
		baseUrl: "https://api.stormedo.test/",
	}).replayAllFailedRequests({ source: "api" });

	assert.deepEqual(bodies, [
		{ source: "api" },
		{ source: "api", cursor: "cur_2" },
		{ source: "api", cursor: "cur_3" },
	]);
	assert.deepEqual(
		result.replayed.map((pair) => pair.sourceRequestId),
		["req_1", "req_2", "req_3"],
	);
	assert.equal(result.hasMore, false);
	assert.equal(result.nextCursor, null);
	assert.equal(result.stoppedByPlanLimit, false);
});

test("stops replaying failed requests at the plan limit", async (t) => {
	const pages = [
		replayPage(["req_1"], true, "cur_2"),
		{ ...replayPage(["req_2"], true, "cur_3"), stopped_by_plan_limit: true },
		replayPage(["req_3"], false, null),
	];
	const fetch = t.mock.method(globalThis, "fetch", async () =>
		apiResponse(pages.shift(), null, 200),
	);

	const result = await new Stormedo(
		"sm_key_test_secret",
	).replayAllFailedRequests();

	assert.equal(fetch.mock.callCount(), 2);
	assert.deepEqual(
		result.replayed.map((pair) => pair.sourceRequestId),
		["req_1", "req_2"],
	);
	assert.equal(result.stoppedByPlanLimit, true);
	assert.equal(result.hasMore, true);
	assert.equal(result.nextCursor, "cur_3");
});

test("keeps earlier replays when a later page hits the plan limit", async (t) => {
	const planLimit = {
		code: "plan_limit_exceeded",
		message: "Monthly request allowance exceeded.",
		details: null,
	};
	const responses = [
		() => apiResponse(replayPage(["req_1"], true, "cur_2"), null, 200),
		() => apiResponse(null, planLimit, 429),
	];
	t.mock.method(globalThis, "fetch", async () => responses.shift()());

	const result = await new Stormedo(
		"sm_key_test_secret",
	).replayAllFailedRequests();

	assert.deepEqual(
		result.replayed.map((pair) => pair.sourceRequestId),
		["req_1"],
	);
	assert.equal(result.stoppedByPlanLimit, true);
	assert.equal(result.nextCursor, "cur_2");

	t.mock.method(globalThis, "fetch", async () =>
		apiResponse(null, planLimit, 429),
	);
	await assert.rejects(
		new Stormedo("sm_key_test_secret").replayAllFailedRequests(),
		(error) =>
			error instanceof StormedoError && error.code === "plan_limit_exceeded",
	);
});

function replayPage(sourceIds, hasMore, nextCursor) {
	return {
		replayed: sourceIds.map((id) => ({
			source_request_id: id,
			request_id: `${id}_replay`,
		})),
		skipped: [],
		stopped_by_plan_limit: false,
		has_more: hasMore,
		next_cursor: nextCursor,
	};
}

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
