from __future__ import annotations

import json
import unicodedata
from collections.abc import Callable, Mapping, Sequence
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from functools import partial
from typing import Any, TypeVar
from urllib.parse import quote, urlsplit, urlunsplit
from uuid import uuid4

import httpx

from .errors import StormedoError
from .types import (
    BatchRequest,
    CronTiming,
    EnqueuedRequest,
    FailedRequestReplay,
    IntervalTiming,
    JsonValue,
    RequestAttempt,
    ReplayedRequest,
    RequestCancellation,
    RequestDetail,
    RequestListPage,
    RequestMethod,
    RequestRetryDecision,
    RequestSource,
    RequestStatus,
    RequestSummary,
    ScheduleDetail,
    ScheduleRequest,
    ScheduleRequestDefinition,
    ScheduleSummary,
    ScheduleTiming,
    ScheduleTimingDefinition,
    SkippedReplay,
    _UnsetBatchBody,
)

_DEFAULT_BASE_URL = "https://api.stormedo.com"
_MAX_BATCH_REQUESTS = 100
_MAX_DELIVERY_DELAY = timedelta(days=30)
_MAX_DELIVERY_TIMEOUT = timedelta(minutes=5)
_MIN_RETRY_MAX_WAIT = timedelta(hours=1)
_MAX_RETRY_MAX_WAIT = timedelta(days=1)
_MAX_REPLAY_FAILED_LIMIT = 100
_PLAN_LIMIT_ERROR = "plan_limit_exceeded"
_ONE_SECOND = timedelta(seconds=1)
_Result = TypeVar("_Result")


class _Unset:
    pass


_UNSET = _Unset()


@dataclass(frozen=True, slots=True)
class _RequestSpec:
    method: str
    path: str
    headers: dict[str, str]
    params: dict[str, str] | None = None
    json: object | None = None
    content: str | bytes | None = None
    retry_network_error: bool = False
    no_content: bool = False


class Stormedo:
    def __init__(
        self,
        token: str,
        *,
        base_url: str = _DEFAULT_BASE_URL,
        _transport: httpx.BaseTransport | None = None,
    ) -> None:
        self._token = _validate_token(token)
        self._client = httpx.Client(
            base_url=_normalize_base_url(base_url),
            follow_redirects=False,
            timeout=30.0,
            transport=_transport,
        )

    def close(self) -> None:
        self._client.close()

    def send(
        self,
        url: str,
        *,
        method: RequestMethod | None = None,
        headers: Mapping[str, str] | None = None,
        body: JsonValue | _Unset = _UNSET,
        raw_body: str | bytes | None = None,
        content_type: str | None = None,
        delay: timedelta | None = None,
        deliver_at: datetime | None = None,
        timeout: timedelta | None = None,
        max_attempts: int | None = None,
        max_wait: timedelta | None = None,
        queue: str | None = None,
        metadata: Mapping[str, str] | None = None,
        idempotency_key: str | None = None,
    ) -> EnqueuedRequest:
        return self._execute(
            _send_spec(
                url,
                method=method,
                headers=headers,
                body=body,
                raw_body=raw_body,
                content_type=content_type,
                delay=delay,
                deliver_at=deliver_at,
                timeout=timeout,
                max_attempts=max_attempts,
                max_wait=max_wait,
                queue=queue,
                metadata=metadata,
                idempotency_key=idempotency_key,
            ),
            _map_enqueued,
        )

    def send_batch(
        self,
        requests: Sequence[BatchRequest],
        *,
        idempotency_key: str | None = None,
    ) -> tuple[EnqueuedRequest, ...]:
        return self._execute(
            _send_batch_spec(requests, idempotency_key=idempotency_key),
            partial(_map_batch, expected=len(requests)),
        )

    def list_requests(
        self,
        *,
        status: RequestStatus | None = None,
        search: str | None = None,
        method: RequestMethod | None = None,
        source: RequestSource | None = None,
        from_: str | None = None,
        to: str | None = None,
        cursor: str | None = None,
        limit: int | None = None,
    ) -> RequestListPage:
        return self._execute(
            _list_requests_spec(
                status=status,
                search=search,
                method=method,
                source=source,
                from_=from_,
                to=to,
                cursor=cursor,
                limit=limit,
            ),
            _map_request_list_page,
        )

    def get_request(self, request_id: str) -> RequestDetail:
        return self._execute(
            _simple_spec("GET", f"requests/{_resource_id(request_id)}", retry=True),
            _map_request_detail,
        )

    def list_request_attempts(self, request_id: str) -> tuple[RequestAttempt, ...]:
        return self._execute(
            _simple_spec(
                "GET", f"requests/{_resource_id(request_id)}/attempts", retry=True
            ),
            _map_attempts,
        )

    def cancel_request(self, request_id: str) -> RequestCancellation:
        return self._execute(
            _simple_spec(
                "POST", f"requests/{_resource_id(request_id)}/cancel", retry=True
            ),
            _map_request_cancellation,
        )

    def replay_request(
        self, request_id: str, *, idempotency_key: str | None = None
    ) -> EnqueuedRequest:
        return self._execute(
            _simple_spec(
                "POST",
                f"requests/{_resource_id(request_id)}/replay",
                headers=_idempotency_headers(idempotency_key),
                retry=True,
            ),
            _map_enqueued,
        )

    def replay_failed_requests(
        self,
        *,
        search: str | None = None,
        method: RequestMethod | None = None,
        source: RequestSource | None = None,
        from_: str | None = None,
        to: str | None = None,
        cursor: str | None = None,
        limit: int | None = None,
    ) -> FailedRequestReplay:
        return self._execute(
            _replay_failed_spec(
                search=search,
                method=method,
                source=source,
                from_=from_,
                to=to,
                cursor=cursor,
                limit=limit,
            ),
            _map_failed_request_replay,
        )

    def replay_all_failed_requests(
        self,
        *,
        search: str | None = None,
        method: RequestMethod | None = None,
        source: RequestSource | None = None,
        from_: str | None = None,
        to: str | None = None,
        cursor: str | None = None,
        limit: int | None = None,
    ) -> FailedRequestReplay:
        state = _FailedReplayAccumulator(cursor)
        while True:
            try:
                page = self.replay_failed_requests(
                    search=search,
                    method=method,
                    source=source,
                    from_=from_,
                    to=to,
                    cursor=state.cursor,
                    limit=limit,
                )
            except StormedoError as error:
                return state.plan_limit_result(error)
            result = state.add(page)
            if result is not None:
                return result

    def create_schedule(
        self,
        *,
        name: str,
        timing: ScheduleTiming,
        url: str,
        method: RequestMethod | None = None,
        body: JsonValue | _Unset = _UNSET,
        headers: Mapping[str, str] | None = None,
        timeout: timedelta | None = None,
        max_attempts: int | None = None,
        max_wait: timedelta | None = None,
        idempotency_key: str | None = None,
    ) -> ScheduleSummary:
        return self._execute(
            _create_schedule_spec(
                name=name,
                timing=timing,
                url=url,
                method=method,
                body=body,
                headers=headers,
                timeout=timeout,
                max_attempts=max_attempts,
                max_wait=max_wait,
                idempotency_key=idempotency_key,
            ),
            _map_schedule_summary,
        )

    def list_schedules(self) -> tuple[ScheduleSummary, ...]:
        return self._execute(
            _simple_spec("GET", "schedules", retry=True),
            _map_schedules,
        )

    def get_schedule(self, schedule_id: str) -> ScheduleDetail:
        return self._execute(
            _simple_spec("GET", f"schedules/{_resource_id(schedule_id)}", retry=True),
            _map_schedule_detail,
        )

    def update_schedule(
        self,
        schedule_id: str,
        *,
        name: str | None = None,
        timing: ScheduleTiming | None = None,
        request: ScheduleRequest | None = None,
    ) -> ScheduleSummary:
        return self._execute(
            _update_schedule_spec(
                schedule_id, name=name, timing=timing, request=request
            ),
            _map_schedule_summary,
        )

    def pause_schedule(self, schedule_id: str) -> ScheduleSummary:
        return self._execute(
            _simple_spec(
                "POST", f"schedules/{_resource_id(schedule_id)}/pause", retry=True
            ),
            _map_schedule_summary,
        )

    def resume_schedule(self, schedule_id: str) -> ScheduleSummary:
        return self._execute(
            _simple_spec(
                "POST",
                f"schedules/{_resource_id(schedule_id)}/resume",
                retry=True,
            ),
            _map_schedule_summary,
        )

    def delete_schedule(self, schedule_id: str) -> None:
        self._execute(
            _simple_spec(
                "DELETE", f"schedules/{_resource_id(schedule_id)}", no_content=True
            ),
            _map_no_content,
        )

    def _execute(
        self, spec: _RequestSpec, map_response: Callable[[object], _Result]
    ) -> _Result:
        headers = {"Authorization": f"Bearer {self._token}", **spec.headers}
        content = _request_content(spec)
        attempts = 2 if spec.retry_network_error else 1
        for attempt in range(attempts):
            try:
                response = self._client.request(
                    spec.method,
                    spec.path,
                    headers=headers,
                    params=spec.params,
                    content=content,
                )
                return _parse_response(
                    response, no_content=spec.no_content, map_response=map_response
                )
            except httpx.TransportError as error:
                if attempt + 1 == attempts:
                    raise StormedoError(
                        "Could not connect to Stormedo.", code="network_error"
                    ) from error
        raise StormedoError("Could not connect to Stormedo.", code="network_error")


