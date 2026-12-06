from __future__ import annotations

from dataclasses import dataclass, field
from datetime import datetime, timedelta
from typing import Literal, TypedDict

from typing_extensions import NotRequired

JsonValue = None | bool | int | float | str | list["JsonValue"] | dict[str, "JsonValue"]
RequestMethod = Literal["GET", "POST", "PUT", "PATCH", "DELETE"]
RequestStatus = Literal[
    "scheduled", "queued", "delivering", "succeeded", "failed", "cancelled"
]
RequestSource = Literal["api", "recurring", "replay"]
ScheduleStatus = Literal["active", "paused"]
ScheduleRunOutcome = Literal["enqueued", "skipped_usage_limit"]


class _UnsetBatchBody:
    pass


_UNSET_BATCH_BODY = _UnsetBatchBody()


@dataclass(frozen=True, slots=True, kw_only=True)
class BatchRequest:
    url: str
    method: RequestMethod | None = None
    headers: dict[str, str] | None = None
    body: JsonValue | _UnsetBatchBody = field(default=_UNSET_BATCH_BODY, repr=False)
    delay: timedelta | None = None
    deliver_at: datetime | None = None
    timeout: timedelta | None = None
    max_attempts: int | None = None
    max_wait: timedelta | None = None
    queue: str | None = None
    metadata: dict[str, str] | None = None
    idempotency_key: str | None = None


_MIN_SCHEDULE_INTERVAL = timedelta(minutes=1)
_MAX_SCHEDULE_INTERVAL = timedelta(days=30)


@dataclass(frozen=True, slots=True)
class CronTiming:
    expression: str
    timezone: str

    def __post_init__(self) -> None:
        if not isinstance(self.expression, str):
            raise TypeError("cron expression must be a string")
        expression = self.expression.strip()
        if (
            not expression
            or len(expression.encode()) > 255
            or len(expression.split()) != 5
        ):
            raise ValueError("cron expression must be a five-field expression")
        if not isinstance(self.timezone, str):
            raise TypeError("cron timezone must be a string")
        timezone_name = self.timezone.strip()
        if not timezone_name or len(timezone_name.encode()) > 64:
            raise ValueError("cron timezone must contain between 1 and 64 bytes")


@dataclass(frozen=True, slots=True)
class IntervalTiming:
    every: timedelta
    starts_at: datetime | None = None

    def __post_init__(self) -> None:
        if not isinstance(self.every, timedelta):
            raise TypeError("schedule interval must be a timedelta")
        if not _MIN_SCHEDULE_INTERVAL <= self.every <= _MAX_SCHEDULE_INTERVAL:
            raise ValueError("schedule interval must be between one minute and 30 days")
        if self.every % _MIN_SCHEDULE_INTERVAL != timedelta():
            raise ValueError("schedule interval must use whole minutes")
        if self.starts_at is None:
            return
        if not isinstance(self.starts_at, datetime):
            raise TypeError("schedule start time must be a datetime")
        if self.starts_at.utcoffset() is None:
            raise ValueError("schedule start time must include a timezone")


ScheduleTiming = CronTiming | IntervalTiming


def cron_timing(expression: str, timezone: str) -> CronTiming:
    return CronTiming(expression=expression, timezone=timezone)


def interval_timing(
    every: timedelta, *, starts_at: datetime | None = None
) -> IntervalTiming:
    return IntervalTiming(every=every, starts_at=starts_at)


class ScheduleRequest(TypedDict):
    url: str
    method: NotRequired[RequestMethod]
    body: NotRequired[JsonValue]
    headers: NotRequired[dict[str, str]]
    timeout: NotRequired[timedelta]
    max_attempts: NotRequired[int]
    max_wait: NotRequired[timedelta]


@dataclass(frozen=True, slots=True)
class EnqueuedRequest:
    id: str
    project_id: str
    replayed_from_request_id: str | None
    status: RequestStatus | str
    scheduled_at: str | None
    created_at: str


@dataclass(frozen=True, slots=True)
class RequestSummary:
    id: str
    replayed_from_request_id: str | None
    schedule_id: str | None
    url: str
    method: RequestMethod | str
    queue: str
    status: RequestStatus | str
    scheduled_at: str | None
    created_at: str
    started_at: str | None
    completed_at: str | None


