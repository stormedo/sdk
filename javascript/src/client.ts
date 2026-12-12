import type {
	BatchRequest,
	CreateScheduleInput,
	CreateScheduleOptions,
	CronTiming,
	DeliveryDuration,
	EnqueuedRequest,
	FailedRequestReplay,
	IntervalTiming,
	IntervalTimingInput,
	ListRequestsOptions,
	ReplayedRequest,
	ReplayFailedRequestsOptions,
	ReplayRequestOptions,
	RequestActionOptions,
	RequestAttempt,
	RequestCancellation,
	RequestDetail,
	RequestListPage,
	RequestRetryDecision,
	RequestSummary,
	ScheduleDetail,
	ScheduleRequest,
	ScheduleSummary,
	ScheduleTiming,
	ScheduleTimingDefinition,
	SendBatchOptions,
	SendJsonOptions,
	SendOptions,
	SendRawOptions,
	SkippedReplay,
	StormedoOptions,
	UpdateScheduleInput,
} from "./client-types.js";
import { StormedoError } from "./errors.js";

const DEFAULT_BASE_URL = "https://api.stormedo.com";
const MAX_BATCH_REQUESTS = 100;
const MAX_DELIVERY_DELAY_SECONDS = 30 * 24 * 60 * 60;
const MAX_DELIVERY_TIMEOUT_SECONDS = 5 * 60;
const MIN_RETRY_MAX_WAIT_SECONDS = 60 * 60;
const MAX_RETRY_MAX_WAIT_SECONDS = 24 * 60 * 60;
const MAX_REPLAY_FAILED_LIMIT = 100;
const MAX_SCHEDULE_INTERVAL_MINUTES = 43_200;

export function cronTiming(expression: string, timezone: string): CronTiming {
	validateCronTiming(expression, timezone);
	return { type: "cron", expression, timezone };
}

export function intervalTiming(input: IntervalTimingInput): IntervalTiming {
	if (typeof input !== "object" || input === null) {
		throw new TypeError("Schedule interval must be a duration object.");
	}
	const everyMinutes =
		durationComponent(input.days, "days") * 24 * 60 +
		durationComponent(input.hours, "hours") * 60 +
		durationComponent(input.minutes, "minutes");
	validateIntervalTiming(everyMinutes, input.startsAt, false);
	return {
		type: "interval",
		everyMinutes,
		...(input.startsAt === undefined ? {} : { startsAt: input.startsAt }),
	};
}

interface ApiEnvelope {
	readonly success: boolean;
	readonly data: unknown;
	readonly error: unknown;
	readonly request_id: string;
}

interface ClientRequest {
	readonly method: "GET" | "POST" | "PATCH" | "DELETE";
	readonly headers: Headers;
	readonly body: BodyInit | undefined;
	readonly signal: AbortSignal | undefined;
	readonly retryNetworkError: boolean;
}

export class Stormedo {
	readonly #token: string;
	readonly #baseUrl: URL;

	constructor(token: string, options: StormedoOptions = {}) {
		if (typeof window !== "undefined") {
			throw new TypeError(
				"The Stormedo API client cannot be used in a browser because it requires a secret project API key.",
			);
		}
		if (typeof token !== "string" || token.trim().length === 0) {
			throw new TypeError("Stormedo token must be a non-empty string.");
		}
		if (token !== token.trim()) {
			throw new TypeError(
				"Stormedo token must not contain surrounding whitespace.",
			);
		}

		this.#token = token;
		this.#baseUrl = normalizeBaseUrl(options.baseUrl ?? DEFAULT_BASE_URL);
	}

	async send(url: string, options: SendOptions = {}): Promise<EnqueuedRequest> {
		if (isRawSendOptions(options)) {
			return this.#sendRaw(url, options);
		}
		return this.#sendJson(url, options);
	}