class AsyncStormedo:
    def __init__(
        self,
        token: str,
        *,
        base_url: str = _DEFAULT_BASE_URL,
        _transport: httpx.AsyncBaseTransport | None = None,
    ) -> None:
        self._token = _validate_token(token)
        self._client = httpx.AsyncClient(
            base_url=_normalize_base_url(base_url),
            follow_redirects=False,
            timeout=30.0,
            transport=_transport,
        )

    async def aclose(self) -> None:
        await self._client.aclose()

    async def send(
        self,
        url: str,
        *,
        method: RequestMethod | None = None,
        headers: Mapping[str, str] | None = None,
        body: JsonValue | _Unset = _UNSET,
        raw_body: str | bytes | None = None,
        content_type: str | None = None,
        delay: timedelta | None = None,
        deliver_at: datetime | None = None,
        timeout: timedelta | None = None,
        max_attempts: int | None = None,
        max_wait: timedelta | None = None,
        queue: str | None = None,
        metadata: Mapping[str, str] | None = None,
        idempotency_key: str | None = None,
    ) -> EnqueuedRequest:
        return await self._execute(
            _send_spec(
                url,
                method=method,
                headers=headers,
                body=body,
                raw_body=raw_body,
                content_type=content_type,
                delay=delay,
                deliver_at=deliver_at,
                timeout=timeout,
                max_attempts=max_attempts,
                max_wait=max_wait,
                queue=queue,
                metadata=metadata,
                idempotency_key=idempotency_key,
            ),
            _map_enqueued,
        )

    async def send_batch(
        self,
        requests: Sequence[BatchRequest],
        *,
        idempotency_key: str | None = None,
    ) -> tuple[EnqueuedRequest, ...]:
        return await self._execute(
            _send_batch_spec(requests, idempotency_key=idempotency_key),
            partial(_map_batch, expected=len(requests)),
        )

    async def list_requests(
        self,
        *,
        status: RequestStatus | None = None,
        search: str | None = None,
        method: RequestMethod | None = None,
        source: RequestSource | None = None,
        from_: str | None = None,
        to: str | None = None,
        cursor: str | None = None,
        limit: int | None = None,
    ) -> RequestListPage:
        return await self._execute(
            _list_requests_spec(
                status=status,
                search=search,
                method=method,
                source=source,
                from_=from_,
                to=to,
                cursor=cursor,
                limit=limit,
            ),
            _map_request_list_page,
        )

    async def get_request(self, request_id: str) -> RequestDetail:
        return await self._execute(
            _simple_spec("GET", f"requests/{_resource_id(request_id)}", retry=True),
            _map_request_detail,
        )

    async def list_request_attempts(
        self, request_id: str
    ) -> tuple[RequestAttempt, ...]:
        return await self._execute(
            _simple_spec(
                "GET", f"requests/{_resource_id(request_id)}/attempts", retry=True
            ),
            _map_attempts,
        )

    async def cancel_request(self, request_id: str) -> RequestCancellation:
        return await self._execute(
            _simple_spec(
                "POST", f"requests/{_resource_id(request_id)}/cancel", retry=True
            ),
            _map_request_cancellation,
        )

    async def replay_request(
        self, request_id: str, *, idempotency_key: str | None = None
    ) -> EnqueuedRequest:
        return await self._execute(
            _simple_spec(
                "POST",
                f"requests/{_resource_id(request_id)}/replay",
                headers=_idempotency_headers(idempotency_key),
                retry=True,
            ),
            _map_enqueued,
        )

    async def replay_failed_requests(
        self,
        *,
        search: str | None = None,
        method: RequestMethod | None = None,
        source: RequestSource | None = None,
        from_: str | None = None,
        to: str | None = None,
        cursor: str | None = None,
        limit: int | None = None,
    ) -> FailedRequestReplay:
        return await self._execute(
            _replay_failed_spec(
                search=search,
                method=method,
                source=source,
                from_=from_,
                to=to,
                cursor=cursor,
                limit=limit,
            ),
            _map_failed_request_replay,
        )

    async def replay_all_failed_requests(
        self,
        *,
        search: str | None = None,
        method: RequestMethod | None = None,
        source: RequestSource | None = None,
        from_: str | None = None,
        to: str | None = None,
        cursor: str | None = None,
        limit: int | None = None,
    ) -> FailedRequestReplay:
        state = _FailedReplayAccumulator(cursor)
        while True:
            try:
                page = await self.replay_failed_requests(
                    search=search,
                    method=method,
                    source=source,
                    from_=from_,
                    to=to,
                    cursor=state.cursor,
                    limit=limit,
                )
            except StormedoError as error:
                return state.plan_limit_result(error)
            result = state.add(page)
            if result is not None:
                return result

    async def create_schedule(
        self,
        *,
        name: str,
        timing: ScheduleTiming,
        url: str,
        method: RequestMethod | None = None,
        body: JsonValue | _Unset = _UNSET,
        headers: Mapping[str, str] | None = None,
        timeout: timedelta | None = None,
        max_attempts: int | None = None,
        max_wait: timedelta | None = None,
        idempotency_key: str | None = None,
    ) -> ScheduleSummary:
        return await self._execute(
            _create_schedule_spec(
                name=name,
                timing=timing,
                url=url,
                method=method,
                body=body,
                headers=headers,
                timeout=timeout,
                max_attempts=max_attempts,
                max_wait=max_wait,
                idempotency_key=idempotency_key,
            ),
            _map_schedule_summary,
        )

    async def list_schedules(self) -> tuple[ScheduleSummary, ...]:
        return await self._execute(
            _simple_spec("GET", "schedules", retry=True),
            _map_schedules,
        )

    async def get_schedule(self, schedule_id: str) -> ScheduleDetail:
        return await self._execute(
            _simple_spec("GET", f"schedules/{_resource_id(schedule_id)}", retry=True),
            _map_schedule_detail,
        )

    async def update_schedule(
        self,
        schedule_id: str,
        *,
        name: str | None = None,
        timing: ScheduleTiming | None = None,
        request: ScheduleRequest | None = None,
    ) -> ScheduleSummary:
        return await self._execute(
            _update_schedule_spec(
                schedule_id, name=name, timing=timing, request=request
            ),
            _map_schedule_summary,
        )

    async def pause_schedule(self, schedule_id: str) -> ScheduleSummary:
        return await self._execute(
            _simple_spec(
                "POST", f"schedules/{_resource_id(schedule_id)}/pause", retry=True
            ),
            _map_schedule_summary,
        )

    async def resume_schedule(self, schedule_id: str) -> ScheduleSummary:
        return await self._execute(
            _simple_spec(
                "POST",
                f"schedules/{_resource_id(schedule_id)}/resume",
                retry=True,
            ),
            _map_schedule_summary,
        )

    async def delete_schedule(self, schedule_id: str) -> None:
        await self._execute(
            _simple_spec(
                "DELETE", f"schedules/{_resource_id(schedule_id)}", no_content=True
            ),
            _map_no_content,
        )

    async def _execute(
        self, spec: _RequestSpec, map_response: Callable[[object], _Result]
    ) -> _Result:
        headers = {"Authorization": f"Bearer {self._token}", **spec.headers}
        content = _request_content(spec)
        attempts = 2 if spec.retry_network_error else 1
        for attempt in range(attempts):
            try:
                response = await self._client.request(
                    spec.method,
                    spec.path,
                    headers=headers,
                    params=spec.params,
                    content=content,
                )
                return _parse_response(
                    response, no_content=spec.no_content, map_response=map_response
                )
            except httpx.TransportError as error:
                if attempt + 1 == attempts:
                    raise StormedoError(
                        "Could not connect to Stormedo.", code="network_error"
                    ) from error
        raise StormedoError("Could not connect to Stormedo.", code="network_error")