@dataclass(frozen=True, slots=True)
class RequestListPage:
    items: tuple[RequestSummary, ...]
    next_cursor: str | None
    history_retention_days: int
    history_cutoff_at: str
    has_hidden_history: bool


@dataclass(frozen=True, slots=True)
class ReplayedRequest:
    source_request_id: str
    request_id: str


@dataclass(frozen=True, slots=True)
class SkippedReplay:
    source_request_id: str
    reason: Literal["destination_rejected", "invalid_source"] | str
    message: str


@dataclass(frozen=True, slots=True)
class FailedRequestReplay:
    replayed: tuple[ReplayedRequest, ...]
    skipped: tuple[SkippedReplay, ...]
    stopped_by_plan_limit: bool
    has_more: bool
    next_cursor: str | None


@dataclass(frozen=True, slots=True)
class RequestCancellation:
    id: str
    status: Literal["cancellation_requested", "cancelled"] | str


@dataclass(frozen=True, slots=True)
class RequestRetryDecision:
    reason: (
        Literal["network_error", "timeout", "http_408", "http_429", "http_5xx"] | str
    )
    retry_after_raw: str | None
    retry_after_truncated: bool
    retry_after_escaped: bool
    retry_after_status: Literal["valid", "invalid", "capped"] | str | None
    retry_after_delay_ms: int | None
    backoff_delay_ms: int
    selected_delay_ms: int
    delay_source: Literal["exponential_backoff", "retry_after"] | str
    next_attempt_at: str


@dataclass(frozen=True, slots=True)
class RequestAttempt:
    attempt_number: int
    status: Literal["succeeded", "failed"] | str
    response_status_code: int | None
    error_message: str | None
    duration_ms: int
    started_at: str
    completed_at: str
    retry: RequestRetryDecision | None


@dataclass(frozen=True, slots=True)
class RequestDetail:
    id: str
    replayed_from_request_id: str | None
    schedule_id: str | None
    url: str
    method: RequestMethod | str
    max_attempts: int
    max_wait_seconds: int
    timeout_seconds: int
    queue: str
    metadata: dict[str, str]
    content_type: str | None
    headers: dict[str, str]
    status: RequestStatus | str
    scheduled_at: str | None
    created_at: str
    updated_at: str
    started_at: str | None
    completed_at: str | None
    cancelled_at: str | None
    attempts: tuple[RequestAttempt, ...]


@dataclass(frozen=True, slots=True)
class ScheduleTimingDefinition:
    """Schedule timing from the API.

    A ``type`` this SDK version does not know is kept as its raw string, with
    the cron and interval fields left as ``None``.
    """

    type: Literal["cron", "interval"] | str
    expression: str | None = None
    timezone: str | None = None
    every_seconds: int | None = None
    starts_at: str | None = None


@dataclass(frozen=True, slots=True)
class ScheduleSummary:
    id: str
    name: str
    timing: ScheduleTimingDefinition
    status: ScheduleStatus | str
    url: str
    method: RequestMethod | str
    max_attempts: int
    max_wait_seconds: int
    timeout_seconds: int
    next_run_at: str | None
    last_run_at: str | None
    last_run_outcome: ScheduleRunOutcome | str | None
    created_at: str
    updated_at: str


@dataclass(frozen=True, slots=True)
class ScheduleRequestDefinition:
    url: str
    method: RequestMethod | str
    body: JsonValue
    headers: dict[str, str]
    max_attempts: int
    max_wait_seconds: int
    timeout_seconds: int


@dataclass(frozen=True, slots=True)
class ScheduleDetail:
    id: str
    name: str
    timing: ScheduleTimingDefinition
    status: ScheduleStatus | str
    request: ScheduleRequestDefinition
    next_run_at: str | None
    last_run_at: str | None
    last_run_outcome: ScheduleRunOutcome | str | None
    created_at: str
    updated_at: str


@dataclass(frozen=True, slots=True)
class AuthenticatedDelivery:
    request_id: str
    project_id: str
    destination: str
    method: str
    issued_at: datetime
    expires_at: datetime
    payload_integrity: Literal["unchecked"] = "unchecked"


@dataclass(frozen=True, slots=True)
class VerifiedDelivery:
    request_id: str
    project_id: str
    destination: str
    method: str
    issued_at: datetime
    expires_at: datetime
    payload_integrity: Literal["verified"] = "verified"