	async sendBatch(
		requests: readonly BatchRequest[],
		options: SendBatchOptions = {},
	): Promise<readonly EnqueuedRequest[]> {
		validateBatchRequests(requests);
		const payload = {
			requests: requests.map((request) => ({
				...advancedPayload(request.url, request),
				...(request.idempotencyKey === undefined
					? {}
					: { idempotency_key: request.idempotencyKey }),
			})),
		};
		const headers = this.#jsonHeaders(
			options.idempotencyKey ?? crypto.randomUUID(),
		);
		return this.#request(
			"requests/batch",
			{
				method: "POST",
				headers,
				body: JSON.stringify(payload),
				signal: options.signal,
				retryNetworkError: true,
			},
			(value) => mapBatch(value, payload.requests.length),
		);
	}

	async listRequests(
		options: ListRequestsOptions = {},
	): Promise<RequestListPage> {
		const endpoint = this.#url("requests");
		setQueryParameter(endpoint, "status", options.status);
		setQueryParameter(endpoint, "search", options.search);
		setQueryParameter(endpoint, "method", options.method);
		setQueryParameter(endpoint, "source", options.source);
		setQueryParameter(endpoint, "from", options.from);
		setQueryParameter(endpoint, "to", options.to);
		setQueryParameter(endpoint, "cursor", options.cursor);
		if (options.limit !== undefined) {
			endpoint.searchParams.set("limit", String(options.limit));
		}

		return this.#request(
			endpoint,
			{
				method: "GET",
				headers: new Headers(),
				body: undefined,
				signal: options.signal,
				retryNetworkError: true,
			},
			mapRequestListPage,
		);
	}

	async getRequest(
		requestId: string,
		options: RequestActionOptions = {},
	): Promise<RequestDetail> {
		return this.#request(
			`requests/${encodeURIComponent(requestId)}`,
			{
				method: "GET",
				headers: new Headers(),
				body: undefined,
				signal: options.signal,
				retryNetworkError: true,
			},
			mapRequestDetail,
		);
	}

	async listRequestAttempts(
		requestId: string,
		options: RequestActionOptions = {},
	): Promise<readonly RequestAttempt[]> {
		return this.#request(
			`requests/${encodeURIComponent(requestId)}/attempts`,
			{
				method: "GET",
				headers: new Headers(),
				body: undefined,
				signal: options.signal,
				retryNetworkError: true,
			},
			mapAttempts,
		);
	}

	async cancelRequest(
		requestId: string,
		options: RequestActionOptions = {},
	): Promise<RequestCancellation> {
		return this.#request(
			`requests/${encodeURIComponent(requestId)}/cancel`,
			{
				method: "POST",
				headers: new Headers(),
				body: undefined,
				signal: options.signal,
				retryNetworkError: true,
			},
			mapCancellation,
		);
	}

	async replayRequest(
		requestId: string,
		options: ReplayRequestOptions = {},
	): Promise<EnqueuedRequest> {
		return this.#request(
			`requests/${encodeURIComponent(requestId)}/replay`,
			{
				method: "POST",
				headers: this.#idempotencyHeaders(
					options.idempotencyKey ?? crypto.randomUUID(),
				),
				body: undefined,
				signal: options.signal,
				retryNetworkError: true,
			},
			mapEnqueuedRequest,
		);
	}

	async replayFailedRequests(
		options: ReplayFailedRequestsOptions = {},
	): Promise<FailedRequestReplay> {
		const payload = replayFailedPayload(options);
		return this.#request(
			"requests/replay",
			{
				method: "POST",
				headers: this.#jsonHeadersWithoutIdempotency(),
				body: JSON.stringify(payload),
				signal: options.signal,
				retryNetworkError: false,
			},
			mapFailedRequestReplay,
		);
	}

	async replayAllFailedRequests(
		options: ReplayFailedRequestsOptions = {},
	): Promise<FailedRequestReplay> {
		const replayed: ReplayedRequest[] = [];
		const skipped: SkippedReplay[] = [];
		let cursor = options.cursor;
		let firstCall = true;
		for (;;) {
			let page: FailedRequestReplay;
			try {
				page = await this.replayFailedRequests({
					...options,
					...(cursor === undefined ? {} : { cursor }),
				});
			} catch (error) {
				if (!firstCall && isPlanLimitError(error)) {
					return {
						replayed,
						skipped,
						stoppedByPlanLimit: true,
						hasMore: true,
						nextCursor: cursor ?? null,
					};
				}
				throw error;
			}
			firstCall = false;
			replayed.push(...page.replayed);
			skipped.push(...page.skipped);
			if (
				page.stoppedByPlanLimit ||
				!page.hasMore ||
				page.nextCursor === null
			) {
				return {
					replayed,
					skipped,
					stoppedByPlanLimit: page.stoppedByPlanLimit,
					hasMore: page.hasMore,
					nextCursor: page.nextCursor,
				};
			}
			cursor = page.nextCursor;
		}
	}

	async createSchedule(
		input: CreateScheduleInput,
		options: CreateScheduleOptions = {},
	): Promise<ScheduleSummary> {
		validateScheduleName(input.name);
		const payload = {
			name: input.name,
			timing: scheduleTimingPayload(input.timing, true),
			request: scheduleRequestPayload(input),
		};
		return this.#request(
			"schedules",
			{
				method: "POST",
				headers: this.#jsonHeaders(
					options.idempotencyKey ?? crypto.randomUUID(),
				),
				body: JSON.stringify(payload),
				signal: options.signal,
				retryNetworkError: true,
			},
			mapScheduleSummary,
		);
	}

	async listSchedules(
		options: RequestActionOptions = {},
	): Promise<readonly ScheduleSummary[]> {
		return this.#request(
			"schedules",
			{
				method: "GET",
				headers: new Headers(),
				body: undefined,
				signal: options.signal,
				retryNetworkError: true,
			},
			mapSchedules,
		);
	}

	async getSchedule(
		scheduleId: string,
		options: RequestActionOptions = {},
	): Promise<ScheduleDetail> {
		return this.#request(
			`schedules/${encodeURIComponent(scheduleId)}`,
			{
				method: "GET",
				headers: new Headers(),
				body: undefined,
				signal: options.signal,
				retryNetworkError: true,
			},
			mapScheduleDetail,
		);
	}

	async updateSchedule(
		scheduleId: string,
		input: UpdateScheduleInput,
		options: RequestActionOptions = {},
	): Promise<ScheduleSummary> {
		if (input.name !== undefined) {
			validateScheduleName(input.name);
		}
		if (
			input.name === undefined &&
			input.timing === undefined &&
			input.request === undefined
		) {
			throw new TypeError("At least one schedule field must be provided.");
		}
		const payload = {
			...(input.name === undefined ? {} : { name: input.name }),
			...(input.timing === undefined
				? {}
				: { timing: scheduleTimingPayload(input.timing) }),
			...(input.request === undefined
				? {}
				: { request: scheduleRequestPayload(input.request) }),
		};
		return this.#request(
			`schedules/${encodeURIComponent(scheduleId)}`,
			{
				method: "PATCH",
				headers: this.#jsonHeadersWithoutIdempotency(),
				body: JSON.stringify(payload),
				signal: options.signal,
				retryNetworkError: false,
			},
			mapScheduleSummary,
		);
	}

	async pauseSchedule(
		scheduleId: string,
		options: RequestActionOptions = {},
	): Promise<ScheduleSummary> {
		return this.#scheduleAction(scheduleId, "pause", options.signal);
	}

	async resumeSchedule(
		scheduleId: string,
		options: RequestActionOptions = {},
	): Promise<ScheduleSummary> {
		return this.#scheduleAction(scheduleId, "resume", options.signal);
	}

	async deleteSchedule(
		scheduleId: string,
		options: RequestActionOptions = {},
	): Promise<void> {
		await this.#requestNoContent(
			`schedules/${encodeURIComponent(scheduleId)}`,
			{
				method: "DELETE",
				headers: new Headers(),
				body: undefined,
				signal: options.signal,
				retryNetworkError: false,
			},
		);
	}

	async #scheduleAction(
		scheduleId: string,
		action: "pause" | "resume",
		signal: AbortSignal | undefined,
	): Promise<ScheduleSummary> {
		return this.#request(
			`schedules/${encodeURIComponent(scheduleId)}/${action}`,
			{
				method: "POST",
				headers: new Headers(),
				body: undefined,
				signal,
				retryNetworkError: true,
			},
			mapScheduleSummary,
		);
	}

	async #sendJson(
		url: string,
		options: SendJsonOptions,
	): Promise<EnqueuedRequest> {
		return this.#request(
			"requests",
			{
				method: "POST",
				headers: this.#jsonHeaders(
					options.idempotencyKey ?? crypto.randomUUID(),
				),
				body: JSON.stringify(advancedPayload(url, options)),
				signal: options.signal,
				retryNetworkError: true,
			},
			mapEnqueuedRequest,
		);
	}

	async #sendRaw(
		url: string,
		options: SendRawOptions,
	): Promise<EnqueuedRequest> {
		const timing = deliveryTimingPayload(options);
		validateMaxAttempts(options.maxAttempts);
		const endpoint = this.#url("send");
		endpoint.searchParams.set("url", url);
		setQueryParameter(endpoint, "method", options.method);
		setQueryParameter(endpoint, "delay", timing.delay);
		setQueryParameter(endpoint, "deliver_at", timing.deliverAt);
		setQueryParameter(endpoint, "timeout", timing.timeout);
		setQueryParameter(endpoint, "max_wait", retryMaxWait(options.maxWait));
		setQueryParameter(endpoint, "queue", options.queue);
		if (options.maxAttempts !== undefined) {
			endpoint.searchParams.set("max_attempts", String(options.maxAttempts));
		}

		const headers = this.#idempotencyHeaders(
			options.idempotencyKey ?? crypto.randomUUID(),
		);
		if (options.contentType !== undefined) {
			headers.set("Content-Type", options.contentType);
		}
		for (const [name, value] of Object.entries(options.headers ?? {})) {
			headers.set(`X-Forward-${name}`, value);
		}

		const body =
			typeof options.rawBody === "string"
				? options.rawBody
				: new Uint8Array(options.rawBody);
		return this.#request(
			endpoint,
			{
				method: "POST",
				headers,
				body,
				signal: options.signal,
				retryNetworkError: true,
			},
			mapEnqueuedRequest,
		);
	}

	async #request<T>(
		path: string | URL,
		request: ClientRequest,
		map: (value: unknown) => T,
	): Promise<T> {
		return parseApiResponse(await this.#fetchResponse(path, request), map);
	}

	async #requestNoContent(
		path: string | URL,
		request: ClientRequest,
	): Promise<void> {
		const result = await this.#fetchResponse(path, request);
		if (result.response.status === 204) return;
		parseApiResponse(result, () => {
			throw new TypeError("Expected an empty response.");
		});
	}

	async #fetchResponse(
		path: string | URL,
		request: ClientRequest,
	): Promise<ApiResponse> {
		const endpoint = typeof path === "string" ? this.#url(path) : path;
		request.headers.set("Authorization", `Bearer ${this.#token}`);
		return fetchWithNetworkRetry(endpoint, request);
	}

	#jsonHeaders(idempotencyKey: string): Headers {
		const headers = this.#idempotencyHeaders(idempotencyKey);
		headers.set("Content-Type", "application/json");
		return headers;
	}

	#jsonHeadersWithoutIdempotency(): Headers {
		const headers = new Headers();
		headers.set("Content-Type", "application/json");
		return headers;
	}

	#idempotencyHeaders(idempotencyKey: string): Headers {
		const headers = new Headers();
		validateIdempotencyKey(idempotencyKey);
		if (!/^[ -~]+$/.test(idempotencyKey)) {
			throw new TypeError("Idempotency-Key headers must be ASCII.");
		}
		headers.set("Idempotency-Key", idempotencyKey);
		return headers;
	}

	#url(path: string): URL {
		return new URL(path.replace(/^\/+/, ""), this.#baseUrl);
	}
}