def _send_spec(
    url: str,
    *,
    method: RequestMethod | None = None,
    headers: Mapping[str, str] | None = None,
    body: JsonValue | _Unset = _UNSET,
    raw_body: str | bytes | None = None,
    content_type: str | None = None,
    delay: timedelta | None = None,
    deliver_at: datetime | None = None,
    timeout: timedelta | None = None,
    max_attempts: int | None = None,
    max_wait: timedelta | None = None,
    queue: str | None = None,
    metadata: Mapping[str, str] | None = None,
    idempotency_key: str | None = None,
) -> _RequestSpec:
    timing = _delivery_timing_payload(
        delay=delay, deliver_at=deliver_at, timeout=timeout
    )
    _validate_max_attempts(max_attempts)
    max_wait_value = _retry_max_wait(max_wait)
    request_headers = _idempotency_headers(idempotency_key)
    if raw_body is not None:
        if not isinstance(body, _Unset) or metadata is not None:
            raise TypeError("raw_body cannot be combined with body or metadata")
        params = _without_none(
            {
                "url": url,
                "method": method,
                "delay": timing["delay"],
                "deliver_at": timing["deliver_at"],
                "timeout": timing["timeout"],
                "max_wait": max_wait_value,
                "queue": queue,
                "max_attempts": None if max_attempts is None else str(max_attempts),
            }
        )
        if content_type is not None:
            request_headers["Content-Type"] = content_type
        for name, value in (headers or {}).items():
            request_headers[f"X-Forward-{name}"] = value
        return _RequestSpec(
            "POST",
            "send",
            request_headers,
            params=params,
            content=raw_body,
            retry_network_error=True,
        )

    if content_type is not None:
        raise TypeError("content_type requires raw_body")
    payload: dict[str, object] = _without_none(
        {
            "url": url,
            "method": method,
            "headers": dict(headers) if headers is not None else None,
            "delay": timing["delay"],
            "deliver_at": timing["deliver_at"],
            "timeout": timing["timeout"],
            "queue": queue,
            "metadata": dict(metadata) if metadata is not None else None,
        }
    )
    if not isinstance(body, _Unset):
        payload["body"] = body
    retry = _advanced_retry_payload(max_attempts, max_wait_value)
    if retry is not None:
        payload["retry"] = retry
    request_headers["Content-Type"] = "application/json"
    return _RequestSpec(
        "POST",
        "requests",
        request_headers,
        json=payload,
        retry_network_error=True,
    )


