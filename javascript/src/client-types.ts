export type JsonValue =
	| null
	| boolean
	| number
	| string
	| readonly JsonValue[]
	| { readonly [key: string]: JsonValue };

export type RequestMethod = "GET" | "POST" | "PUT" | "PATCH" | "DELETE";

export type RequestStatus =
	| "scheduled"
	| "queued"
	| "delivering"
	| "succeeded"
	| "failed"
	| "cancelled";

export type RequestSource = "api" | "recurring" | "replay";

export interface StormedoOptions {
	readonly baseUrl?: string | URL;
}

export interface DeliveryDuration {
	readonly days?: number;
	readonly hours?: number;
	readonly minutes?: number;
	readonly seconds?: number;
}

interface SendBaseOptions {
	readonly method?: RequestMethod;
	readonly headers?: Readonly<Record<string, string>>;
	readonly delay?: DeliveryDuration;
	readonly deliverAt?: Date;
	readonly timeout?: DeliveryDuration;
	readonly maxAttempts?: number;
	readonly maxWait?: DeliveryDuration;
	readonly queue?: string;
	readonly idempotencyKey?: string;
	readonly signal?: AbortSignal;
}

export interface SendJsonOptions extends SendBaseOptions {
	readonly body?: JsonValue;
	readonly metadata?: Readonly<Record<string, string>>;
	readonly rawBody?: never;
	readonly contentType?: never;
}

export interface SendRawOptions extends SendBaseOptions {
	readonly rawBody: string | Uint8Array;
	readonly contentType?: string;
	readonly body?: never;
	readonly metadata?: never;
}

export type SendOptions = SendJsonOptions | SendRawOptions;

export interface BatchRequest {
	readonly url: string;
	readonly method?: RequestMethod;
	readonly headers?: Readonly<Record<string, string>>;
	readonly body?: JsonValue;
	readonly delay?: DeliveryDuration;
	readonly deliverAt?: Date;
	readonly timeout?: DeliveryDuration;
	readonly maxAttempts?: number;
	readonly maxWait?: DeliveryDuration;
	readonly queue?: string;
	readonly metadata?: Readonly<Record<string, string>>;
	readonly idempotencyKey?: string;
}

export interface SendBatchOptions {
	readonly idempotencyKey?: string;
	readonly signal?: AbortSignal;
}

export interface RequestActionOptions {
	readonly signal?: AbortSignal;
}

export interface ListRequestsOptions extends RequestActionOptions {
	readonly status?: RequestStatus;
	readonly search?: string;
	readonly method?: RequestMethod;
	readonly source?: RequestSource;
	readonly from?: string;
	readonly to?: string;
	readonly cursor?: string;
	readonly limit?: number;
}

export interface ReplayRequestOptions extends RequestActionOptions {
	readonly idempotencyKey?: string;
}

export interface ReplayFailedRequestsOptions extends RequestActionOptions {
	readonly search?: string;
	readonly method?: RequestMethod;
	readonly source?: RequestSource;
	readonly from?: string;
	readonly to?: string;
	readonly cursor?: string;
	readonly limit?: number;
}

export interface ReplayedRequest {
	readonly sourceRequestId: string;
	readonly requestId: string;
}

export interface SkippedReplay {
	readonly sourceRequestId: string;
	readonly reason:
		| "destination_rejected"
		| "invalid_source"
		| (string & {});
	readonly message: string;
}

export interface FailedRequestReplay {
	readonly replayed: readonly ReplayedRequest[];
	readonly skipped: readonly SkippedReplay[];
	readonly stoppedByPlanLimit: boolean;
	readonly hasMore: boolean;
	readonly nextCursor: string | null;
}

export interface CronTiming {
	readonly type: "cron";
	readonly expression: string;
	readonly timezone: string;
}

export interface IntervalTiming {
	readonly type: "interval";
	readonly everyMinutes: number;
	readonly startsAt?: Date;
}

export type IntervalTimingInput = {
	readonly startsAt?: Date;
} & (
	| {
			readonly days: number;
			readonly hours?: number;
			readonly minutes?: number;
	  }
	| {
			readonly days?: number;
			readonly hours: number;
			readonly minutes?: number;
	  }
	| {
			readonly days?: number;
			readonly hours?: number;
			readonly minutes: number;
	  }
);

export type ScheduleTiming = CronTiming | IntervalTiming;

export interface ScheduleRequest {
	readonly url: string;
	readonly method?: RequestMethod;
	readonly body?: JsonValue;
	readonly headers?: Readonly<Record<string, string>>;
	readonly timeout?: DeliveryDuration;
	readonly maxAttempts?: number;
	readonly maxWait?: DeliveryDuration;
}

export interface CreateScheduleInput extends ScheduleRequest {
	readonly name: string;
	readonly timing: ScheduleTiming;
}

export interface CreateScheduleOptions {
	readonly idempotencyKey?: string;
	readonly signal?: AbortSignal;
}