function advancedPayload(
	url: string,
	options: SendJsonOptions | BatchRequest,
): Record<string, unknown> {
	const timing = deliveryTimingPayload(options);
	validateMaxAttempts(options.maxAttempts);
	const maxWait = retryMaxWait(options.maxWait);
	return {
		url,
		...(options.method === undefined ? {} : { method: options.method }),
		...(options.headers === undefined ? {} : { headers: options.headers }),
		...("body" in options && options.body !== undefined
			? { body: options.body }
			: {}),
		...(timing.delay === undefined ? {} : { delay: timing.delay }),
		...(timing.deliverAt === undefined ? {} : { deliver_at: timing.deliverAt }),
		...(timing.timeout === undefined ? {} : { timeout: timing.timeout }),
		...(options.maxAttempts === undefined && maxWait === undefined
			? {}
			: {
					retry: {
						...(options.maxAttempts === undefined
							? {}
							: { max_attempts: options.maxAttempts }),
						backoff: "exponential",
						...(maxWait === undefined ? {} : { max_wait: maxWait }),
					},
				}),
		...(options.queue === undefined ? {} : { queue: options.queue }),
		...(options.metadata === undefined ? {} : { metadata: options.metadata }),
	};
}

function scheduleTimingPayload(
	timing: ScheduleTiming,
	requireFutureStart = false,
): Record<string, unknown> {
	if (typeof timing !== "object" || timing === null) {
		throw new TypeError(
			"Schedule timing must use cronTiming or intervalTiming.",
		);
	}
	const timingType: unknown = Reflect.get(timing, "type");
	if (timingType === "cron") {
		const cron = timing as CronTiming;
		validateCronTiming(cron.expression, cron.timezone);
		return {
			type: "cron",
			expression: cron.expression,
			timezone: cron.timezone,
		};
	}
	if (timingType !== "interval") {
		throw new TypeError(
			"Schedule timing must use cronTiming or intervalTiming.",
		);
	}
	const interval = timing as IntervalTiming;
	validateIntervalTiming(
		interval.everyMinutes,
		interval.startsAt,
		requireFutureStart,
	);
	return {
		type: "interval",
		every_seconds: interval.everyMinutes * 60,
		...(interval.startsAt === undefined
			? {}
			: { starts_at: interval.startsAt.toISOString() }),
	};
}