def _send_batch_spec(
    requests: Sequence[BatchRequest], *, idempotency_key: str | None
) -> _RequestSpec:
    _validate_batch_requests(requests)
    payload = {"requests": [_batch_request_payload(request) for request in requests]}
    headers = _idempotency_headers(idempotency_key)
    headers["Content-Type"] = "application/json"
    return _RequestSpec(
        "POST", "requests/batch", headers, json=payload, retry_network_error=True
    )


def _batch_request_payload(request: BatchRequest) -> dict[str, object]:
    timing = _delivery_timing_payload(
        delay=request.delay,
        deliver_at=request.deliver_at,
        timeout=request.timeout,
    )
    _validate_max_attempts(request.max_attempts)
    max_wait = _retry_max_wait(request.max_wait)
    payload: dict[str, object] = _without_none(
        {
            "url": request.url,
            "method": request.method,
            "headers": request.headers,
            "delay": timing["delay"],
            "deliver_at": timing["deliver_at"],
            "timeout": timing["timeout"],
            "queue": request.queue,
            "metadata": request.metadata,
            "idempotency_key": request.idempotency_key,
        }
    )
    if not isinstance(request.body, _UnsetBatchBody):
        payload["body"] = request.body
    retry = _advanced_retry_payload(request.max_attempts, max_wait)
    if retry is not None:
        payload["retry"] = retry
    return payload


def _advanced_retry_payload(
    max_attempts: int | None, max_wait: str | None
) -> dict[str, object] | None:
    if max_attempts is None and max_wait is None:
        return None
    return _without_none(
        {
            "max_attempts": max_attempts,
            "backoff": "exponential",
            "max_wait": max_wait,
        }
    )


def _retry_max_wait(max_wait: object) -> str | None:
    if max_wait is None:
        return None
    seconds = _duration_seconds(
        max_wait, "retry max wait", _MAX_RETRY_MAX_WAIT, minimum=_MIN_RETRY_MAX_WAIT
    )
    return f"{seconds}s"


def _delivery_timing_payload(
    *,
    delay: timedelta | None,
    deliver_at: datetime | None,
    timeout: timedelta | None,
) -> dict[str, str | None]:
    if delay is not None and deliver_at is not None:
        raise TypeError("delay and deliver_at cannot be used together")
    return {
        "delay": (
            None
            if delay is None
            else f"{_duration_seconds(delay, 'delivery delay', _MAX_DELIVERY_DELAY)}s"
        ),
        "deliver_at": (None if deliver_at is None else _delivery_timestamp(deliver_at)),
        "timeout": (
            None
            if timeout is None
            else f"{_duration_seconds(timeout, 'request timeout', _MAX_DELIVERY_TIMEOUT)}s"
        ),
    }


def _duration_seconds(
    value: object, name: str, maximum: timedelta, *, minimum: timedelta = _ONE_SECOND
) -> int:
    if not isinstance(value, timedelta):
        raise TypeError(f"{name} must be a timedelta")
    if value % _ONE_SECOND != timedelta():
        raise ValueError(f"{name} must use whole seconds")
    seconds = value // _ONE_SECOND
    minimum_seconds = minimum // _ONE_SECOND
    maximum_seconds = maximum // _ONE_SECOND
    if not minimum_seconds <= seconds <= maximum_seconds:
        raise ValueError(
            f"{name} must be between {minimum_seconds} and {maximum_seconds} seconds"
        )
    return seconds