export interface UpdateScheduleInput {
	readonly name?: string;
	readonly timing?: ScheduleTiming;
	readonly request?: ScheduleRequest;
}

export type ScheduleTimingDefinition =
	| {
			readonly type: "cron";
			readonly expression: string;
			readonly timezone: string;
	  }
	| {
			readonly type: "interval";
			readonly everySeconds: number;
			readonly startsAt: string;
	  }
	| {
			/** A timing type this SDK version does not know yet. */
			readonly type: "unknown";
			readonly rawType: string;
	  };

export interface ScheduleSummary {
	readonly id: string;
	readonly name: string;
	readonly timing: ScheduleTimingDefinition;
	readonly status: "active" | "paused" | (string & {});
	readonly url: string;
	readonly method: RequestMethod | (string & {});
	readonly maxAttempts: number;
	readonly maxWaitSeconds: number;
	readonly timeoutSeconds: number;
	readonly nextRunAt: string | null;
	readonly lastRunAt: string | null;
	readonly lastRunOutcome:
		| "enqueued"
		| "skipped_usage_limit"
		| (string & {})
		| null;
	readonly createdAt: string;
	readonly updatedAt: string;
}

export interface ScheduleRequestDefinition {
	readonly url: string;
	readonly method: RequestMethod | (string & {});
	readonly body: JsonValue;
	readonly headers: Readonly<Record<string, string>>;
	readonly maxAttempts: number;
	readonly maxWaitSeconds: number;
	readonly timeoutSeconds: number;
}

export interface ScheduleDetail {
	readonly id: string;
	readonly name: string;
	readonly timing: ScheduleTimingDefinition;
	readonly status: "active" | "paused" | (string & {});
	readonly request: ScheduleRequestDefinition;
	readonly nextRunAt: string | null;
	readonly lastRunAt: string | null;
	readonly lastRunOutcome:
		| "enqueued"
		| "skipped_usage_limit"
		| (string & {})
		| null;
	readonly createdAt: string;
	readonly updatedAt: string;
}

export interface EnqueuedRequest {
	readonly id: string;
	readonly projectId: string;
	readonly replayedFromRequestId: string | null;
	readonly status: RequestStatus | (string & {});
	readonly scheduledAt: string | null;
	readonly createdAt: string;
}

export interface RequestSummary {
	readonly id: string;
	readonly replayedFromRequestId: string | null;
	readonly scheduleId: string | null;
	readonly url: string;
	readonly method: RequestMethod | (string & {});
	readonly queue: string;
	readonly status: RequestStatus | (string & {});
	readonly scheduledAt: string | null;
	readonly createdAt: string;
	readonly startedAt: string | null;
	readonly completedAt: string | null;
}

export interface RequestListPage {
	readonly items: readonly RequestSummary[];
	readonly nextCursor: string | null;
	readonly historyRetentionDays: number;
	readonly historyCutoffAt: string;
	readonly hasHiddenHistory: boolean;
}

export interface RequestCancellation {
	readonly id: string;
	readonly status: "cancellation_requested" | "cancelled" | (string & {});
}

export interface RequestRetryDecision {
	readonly reason:
		| "network_error"
		| "timeout"
		| "http_408"
		| "http_429"
		| "http_5xx"
		| (string & {});
	readonly retryAfterRaw: string | null;
	readonly retryAfterTruncated: boolean;
	readonly retryAfterEscaped: boolean;
	readonly retryAfterStatus:
		| "valid"
		| "invalid"
		| "capped"
		| (string & {})
		| null;
	readonly retryAfterDelayMs: number | null;
	readonly backoffDelayMs: number;
	readonly selectedDelayMs: number;
	readonly delaySource:
		| "exponential_backoff"
		| "retry_after"
		| (string & {});
	readonly nextAttemptAt: string;
}

export interface RequestAttempt {
	readonly attemptNumber: number;
	readonly status: "succeeded" | "failed" | (string & {});
	readonly responseStatusCode: number | null;
	readonly errorMessage: string | null;
	readonly durationMs: number;
	readonly startedAt: string;
	readonly completedAt: string;
	readonly retry: RequestRetryDecision | null;
}

export interface RequestDetail {
	readonly id: string;
	readonly replayedFromRequestId: string | null;
	readonly scheduleId: string | null;
	readonly url: string;
	readonly method: RequestMethod | (string & {});
	readonly maxAttempts: number;
	readonly maxWaitSeconds: number;
	readonly timeoutSeconds: number;
	readonly queue: string;
	readonly metadata: Readonly<Record<string, string>>;
	readonly contentType: string | null;
	readonly headers: Readonly<Record<string, string>>;
	readonly status: RequestStatus | (string & {});
	readonly scheduledAt: string | null;
	readonly createdAt: string;
	readonly updatedAt: string;
	readonly startedAt: string | null;
	readonly completedAt: string | null;
	readonly cancelledAt: string | null;
	readonly attempts: readonly RequestAttempt[];
}