function scheduleRequestPayload(
	request: ScheduleRequest,
): Record<string, unknown> {
	validateScheduleUrl(request.url);
	validateMaxAttempts(request.maxAttempts);
	const timing = deliveryTimingPayload(request);
	const maxWait = retryMaxWait(request.maxWait);
	return {
		url: request.url,
		...(request.method === undefined ? {} : { method: request.method }),
		...(request.body === undefined ? {} : { body: request.body }),
		...(request.headers === undefined ? {} : { headers: request.headers }),
		...(timing.timeout === undefined ? {} : { timeout: timing.timeout }),
		...(request.maxAttempts === undefined && maxWait === undefined
			? {}
			: {
					retry: {
						...(request.maxAttempts === undefined
							? {}
							: { max_attempts: request.maxAttempts }),
						...(maxWait === undefined ? {} : { max_wait: maxWait }),
					},
				}),
	};
}

function validateScheduleName(name: string): void {
	if (typeof name !== "string") {
		throw new TypeError("Schedule name must be a string.");
	}
	const normalized = name.trim();
	if (
		normalized.length === 0 ||
		new TextEncoder().encode(normalized).length > 120
	) {
		throw new TypeError("Schedule name must contain between 1 and 120 bytes.");
	}
}

function validateCronTiming(expression: string, timezone: string): void {
	if (typeof expression !== "string") {
		throw new TypeError("Cron expression must be a string.");
	}
	const normalizedExpression = expression.trim();
	if (
		normalizedExpression.length === 0 ||
		new TextEncoder().encode(normalizedExpression).length > 255 ||
		normalizedExpression.split(/\s+/).length !== 5
	) {
		throw new TypeError("Cron expression must be a five-field expression.");
	}
	if (typeof timezone !== "string") {
		throw new TypeError("Cron timezone must be a string.");
	}
	const normalizedTimezone = timezone.trim();
	if (
		normalizedTimezone.length === 0 ||
		new TextEncoder().encode(normalizedTimezone).length > 64
	) {
		throw new TypeError("Cron timezone must contain between 1 and 64 bytes.");
	}
}