def _delivery_timestamp(value: datetime) -> str:
    if not isinstance(value, datetime):
        raise TypeError("deliver_at must be a datetime")
    if value.utcoffset() is None:
        raise ValueError("deliver_at must include a timezone")
    value = value.astimezone(timezone.utc)
    now = datetime.now(timezone.utc)
    if not now - _MAX_DELIVERY_DELAY <= value <= now + _MAX_DELIVERY_DELAY:
        raise ValueError("deliver_at must be within 30 days of the current time")
    return value.isoformat().replace("+00:00", "Z")


def _validate_batch_requests(requests: Sequence[BatchRequest]) -> None:
    if not 1 <= len(requests) <= _MAX_BATCH_REQUESTS:
        raise ValueError(
            f"a batch must contain between 1 and {_MAX_BATCH_REQUESTS} requests"
        )
    idempotency_keys: set[str] = set()
    for request in requests:
        if not isinstance(request, BatchRequest):
            raise TypeError("every batch item must be a BatchRequest")
        if request.idempotency_key is None:
            continue
        _validate_idempotency_key(request.idempotency_key)
        if request.idempotency_key in idempotency_keys:
            raise ValueError("per-item idempotency keys must be unique within a batch")
        idempotency_keys.add(request.idempotency_key)


def _list_requests_spec(
    *,
    status: RequestStatus | None = None,
    search: str | None = None,
    method: RequestMethod | None = None,
    source: RequestSource | None = None,
    from_: str | None = None,
    to: str | None = None,
    cursor: str | None = None,
    limit: int | None = None,
) -> _RequestSpec:
    params = _without_none(
        {
            "status": status,
            "search": search,
            "method": method,
            "source": source,
            "from": from_,
            "to": to,
            "cursor": cursor,
            "limit": None if limit is None else str(limit),
        }
    )
    return _RequestSpec("GET", "requests", {}, params=params, retry_network_error=True)


def _replay_failed_spec(
    *,
    search: str | None,
    method: RequestMethod | None,
    source: RequestSource | None,
    from_: str | None,
    to: str | None,
    cursor: str | None,
    limit: int | None,
) -> _RequestSpec:
    if limit is not None and (
        isinstance(limit, bool)
        or not isinstance(limit, int)
        or not 1 <= limit <= _MAX_REPLAY_FAILED_LIMIT
    ):
        raise ValueError(f"limit must be between 1 and {_MAX_REPLAY_FAILED_LIMIT}")
    payload = _without_none(
        {
            "search": search,
            "method": method,
            "source": source,
            "from": from_,
            "to": to,
            "cursor": cursor,
            "limit": limit,
        }
    )
    return _RequestSpec(
        "POST",
        "requests/replay",
        {"Content-Type": "application/json"},
        json=payload,
    )


class _FailedReplayAccumulator:
    def __init__(self, cursor: str | None) -> None:
        self.cursor = cursor
        self.first_call = True
        self.replayed: list[ReplayedRequest] = []
        self.skipped: list[SkippedReplay] = []

    def plan_limit_result(self, error: StormedoError) -> FailedRequestReplay:
        if self.first_call or error.status != 429 or error.code != _PLAN_LIMIT_ERROR:
            raise error
        return FailedRequestReplay(
            replayed=tuple(self.replayed),
            skipped=tuple(self.skipped),
            stopped_by_plan_limit=True,
            has_more=True,
            next_cursor=self.cursor,
        )

    def add(self, page: FailedRequestReplay) -> FailedRequestReplay | None:
        self.first_call = False
        self.replayed.extend(page.replayed)
        self.skipped.extend(page.skipped)
        if page.stopped_by_plan_limit or not page.has_more or page.next_cursor is None:
            return FailedRequestReplay(
                replayed=tuple(self.replayed),
                skipped=tuple(self.skipped),
                stopped_by_plan_limit=page.stopped_by_plan_limit,
                has_more=page.has_more,
                next_cursor=page.next_cursor,
            )
        self.cursor = page.next_cursor
        return None


def _create_schedule_spec(
    *,
    name: str,
    timing: ScheduleTiming,
    url: str,
    method: RequestMethod | None,
    body: JsonValue | _Unset,
    headers: Mapping[str, str] | None,
    timeout: timedelta | None,
    max_attempts: int | None,
    max_wait: timedelta | None,
    idempotency_key: str | None,
) -> _RequestSpec:
    _validate_schedule_name(name)
    request: dict[str, object] = {"url": url}
    if method is not None:
        request["method"] = method
    if not isinstance(body, _Unset):
        request["body"] = body
    if headers is not None:
        request["headers"] = dict(headers)
    if timeout is not None:
        request["timeout"] = timeout
    if max_attempts is not None:
        request["max_attempts"] = max_attempts
    if max_wait is not None:
        request["max_wait"] = max_wait
    payload = {
        "name": name,
        "timing": _timing_payload(timing, require_future_start=True),
        "request": _schedule_request_payload(request),
    }
    api_headers = _idempotency_headers(idempotency_key)
    api_headers["Content-Type"] = "application/json"
    return _RequestSpec(
        "POST", "schedules", api_headers, json=payload, retry_network_error=True
    )