function validateIntervalTiming(
	everyMinutes: number,
	startsAt: Date | undefined,
	requireFutureStart: boolean,
): void {
	if (
		!Number.isSafeInteger(everyMinutes) ||
		everyMinutes < 1 ||
		everyMinutes > MAX_SCHEDULE_INTERVAL_MINUTES
	) {
		throw new RangeError(
			`Schedule interval must be a whole number between 1 and ${MAX_SCHEDULE_INTERVAL_MINUTES} minutes.`,
		);
	}
	if (startsAt === undefined) {
		return;
	}
	if (!(startsAt instanceof Date) || Number.isNaN(startsAt.getTime())) {
		throw new TypeError("Schedule start time must be a valid Date.");
	}
	if (requireFutureStart && startsAt.getTime() <= Date.now()) {
		throw new RangeError("Schedule start time must be in the future.");
	}
}

function durationComponent(value: number | undefined, name: string): number {
	if (value === undefined) {
		return 0;
	}
	if (!Number.isSafeInteger(value) || value < 0) {
		throw new RangeError(
			`Duration ${name} must be a non-negative whole number.`,
		);
	}
	return value;
}

function deliveryTimingPayload(options: {
	readonly delay?: DeliveryDuration;
	readonly deliverAt?: Date;
	readonly timeout?: DeliveryDuration;
}): { delay?: string; deliverAt?: string; timeout?: string } {
	if (options.delay !== undefined && options.deliverAt !== undefined) {
		throw new TypeError("delay and deliverAt cannot be used together.");
	}
	return {
		...(options.delay === undefined
			? {}
			: {
					delay: `${deliveryDurationSeconds(
						options.delay,
						"Delivery delay",
						MAX_DELIVERY_DELAY_SECONDS,
					)}s`,
				}),
		...(options.deliverAt === undefined
			? {}
			: { deliverAt: deliveryTimestamp(options.deliverAt) }),
		...(options.timeout === undefined
			? {}
			: {
					timeout: `${deliveryDurationSeconds(
						options.timeout,
						"Request timeout",
						MAX_DELIVERY_TIMEOUT_SECONDS,
					)}s`,
				}),
	};
}

function retryMaxWait(
	maxWait: DeliveryDuration | undefined,
): string | undefined {
	if (maxWait === undefined) {
		return undefined;
	}
	return `${deliveryDurationSeconds(
		maxWait,
		"Retry max wait",
		MAX_RETRY_MAX_WAIT_SECONDS,
		MIN_RETRY_MAX_WAIT_SECONDS,
	)}s`;
}

function replayFailedPayload(
	options: ReplayFailedRequestsOptions,
): Record<string, unknown> {
	if (
		options.limit !== undefined &&
		(!Number.isInteger(options.limit) ||
			options.limit < 1 ||
			options.limit > MAX_REPLAY_FAILED_LIMIT)
	) {
		throw new RangeError(
			`limit must be a whole number between 1 and ${MAX_REPLAY_FAILED_LIMIT}.`,
		);
	}
	return {
		...(options.search === undefined ? {} : { search: options.search }),
		...(options.method === undefined ? {} : { method: options.method }),
		...(options.source === undefined ? {} : { source: options.source }),
		...(options.from === undefined ? {} : { from: options.from }),
		...(options.to === undefined ? {} : { to: options.to }),
		...(options.cursor === undefined ? {} : { cursor: options.cursor }),
		...(options.limit === undefined ? {} : { limit: options.limit }),
	};
}

function isPlanLimitError(error: unknown): boolean {
	return (
		error instanceof StormedoError &&
		error.status === 429 &&
		error.code === "plan_limit_exceeded"
	);
}

function deliveryDurationSeconds(
	duration: DeliveryDuration,
	name: string,
	maximum: number,
	minimum = 1,
): number {
	if (typeof duration !== "object" || duration === null) {
		throw new TypeError(`${name} must be a duration object.`);
	}
	const seconds =
		durationComponent(duration.days, "days") * 24 * 60 * 60 +
		durationComponent(duration.hours, "hours") * 60 * 60 +
		durationComponent(duration.minutes, "minutes") * 60 +
		durationComponent(duration.seconds, "seconds");
	if (
		!Number.isSafeInteger(seconds) ||
		seconds < minimum ||
		seconds > maximum
	) {
		throw new RangeError(
			`${name} must be between ${minimum} and ${maximum} seconds.`,
		);
	}
	return seconds;
}

function deliveryTimestamp(value: Date): string {
	if (!(value instanceof Date) || Number.isNaN(value.getTime())) {
		throw new TypeError("deliverAt must be a valid Date.");
	}
	if (
		Math.abs(value.getTime() - Date.now()) >
		MAX_DELIVERY_DELAY_SECONDS * 1_000
	) {
		throw new RangeError(
			"deliverAt must be within 30 days of the current time.",
		);
	}
	return value.toISOString();
}

function validateIdempotencyKey(key: string): void {
	if (!key.trim() || new TextEncoder().encode(key).length > 255 || /\p{Cc}/u.test(key)) {
		throw new TypeError("Expected a nonblank idempotency key of at most 255 bytes without control characters.");
	}
}

function validateBatchRequests(requests: readonly BatchRequest[]): void {
	if (!Array.isArray(requests)) {
		throw new TypeError("Batch requests must be an array.");
	}
	if (requests.length < 1 || requests.length > MAX_BATCH_REQUESTS) {
		throw new RangeError(
			`A batch must contain between 1 and ${MAX_BATCH_REQUESTS} requests.`,
		);
	}
	const idempotencyKeys = new Set<string>();
	for (const request of requests) {
		if (typeof request !== "object" || request === null) {
			throw new TypeError("Every batch item must be a request object.");
		}
		if (request.idempotencyKey === undefined) {
			continue;
		}
		validateIdempotencyKey(request.idempotencyKey);
		if (idempotencyKeys.has(request.idempotencyKey)) {
			throw new TypeError(
				"Per-item idempotency keys must be unique within a batch.",
			);
		}
		idempotencyKeys.add(request.idempotencyKey);
	}
}

function validateScheduleUrl(url: string): void {
	if (typeof url !== "string") {
		throw new TypeError("Schedule URL must be a string.");
	}
	let parsed: URL;
	try {
		parsed = new URL(url);
	} catch (cause) {
		throw new TypeError("Schedule URL must be an absolute HTTP or HTTPS URL.", {
			cause,
		});
	}
	if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
		throw new TypeError("Schedule URL must be an absolute HTTP or HTTPS URL.");
	}
}

function validateMaxAttempts(maxAttempts: number | undefined): void {
	if (maxAttempts === undefined) {
		return;
	}
	if (!Number.isInteger(maxAttempts) || maxAttempts < 1 || maxAttempts > 20) {
		throw new RangeError(
			"maxAttempts must be a whole number between 1 and 20.",
		);
	}
}

interface ApiResponse {
	readonly response: Response;
	readonly body: string;
}

function parseApiResponse<T>(
	{ response, body }: ApiResponse,
	map: (value: unknown) => T,
): T {
	const headerRequestId = response.headers.get("x-request-id");
	let payload: unknown;
	try {
		payload = JSON.parse(body);
	} catch (cause) {
		throw new StormedoError("Stormedo returned an invalid JSON response.", {
			code: "invalid_response",
			status: response.status,
			requestId: headerRequestId,
			cause,
		});
	}

	const envelope = isApiEnvelope(payload) ? payload : null;
	const requestId = envelope?.request_id || headerRequestId;
	if (!envelope || !isApiError(envelope.error)) {
		throw new StormedoError("Stormedo returned an invalid API response.", {
			code: "invalid_response",
			status: response.status,
			requestId,
		});
	}

	if (!response.ok || !envelope.success) {
		throw new StormedoError(
			envelope.error?.message ?? `Stormedo returned HTTP ${response.status}.`,
			{
				code: envelope.error?.code ?? "http_error",
				status: response.status,
				requestId,
				details: envelope.error?.details,
			},
		);
	}

	if (envelope.data === null) {
		throw new StormedoError("Stormedo returned a response without data.", {
			code: "invalid_response",
			status: response.status,
			requestId,
		});
	}

	try {
		return map(envelope.data);
	} catch (cause) {
		throw new StormedoError("Stormedo returned invalid data.", {
			code: "invalid_response",
			status: response.status,
			requestId,
			cause,
		});
	}
}