def _update_schedule_spec(
    schedule_id: str,
    *,
    name: str | None,
    timing: ScheduleTiming | None,
    request: ScheduleRequest | None,
) -> _RequestSpec:
    if name is None and timing is None and request is None:
        raise ValueError("at least one schedule field must be provided")
    payload: dict[str, object] = {}
    if name is not None:
        _validate_schedule_name(name)
        payload["name"] = name
    if timing is not None:
        payload["timing"] = _timing_payload(timing, require_future_start=False)
    if request is not None:
        payload["request"] = _schedule_request_payload(request)
    return _RequestSpec(
        "PATCH",
        f"schedules/{_resource_id(schedule_id)}",
        {"Content-Type": "application/json"},
        json=payload,
    )


def _timing_payload(
    timing: ScheduleTiming, *, require_future_start: bool
) -> dict[str, object]:
    if isinstance(timing, CronTiming):
        validated = CronTiming(timing.expression, timing.timezone)
        return {
            "type": "cron",
            "expression": validated.expression,
            "timezone": validated.timezone,
        }
    if not isinstance(timing, IntervalTiming):
        raise TypeError("timing must be created with cron_timing or interval_timing")
    validated = IntervalTiming(timing.every, timing.starts_at)
    if (
        require_future_start
        and validated.starts_at is not None
        and validated.starts_at <= datetime.now(timezone.utc)
    ):
        raise ValueError("schedule start time must be in the future")
    payload: dict[str, object] = {
        "type": "interval",
        "every_seconds": validated.every // timedelta(seconds=1),
    }
    if validated.starts_at is not None:
        payload["starts_at"] = (
            validated.starts_at.astimezone(timezone.utc)
            .isoformat()
            .replace("+00:00", "Z")
        )
    return payload


def _schedule_request_payload(request: Mapping[str, object]) -> dict[str, object]:
    url = request.get("url")
    _validate_schedule_url(url)
    max_attempts = request.get("max_attempts")
    _validate_max_attempts(max_attempts)
    timeout = request.get("timeout")
    max_wait = _retry_max_wait(request.get("max_wait"))
    payload = {
        name: value
        for name, value in request.items()
        if name not in ("max_attempts", "max_wait", "timeout")
    }
    if timeout is not None:
        payload["timeout"] = (
            f"{_duration_seconds(timeout, 'request timeout', _MAX_DELIVERY_TIMEOUT)}s"
        )
    retry = _without_none({"max_attempts": max_attempts, "max_wait": max_wait})
    if retry:
        payload["retry"] = retry
    return payload


def _validate_schedule_name(name: object) -> None:
    if not isinstance(name, str):
        raise TypeError("schedule name must be a string")
    normalized = name.strip()
    if not normalized or len(normalized.encode()) > 120:
        raise ValueError("schedule name must contain between 1 and 120 bytes")


def _validate_schedule_url(url: object) -> None:
    if not isinstance(url, str):
        raise TypeError("schedule URL must be a string")
    try:
        parsed = urlsplit(url)
        _ = parsed.port
    except ValueError as error:
        raise ValueError(
            "schedule URL must be an absolute HTTP or HTTPS URL"
        ) from error
    if parsed.scheme not in {"http", "https"} or parsed.hostname is None:
        raise ValueError("schedule URL must be an absolute HTTP or HTTPS URL")


def _validate_max_attempts(max_attempts: object) -> None:
    if max_attempts is None:
        return
    if (
        isinstance(max_attempts, bool)
        or not isinstance(max_attempts, int)
        or not 1 <= max_attempts <= 20
    ):
        raise ValueError("max_attempts must be between 1 and 20")


def _simple_spec(
    method: str,
    path: str,
    *,
    headers: dict[str, str] | None = None,
    retry: bool = False,
    no_content: bool = False,
) -> _RequestSpec:
    return _RequestSpec(
        method,
        path,
        headers or {},
        retry_network_error=retry,
        no_content=no_content,
    )


def _request_content(spec: _RequestSpec) -> str | bytes | None:
    if spec.json is None:
        return spec.content
    return json.dumps(
        spec.json, ensure_ascii=False, separators=(",", ":"), allow_nan=False
    ).encode("utf-8")


def _parse_response(
    response: httpx.Response,
    *,
    no_content: bool,
    map_response: Callable[[object], _Result],
) -> _Result:
    if no_content and response.status_code == 204:
        return map_response(None)
    request_id = response.headers.get("x-request-id")
    try:
        envelope = response.json()
    except (ValueError, RecursionError) as error:
        raise StormedoError(
            "Stormedo returned an invalid JSON response.",
            code="invalid_response",
            status=response.status_code,
            request_id=request_id,
        ) from error
    valid_envelope = (
        isinstance(envelope, dict)
        and isinstance(envelope.get("success"), bool)
        and "data" in envelope
        and "error" in envelope
        and isinstance(envelope.get("request_id"), str)
    )
    if valid_envelope:
        request_id = envelope["request_id"] or request_id
    if not valid_envelope or (
        envelope["error"] is not None
        and (
            not isinstance(envelope["error"], dict)
            or not isinstance(envelope["error"].get("code"), str)
            or not isinstance(envelope["error"].get("message"), str)
        )
    ):
        raise StormedoError(
            "Stormedo returned an invalid API response.",
            code="invalid_response",
            status=response.status_code,
            request_id=request_id,
        )
    error = envelope.get("error")
    if not response.is_success or not envelope["success"]:
        api_error = error if isinstance(error, dict) else {}
        raise StormedoError(
            str(
                api_error.get("message")
                or f"Stormedo returned HTTP {response.status_code}."
            ),
            code=str(api_error.get("code") or "http_error"),
            status=response.status_code,
            request_id=request_id if isinstance(request_id, str) else None,
            details=api_error.get("details"),
        )
    if envelope.get("data") is None:
        raise StormedoError(
            "Stormedo returned a response without data.",
            code="invalid_response",
            status=response.status_code,
            request_id=request_id if isinstance(request_id, str) else None,
        )
    if no_content:
        raise StormedoError(
            "Stormedo returned an unexpected API response.",
            code="invalid_response",
            status=response.status_code,
            request_id=request_id if isinstance(request_id, str) else None,
        )
    try:
        return map_response(envelope["data"])
    except (KeyError, TypeError, ValueError, RecursionError) as error:
        raise StormedoError(
            "Stormedo returned invalid data.",
            code="invalid_response",
            status=response.status_code,
            request_id=request_id,
        ) from error