async function fetchWithNetworkRetry(
	endpoint: URL,
	request: ClientRequest,
): Promise<ApiResponse> {
	const attempts = request.retryNetworkError ? 2 : 1;
	for (let attempt = 0; attempt < attempts; attempt += 1) {
		try {
			const response = await fetch(endpoint, {
				method: request.method,
				headers: request.headers,
				redirect: "error",
				...(request.body === undefined ? {} : { body: request.body }),
				...(request.signal === undefined ? {} : { signal: request.signal }),
			});
			const body = await response.text();
			return { response, body };
		} catch (cause) {
			if (request.signal?.aborted || attempt + 1 === attempts) {
				throw new StormedoError("Could not connect to Stormedo.", {
					code: request.signal?.aborted ? "request_aborted" : "network_error",
					cause,
				});
			}
		}
	}

	throw new StormedoError("Could not connect to Stormedo.", {
		code: "network_error",
	});
}

function normalizeBaseUrl(value: string | URL): URL {
	const url = new URL(value);
	if (url.protocol !== "https:" && url.protocol !== "http:") {
		throw new TypeError("Stormedo baseUrl must use HTTP or HTTPS.");
	}
	if (url.username || url.password || url.search || url.hash) {
		throw new TypeError(
			"Stormedo baseUrl must not include credentials, a query, or a fragment.",
		);
	}
	if (!url.pathname.endsWith("/")) {
		url.pathname += "/";
	}
	return url;
}

function setQueryParameter(
	url: URL,
	name: string,
	value: string | undefined,
): void {
	if (value !== undefined) {
		url.searchParams.set(name, value);
	}
}

function isRawSendOptions(options: SendOptions): options is SendRawOptions {
	return options.rawBody !== undefined;
}

function isApiEnvelope(value: unknown): value is ApiEnvelope {
	if (!isRecord(value)) {
		return false;
	}
	return (
		typeof value.success === "boolean" &&
		"data" in value &&
		"error" in value &&
		typeof value.request_id === "string"
	);
}

function isApiError(value: unknown): value is {
	code: string;
	message: string;
	details?: unknown;
} | null {
	return value === null || (
		isRecord(value) &&
		typeof value.code === "string" &&
		typeof value.message === "string"
	);
}

function isRecord(value: unknown): value is Record<string, unknown> {
	return typeof value === "object" && value !== null && !Array.isArray(value);
}