def _map_enqueued(value: object) -> EnqueuedRequest:
    data = _as_dict(value)
    return EnqueuedRequest(
        id=_string(data["id"]),
        project_id=_string(data["project_id"]),
        replayed_from_request_id=_nullable(data.get("replayed_from_request_id"), _string),
        status=_string(data["status"]),
        scheduled_at=_nullable(data.get("scheduled_at"), _string),
        created_at=_string(data["created_at"]),
    )


def _map_request_summary(value: object) -> RequestSummary:
    data = _as_dict(value)
    return RequestSummary(
        id=_string(data["id"]),
        replayed_from_request_id=_nullable(data.get("replayed_from_request_id"), _string),
        schedule_id=_nullable(data.get("schedule_id"), _string),
        url=_string(data["url"]),
        method=_string(data["method"]),
        queue=_string(data["queue"]),
        status=_string(data["status"]),
        scheduled_at=_nullable(data.get("scheduled_at"), _string),
        created_at=_string(data["created_at"]),
        started_at=_nullable(data.get("started_at"), _string),
        completed_at=_nullable(data.get("completed_at"), _string),
    )


def _map_request_list_page(value: object) -> RequestListPage:
    data = _as_dict(value)
    return RequestListPage(
        items=tuple(_map_request_summary(item) for item in _as_list(data["items"])),
        next_cursor=_nullable(data.get("next_cursor"), _string),
        history_retention_days=_integer(data["history_retention_days"]),
        history_cutoff_at=_string(data["history_cutoff_at"]),
        has_hidden_history=_boolean(data["has_hidden_history"]),
    )


def _map_request_cancellation(value: object) -> RequestCancellation:
    data = _as_dict(value)
    return RequestCancellation(
        id=_string(data["id"]),
        status=_string(data["status"]),
    )


def _map_retry(value: object) -> RequestRetryDecision:
    data = _as_dict(value)
    return RequestRetryDecision(
        reason=_string(data["reason"]),
        retry_after_raw=_nullable(data.get("retry_after_raw"), _string),
        retry_after_truncated=_boolean(data["retry_after_truncated"]),
        retry_after_escaped=_boolean(data["retry_after_escaped"]),
        retry_after_status=_nullable(data.get("retry_after_status"), _string),
        retry_after_delay_ms=_nullable(data.get("retry_after_delay_ms"), _integer),
        backoff_delay_ms=_integer(data["backoff_delay_ms"]),
        selected_delay_ms=_integer(data["selected_delay_ms"]),
        delay_source=_string(data["delay_source"]),
        next_attempt_at=_string(data["next_attempt_at"]),
    )


def _map_request_attempt(value: object) -> RequestAttempt:
    data = _as_dict(value)
    return RequestAttempt(
        attempt_number=_integer(data["attempt_number"]),
        status=_string(data["status"]),
        response_status_code=_nullable(data.get("response_status_code"), _integer),
        error_message=_nullable(data.get("error_message"), _string),
        duration_ms=_integer(data["duration_ms"]),
        started_at=_string(data["started_at"]),
        completed_at=_string(data["completed_at"]),
        retry=_nullable(data.get("retry"), _map_retry),
    )


def _map_request_detail(value: object) -> RequestDetail:
    data = _as_dict(value)
    return RequestDetail(
        id=_string(data["id"]),
        replayed_from_request_id=_nullable(data.get("replayed_from_request_id"), _string),
        schedule_id=_nullable(data.get("schedule_id"), _string),
        url=_string(data["url"]),
        method=_string(data["method"]),
        max_attempts=_integer(data["max_attempts"]),
        max_wait_seconds=_integer(data["max_wait_seconds"]),
        timeout_seconds=_integer(data["timeout_seconds"]),
        queue=_string(data["queue"]),
        metadata=_string_map(data["metadata"]),
        content_type=_nullable(data.get("content_type"), _string),
        headers=_string_map(data["headers"]),
        status=_string(data["status"]),
        scheduled_at=_nullable(data.get("scheduled_at"), _string),
        created_at=_string(data["created_at"]),
        updated_at=_string(data["updated_at"]),
        started_at=_nullable(data.get("started_at"), _string),
        completed_at=_nullable(data.get("completed_at"), _string),
        cancelled_at=_nullable(data.get("cancelled_at"), _string),
        attempts=_map_attempts(data["attempts"]),
    )


def _map_schedule_summary(value: object) -> ScheduleSummary:
    data = _as_dict(value)
    return ScheduleSummary(
        id=_string(data["id"]),
        name=_string(data["name"]),
        timing=_map_timing(data["timing"]),
        status=_string(data["status"]),
        url=_string(data["url"]),
        method=_string(data["method"]),
        max_attempts=_integer(data["max_attempts"]),
        max_wait_seconds=_integer(data["max_wait_seconds"]),
        timeout_seconds=_integer(data["timeout_seconds"]),
        next_run_at=_nullable(data.get("next_run_at"), _string),
        last_run_at=_nullable(data.get("last_run_at"), _string),
        last_run_outcome=_nullable(data.get("last_run_outcome"), _string),
        created_at=_string(data["created_at"]),
        updated_at=_string(data["updated_at"]),
    )