function record(value: unknown): Record<string, unknown> {
	if (!isRecord(value)) throw new TypeError("Expected an object.");
	return value;
}
function array(value: unknown): unknown[] {
	if (!Array.isArray(value)) throw new TypeError("Expected an array.");
	return value;
}
function string(value: unknown): string {
	if (typeof value !== "string") throw new TypeError("Expected a string.");
	return value;
}
function integer(value: unknown): number {
	if (typeof value !== "number" || !Number.isSafeInteger(value))
		throw new TypeError("Expected an integer.");
	return value;
}
function boolean(value: unknown): boolean {
	if (typeof value !== "boolean") throw new TypeError("Expected a boolean.");
	return value;
}
function nullable<T>(value: unknown, read: (value: unknown) => T): T | null {
	return value === null || value === undefined ? null : read(value);
}
function strings(value: unknown): Record<string, string> {
	const result = record(value);
	for (const item of Object.values(result)) string(item);
	return result as Record<string, string>;
}
function mapEnqueuedRequest(value: unknown): EnqueuedRequest {
	const request = record(value);
	return {
		id: string(request.id),
		projectId: string(request.project_id),
		replayedFromRequestId: nullable(request.replayed_from_request_id, string),
		status: string(request.status),
		scheduledAt: nullable(request.scheduled_at, string),
		createdAt: string(request.created_at),
	};
}
function mapBatch(value: unknown, expected: number): readonly EnqueuedRequest[] {
	const items = array(record(value).requests);
	if (items.length !== expected) throw new TypeError("Unexpected batch result count.");
	return items.map(mapEnqueuedRequest);
}
function mapRequestListPage(value: unknown): RequestListPage {
	const page = record(value);
	return {
		items: array(page.items).map(mapRequestSummary),
		nextCursor: nullable(page.next_cursor, string),
		historyRetentionDays: integer(page.history_retention_days),
		historyCutoffAt: string(page.history_cutoff_at),
		hasHiddenHistory: boolean(page.has_hidden_history),
	};
}
function mapRequestSummary(value: unknown): RequestSummary {
	const request = record(value);
	return {
		id: string(request.id),
		replayedFromRequestId: nullable(request.replayed_from_request_id, string),
		scheduleId: nullable(request.schedule_id, string),
		url: string(request.url),
		method: string(request.method),
		queue: string(request.queue),
		status: string(request.status),
		scheduledAt: nullable(request.scheduled_at, string),
		createdAt: string(request.created_at),
		startedAt: nullable(request.started_at, string),
		completedAt: nullable(request.completed_at, string),
	};
}
function mapRequestDetail(value: unknown): RequestDetail {
	const request = record(value);
	return {
		...mapRequestSummary(request),
		maxAttempts: integer(request.max_attempts),
		maxWaitSeconds: integer(request.max_wait_seconds),
		timeoutSeconds: integer(request.timeout_seconds),
		metadata: strings(request.metadata),
		contentType: nullable(request.content_type, string),
		headers: strings(request.headers),
		updatedAt: string(request.updated_at),
		cancelledAt: nullable(request.cancelled_at, string),
		attempts: mapAttempts(request.attempts),
	};
}
function mapAttempts(value: unknown): readonly RequestAttempt[] {
	return array(value).map(mapRequestAttempt);
}
function mapRequestAttempt(value: unknown): RequestAttempt {
	const attempt = record(value);
	return {
		attemptNumber: integer(attempt.attempt_number),
		status: string(attempt.status),
		responseStatusCode: nullable(attempt.response_status_code, integer),
		errorMessage: nullable(attempt.error_message, string),
		durationMs: integer(attempt.duration_ms),
		startedAt: string(attempt.started_at),
		completedAt: string(attempt.completed_at),
		retry: nullable(attempt.retry, mapRetryDecision),
	};
}
function mapRetryDecision(value: unknown): RequestRetryDecision {
	const retry = record(value);
	return {
		reason: string(retry.reason),
		retryAfterRaw: nullable(retry.retry_after_raw, string),
		retryAfterTruncated: boolean(retry.retry_after_truncated),
		retryAfterEscaped: boolean(retry.retry_after_escaped),
		retryAfterStatus: nullable(retry.retry_after_status, string),
		retryAfterDelayMs: nullable(retry.retry_after_delay_ms, integer),
		backoffDelayMs: integer(retry.backoff_delay_ms),
		selectedDelayMs: integer(retry.selected_delay_ms),
		delaySource: string(retry.delay_source),
		nextAttemptAt: string(retry.next_attempt_at),
	};
}
function mapCancellation(value: unknown): RequestCancellation {
	const result = record(value);
	return {
		id: string(result.id),
		status: string(result.status),
	};
}
function scheduleFields(schedule: Record<string, unknown>) {
	return {
		id: string(schedule.id),
		name: string(schedule.name),
		timing: mapScheduleTiming(schedule.timing),
		status: string(schedule.status),
		nextRunAt: nullable(schedule.next_run_at, string),
		lastRunAt: nullable(schedule.last_run_at, string),
		lastRunOutcome: nullable(schedule.last_run_outcome, string),
		createdAt: string(schedule.created_at),
		updatedAt: string(schedule.updated_at),
	};
}
function mapScheduleSummary(value: unknown): ScheduleSummary {
	const schedule = record(value);
	return {
		...scheduleFields(schedule),
		url: string(schedule.url),
		method: string(schedule.method),
		maxAttempts: integer(schedule.max_attempts),
		maxWaitSeconds: integer(schedule.max_wait_seconds),
		timeoutSeconds: integer(schedule.timeout_seconds),
	};
}
function mapSchedules(value: unknown): readonly ScheduleSummary[] {
	return array(value).map(mapScheduleSummary);
}
function mapScheduleDetail(value: unknown): ScheduleDetail {
	const schedule = record(value);
	const request = record(schedule.request);
	if (!("body" in request)) throw new TypeError("Missing schedule body.");
	return {
		...scheduleFields(schedule),
		request: {
			url: string(request.url),
			method: string(request.method),
			body: request.body as ScheduleDetail["request"]["body"],
			headers: strings(request.headers),
			maxAttempts: integer(request.max_attempts),
			maxWaitSeconds: integer(request.max_wait_seconds),
			timeoutSeconds: integer(request.timeout_seconds),
		},
	};
}
function mapFailedRequestReplay(value: unknown): FailedRequestReplay {
	const result = record(value);
	return {
		replayed: array(result.replayed).map((item) => {
			const pair = record(item);
			return {
				sourceRequestId: string(pair.source_request_id),
				requestId: string(pair.request_id),
			};
		}),
		skipped: array(result.skipped).map((item) => {
			const skip = record(item);
			return {
				sourceRequestId: string(skip.source_request_id),
				reason: string(skip.reason),
				message: string(skip.message),
			};
		}),
		stoppedByPlanLimit: boolean(result.stopped_by_plan_limit),
		hasMore: boolean(result.has_more),
		nextCursor: nullable(result.next_cursor, string),
	};
}
function mapScheduleTiming(value: unknown): ScheduleTimingDefinition {
	const timing = record(value);
	const type = string(timing.type);
	if (type === "cron")
		return {
			type,
			expression: string(timing.expression),
			timezone: string(timing.timezone),
		};
	if (type === "interval")
		return {
			type,
			everySeconds: integer(timing.every_seconds),
			startsAt: string(timing.starts_at),
		};
	return { type: "unknown", rawType: type };
}