def _map_schedule_detail(value: object) -> ScheduleDetail:
    data = _as_dict(value)
    return ScheduleDetail(
        id=_string(data["id"]),
        name=_string(data["name"]),
        timing=_map_timing(data["timing"]),
        status=_string(data["status"]),
        request=_map_schedule_request(data["request"]),
        next_run_at=_nullable(data.get("next_run_at"), _string),
        last_run_at=_nullable(data.get("last_run_at"), _string),
        last_run_outcome=_nullable(data.get("last_run_outcome"), _string),
        created_at=_string(data["created_at"]),
        updated_at=_string(data["updated_at"]),
    )


def _map_batch(value: object, *, expected: int) -> tuple[EnqueuedRequest, ...]:
    items = _as_list(_as_dict(value)["requests"])
    if len(items) != expected:
        raise ValueError("unexpected batch result count")
    return tuple(_map_enqueued(item) for item in items)


def _map_attempts(value: object) -> tuple[RequestAttempt, ...]:
    return tuple(_map_request_attempt(item) for item in _as_list(value))


def _map_schedules(value: object) -> tuple[ScheduleSummary, ...]:
    return tuple(_map_schedule_summary(item) for item in _as_list(value))


def _map_no_content(value: object) -> None:
    if value is not None:
        raise TypeError("Expected an empty response")


def _map_schedule_request(value: object) -> ScheduleRequestDefinition:
    data = _as_dict(value)
    return ScheduleRequestDefinition(
        url=_string(data["url"]),
        method=_string(data["method"]),
        body=data["body"],
        headers=_string_map(data["headers"]),
        max_attempts=_integer(data["max_attempts"]),
        max_wait_seconds=_integer(data["max_wait_seconds"]),
        timeout_seconds=_integer(data["timeout_seconds"]),
    )


def _map_failed_request_replay(value: object) -> FailedRequestReplay:
    data = _as_dict(value)
    return FailedRequestReplay(
        replayed=tuple(
            ReplayedRequest(
                source_request_id=_string(_as_dict(item)["source_request_id"]),
                request_id=_string(_as_dict(item)["request_id"]),
            )
            for item in _as_list(data["replayed"])
        ),
        skipped=tuple(
            SkippedReplay(
                source_request_id=_string(_as_dict(item)["source_request_id"]),
                reason=_string(_as_dict(item)["reason"]),
                message=_string(_as_dict(item)["message"]),
            )
            for item in _as_list(data["skipped"])
        ),
        stopped_by_plan_limit=_boolean(data["stopped_by_plan_limit"]),
        has_more=_boolean(data["has_more"]),
        next_cursor=_nullable(data.get("next_cursor"), _string),
    )


def _map_timing(value: object) -> ScheduleTimingDefinition:
    data = _as_dict(value)
    kind = _string(data["type"])
    if kind == "cron":
        return ScheduleTimingDefinition(
            type=kind,
            expression=_string(data["expression"]),
            timezone=_string(data["timezone"]),
        )
    if kind == "interval":
        return ScheduleTimingDefinition(
            type=kind,
            every_seconds=_integer(data["every_seconds"]),
            starts_at=_string(data["starts_at"]),
        )
    return ScheduleTimingDefinition(type=kind)


def _normalize_base_url(value: str) -> str:
    if not isinstance(value, str):
        raise TypeError("base_url must be an absolute HTTP or HTTPS URL")
    try:
        parsed = urlsplit(value)
    except ValueError as error:
        raise TypeError("base_url must be an absolute HTTP or HTTPS URL") from error
    if parsed.scheme not in {"http", "https"} or not parsed.netloc:
        raise TypeError("base_url must be an absolute HTTP or HTTPS URL")
    if parsed.username or parsed.password or parsed.query or parsed.fragment:
        raise TypeError("base_url must not include credentials, a query, or a fragment")
    path = parsed.path if parsed.path.endswith("/") else f"{parsed.path}/"
    return urlunsplit((parsed.scheme, parsed.netloc, path, "", ""))


def _validate_token(token: str) -> str:
    if not isinstance(token, str) or not token.strip():
        raise TypeError("token must be a non-empty string")
    if token != token.strip():
        raise TypeError("token must not contain surrounding whitespace")
    return token


def _resource_id(value: str) -> str:
    if not isinstance(value, str) or not value:
        raise TypeError("resource ID must be a non-empty string")
    return quote(value, safe="")


def _validate_idempotency_key(value: str) -> None:
    if (
        not value.strip()
        or len(value.encode()) > 255
        or any(unicodedata.category(c) == "Cc" for c in value)
    ):
        raise ValueError("expected a nonblank idempotency key of at most 255 bytes without control characters")


def _idempotency_headers(value: str | None) -> dict[str, str]:
    if value is None:
        value = str(uuid4())
    else:
        _validate_idempotency_key(value)
        if not value.isascii():
            raise ValueError("Idempotency-Key headers must be ASCII")
    return {"Idempotency-Key": value}


def _without_none(values: Mapping[str, object | None]) -> dict[str, Any]:
    return {name: value for name, value in values.items() if value is not None}


def _as_dict(value: object) -> dict[str, Any]:
    if not isinstance(value, dict):
        raise TypeError("Invalid response container")
    return value


def _as_list(value: object) -> list[object]:
    if not isinstance(value, list):
        raise TypeError("Invalid response container")
    return value


def _string(value: object) -> str:
    if not isinstance(value, str):
        raise TypeError("Expected a string")
    return value


def _integer(value: object) -> int:
    if type(value) is not int:
        raise TypeError("Expected an integer")
    return value


def _boolean(value: object) -> bool:
    if not isinstance(value, bool):
        raise TypeError("Expected a boolean")
    return value


def _nullable(value: object, read: Callable[[object], _Result]) -> _Result | None:
    return None if value is None else read(value)


def _string_map(value: object) -> dict[str, str]:
    data = _as_dict(value)
    for item in data.values():
        _string(item)
    return data
