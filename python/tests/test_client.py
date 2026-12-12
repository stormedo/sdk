import asyncio
import json
from datetime import datetime, timedelta, timezone

import httpx
import pytest

from stormedo import (
    AsyncStormedo,
    BatchRequest,
    ReplayedRequest,
    ScheduleRequest,
    ScheduleTimingDefinition,
    SkippedReplay,
    Stormedo,
    StormedoError,
    cron_timing,
    interval_timing,
)

ENQUEUED_REQUEST = {
    "id": "req_123",
    "project_id": "prj_123",
    "replayed_from_request_id": None,
    "status": "scheduled",
    "scheduled_at": "2026-08-22T10:05:00Z",
    "created_at": "2026-08-22T10:00:00Z",
}


def test_send_retries_once_without_changing_the_logical_request() -> None:
    calls: list[httpx.Request] = []

    def handler(request: httpx.Request) -> httpx.Response:
        calls.append(request)
        if len(calls) == 1:
            raise httpx.ConnectError("connection reset", request=request)
        return _api_response(ENQUEUED_REQUEST)

    stormedo = Stormedo(
        "sm_key_test_secret",
        base_url="https://api.stormedo.test/",
        _transport=httpx.MockTransport(handler),
    )
    result = stormedo.send("https://example.com/webhook", body={"event": "created"})
    stormedo.close()

    assert result.id == "req_123"
    assert len(calls) == 2
    assert calls[0].headers["idempotency-key"] == calls[1].headers["idempotency-key"]
    assert calls[0].content == calls[1].content


def test_raw_send_keeps_stormedo_and_destination_credentials_separate() -> None:
    captured: httpx.Request | None = None

    def handler(request: httpx.Request) -> httpx.Response:
        nonlocal captured
        captured = request
        return _api_response(ENQUEUED_REQUEST)

    stormedo = Stormedo(
        "sm_key_test_secret",
        base_url="https://api.stormedo.test/",
        _transport=httpx.MockTransport(handler),
    )
    stormedo.send(
        "https://example.com/events",
        raw_body=b"event=created",
        content_type="application/x-www-form-urlencoded",
        headers={"Authorization": "Bearer destination-token"},
        delay=timedelta(minutes=5),
        timeout=timedelta(seconds=30),
        max_attempts=3,
        max_wait=timedelta(days=1),
    )
    stormedo.close()

    assert captured is not None
    assert captured.headers["authorization"] == "Bearer sm_key_test_secret"
    assert captured.headers["x-forward-authorization"] == "Bearer destination-token"
    assert captured.headers["content-type"] == "application/x-www-form-urlencoded"
    assert captured.url.params["max_attempts"] == "3"
    assert "retry" not in captured.url.params
    assert captured.url.params["delay"] == "300s"
    assert captured.url.params["timeout"] == "30s"
    assert captured.url.params["max_wait"] == "86400s"
    assert captured.content == b"event=created"


def test_batch_requests_are_typed_and_normalized_before_submission() -> None:
    captured: httpx.Request | None = None
    deliver_at = datetime.now(timezone.utc) + timedelta(minutes=5)

    def handler(request: httpx.Request) -> httpx.Response:
        nonlocal captured
        captured = request
        return _api_response({"requests": [ENQUEUED_REQUEST, {**ENQUEUED_REQUEST, "id": "req_audit"}]})

    stormedo = Stormedo(
        "sm_key_test_secret",
        base_url="https://api.stormedo.test/",
        _transport=httpx.MockTransport(handler),
    )
    stormedo.send_batch(
        [
            BatchRequest(
                url="https://example.com/orders",
                body={"order_id": "ord_123"},
                deliver_at=deliver_at,
                timeout=timedelta(seconds=30),
                max_attempts=4,
                max_wait=timedelta(hours=6),
                idempotency_key="order-ord_123",
            ),
            BatchRequest(url="https://example.com/audit", max_wait=timedelta(hours=2)),
        ],
        idempotency_key="daily-orders",
    )

    assert captured is not None
    assert json.loads(captured.content) == {
        "requests": [
            {
                "url": "https://example.com/orders",
                "body": {"order_id": "ord_123"},
                "deliver_at": deliver_at.isoformat().replace("+00:00", "Z"),
                "timeout": "30s",
                "retry": {
                    "max_attempts": 4,
                    "backoff": "exponential",
                    "max_wait": "21600s",
                },
                "idempotency_key": "order-ord_123",
            },
            {
                "url": "https://example.com/audit",
                "retry": {"backoff": "exponential", "max_wait": "7200s"},
            },
        ]
    }
    assert captured.headers["idempotency-key"] == "daily-orders"

    with pytest.raises(ValueError):
        stormedo.send_batch([])
    with pytest.raises(ValueError):
        stormedo.send_batch(
            [
                BatchRequest(
                    url="https://example.com/first",
                    idempotency_key="duplicate",
                ),
                BatchRequest(
                    url="https://example.com/second",
                    idempotency_key="duplicate",
                ),
            ]
        )
    stormedo.close()


def test_structured_api_errors_are_preserved() -> None:
    def handler(_request: httpx.Request) -> httpx.Response:
        return _api_response(
            None,
            status=422,
            error={
                "code": "validation_error",
                "message": "Please check your input and try again.",
                "details": {"url": ["URL is invalid"]},
            },
        )

    stormedo = Stormedo(
        "sm_key_test_secret",
        base_url="https://api.stormedo.test/",
        _transport=httpx.MockTransport(handler),
    )
    with pytest.raises(StormedoError) as raised:
        stormedo.send("not-a-url")
    stormedo.close()

    assert raised.value.code == "validation_error"
    assert raised.value.status == 422
    assert raised.value.request_id == "server-request-id"
    assert raised.value.details == {"url": ["URL is invalid"]}


def test_delete_schedule_accepts_a_successful_empty_response() -> None:
    captured_method: str | None = None

    def handler(request: httpx.Request) -> httpx.Response:
        nonlocal captured_method
        captured_method = request.method
        return httpx.Response(204)

    stormedo = Stormedo(
        "sm_key_test_secret",
        base_url="https://api.stormedo.test/",
        _transport=httpx.MockTransport(handler),
    )
    stormedo.delete_schedule("sch_123")
    stormedo.close()

    assert captured_method == "DELETE"


def test_create_schedule_uses_native_timing_and_flat_request_fields() -> None:
    captured: httpx.Request | None = None
    starts_at = datetime.now(timezone.utc) + timedelta(minutes=5)

    def handler(request: httpx.Request) -> httpx.Response:
        nonlocal captured
        captured = request
        return _api_response(
            {
                "id": "sch_123",
                "name": "sync-inventory",
                "timing": {
                    "type": "interval",
                    "every_seconds": 900,
                    "starts_at": starts_at.isoformat().replace("+00:00", "Z"),
                },
                "status": "active",
                "url": "https://example.com/inventory/sync",
                "method": "PUT",
                "max_attempts": 4,
                "max_wait_seconds": 43200,
                "timeout_seconds": 120,
                "next_run_at": starts_at.isoformat().replace("+00:00", "Z"),
                "last_run_at": None,
                "last_run_outcome": None,
                "created_at": "2026-08-22T10:00:00Z",
                "updated_at": "2026-08-22T10:00:00Z",
            },
            status=201,
        )

    stormedo = Stormedo(
        "sm_key_test_secret",
        base_url="https://api.stormedo.test/",
        _transport=httpx.MockTransport(handler),
    )
    schedule = stormedo.create_schedule(
        name="sync-inventory",
        timing=interval_timing(timedelta(minutes=15), starts_at=starts_at),
        url="https://example.com/inventory/sync",
        method="PUT",
        body={"full_sync": True},
        timeout=timedelta(minutes=2),
        max_attempts=4,
        max_wait=timedelta(hours=12),
    )
    stormedo.close()

    assert schedule.method == "PUT"
    assert schedule.max_attempts == 4
    assert schedule.timeout_seconds == 120
    assert schedule.max_wait_seconds == 43200

    assert captured is not None
    assert json.loads(captured.content) == {
        "name": "sync-inventory",
        "timing": {
            "type": "interval",
            "every_seconds": 900,
            "starts_at": starts_at.isoformat().replace("+00:00", "Z"),
        },
        "request": {
            "url": "https://example.com/inventory/sync",
            "method": "PUT",
            "body": {"full_sync": True},
            "timeout": "120s",
            "retry": {"max_attempts": 4, "max_wait": "43200s"},
        },
    }


def test_update_schedule_sends_method_timeout_and_max_wait() -> None:
    captured: httpx.Request | None = None

    def handler(request: httpx.Request) -> httpx.Response:
        nonlocal captured
        captured = request
        return _api_response(
            {
                "id": "sch_123",
                "name": "purge-cache",
                "timing": {
                    "type": "cron",
                    "expression": "0 * * * *",
                    "timezone": "UTC",
                },
                "status": "active",
                "url": "https://example.com/cache",
                "method": "DELETE",
                "max_attempts": 7,
                "max_wait_seconds": 3600,
                "timeout_seconds": 45,
                "next_run_at": "2026-08-22T11:00:00Z",
                "last_run_at": None,
                "last_run_outcome": None,
                "created_at": "2026-08-22T10:00:00Z",
                "updated_at": "2026-08-22T10:30:00Z",
            },
            status=200,
        )

    stormedo = Stormedo(
        "sm_key_test_secret",
        base_url="https://api.stormedo.test/",
        _transport=httpx.MockTransport(handler),
    )
    schedule = stormedo.update_schedule(
        "sch_123",
        request=ScheduleRequest(
            url="https://example.com/cache",
            method="DELETE",
            timeout=timedelta(seconds=45),
            max_wait=timedelta(hours=1),
        ),
    )
    stormedo.close()

    assert captured is not None
    assert captured.method == "PATCH"
    assert json.loads(captured.content) == {
        "request": {
            "url": "https://example.com/cache",
            "method": "DELETE",
            "timeout": "45s",
            "retry": {"max_wait": "3600s"},
        }
    }
    assert schedule.method == "DELETE"
    assert schedule.timeout_seconds == 45
    assert schedule.max_wait_seconds == 3600


def test_schedule_timeout_is_validated_before_submission() -> None:
    def handler(request: httpx.Request) -> httpx.Response:
        raise AssertionError("invalid timeout must not reach the API")

    stormedo = Stormedo("sm_key_test_secret", _transport=httpx.MockTransport(handler))
    try:
        with pytest.raises(ValueError):
            stormedo.create_schedule(
                name="sync-inventory",
                timing=cron_timing("0 * * * *", "UTC"),
                url="https://example.com/inventory/sync",
                timeout=timedelta(minutes=6),
            )
        with pytest.raises(ValueError):
            stormedo.update_schedule(
                "sch_123",
                request=ScheduleRequest(
                    url="https://example.com/inventory/sync",
                    timeout=timedelta(milliseconds=1500),
                ),
            )
    finally:
        stormedo.close()


def test_retry_max_wait_outside_one_hour_to_one_day_is_rejected() -> None:
    def handler(request: httpx.Request) -> httpx.Response:
        raise AssertionError("invalid max_wait must not reach the API")

    stormedo = Stormedo("sm_key_test_secret", _transport=httpx.MockTransport(handler))
    try:
        with pytest.raises(ValueError):
            stormedo.send("https://example.com/hook", max_wait=timedelta(minutes=59))
        with pytest.raises(ValueError):
            stormedo.send(
                "https://example.com/hook",
                raw_body="ping",
                max_wait=timedelta(days=1, seconds=1),
            )
        with pytest.raises(ValueError):
            stormedo.send_batch(
                [
                    BatchRequest(
                        url="https://example.com/hook", max_wait=timedelta(days=2)
                    )
                ]
            )
        with pytest.raises(ValueError):
            stormedo.create_schedule(
                name="nightly",
                timing=cron_timing("0 0 * * *", "UTC"),
                url="https://example.com/hook",
                max_wait=timedelta(hours=1, milliseconds=500),
            )
        with pytest.raises(TypeError):
            stormedo.update_schedule(
                "sch_123",
                request={"url": "https://example.com/hook", "max_wait": 3600},
            )
    finally:
        stormedo.close()


def test_schedule_with_unknown_timing_type_parses() -> None:
    schedule = {
        "id": "sch_123",
        "name": "launch",
        "timing": {"type": "once", "run_at": "2026-09-13T00:00:00Z"},
        "status": "active",
        "request": {
            "url": "https://example.com/launch",
            "method": "GET",
            "body": None,
            "headers": {},
            "max_attempts": 7,
            "max_wait_seconds": 86400,
            "timeout_seconds": 50,
        },
        "next_run_at": "2026-09-13T00:00:00Z",
        "last_run_at": None,
        "last_run_outcome": None,
        "created_at": "2026-08-22T10:00:00Z",
        "updated_at": "2026-08-22T10:00:00Z",
    }
    transport = httpx.MockTransport(lambda request: _api_response(schedule))
    client = Stormedo("sm_key_test_secret", _transport=transport)
    try:
        result = client.get_schedule("sch_123")
    finally:
        client.close()

    assert result.timing == ScheduleTimingDefinition(type="once")
    assert result.request.method == "GET"
    assert result.request.max_attempts == 7
    assert result.request.timeout_seconds == 50
    assert result.request.max_wait_seconds == 86400


def test_schedule_timing_rejects_invalid_values() -> None:
    with pytest.raises(TypeError):
        interval_timing(15)
    with pytest.raises(ValueError):
        interval_timing(timedelta(seconds=90))
    with pytest.raises(ValueError):
        cron_timing("0 * *", "UTC")


def test_async_client_retries_without_changing_the_logical_request() -> None:
    calls: list[httpx.Request] = []

    async def handler(request: httpx.Request) -> httpx.Response:
        calls.append(request)
        if len(calls) == 1:
            raise httpx.ConnectError("connection reset", request=request)
        return _api_response(ENQUEUED_REQUEST)

    async def exercise() -> None:
        stormedo = AsyncStormedo(
            "sm_key_test_secret",
            base_url="https://api.stormedo.test/",
            _transport=httpx.MockTransport(handler),
        )
        result = await stormedo.send(
            "https://example.com/webhook", body={"event": "created"}
        )
        await stormedo.aclose()
        assert result.id == "req_123"

    asyncio.run(exercise())

    assert len(calls) == 2
    assert calls[0].headers["idempotency-key"] == calls[1].headers["idempotency-key"]
    assert calls[0].content == calls[1].content


def _api_response(
    data: object,
    *,
    status: int = 202,
    error: object | None = None,
) -> httpx.Response:
    return httpx.Response(
        status,
        json={
            "success": error is None,
            "data": data,
            "error": error,
            "meta": None,
            "request_id": "server-request-id",
        },
    )


@pytest.mark.parametrize("asynchronous", [False, True])
@pytest.mark.parametrize("operation", ["send", "batch", "schedule"])
def test_retries_snapshot_nested_caller_input(asynchronous, operation):
    body = {"event": {"name": "initial"}}
    calls = []
    schedule = {
        "id": "sch_test",
        "name": "test",
        "timing": {"type": "cron", "expression": "0 * * * *", "timezone": "UTC"},
        "status": "active",
        "url": "https://receiver.example/hook",
        "method": "POST",
        "max_attempts": 1,
        "max_wait_seconds": 3600,
        "timeout_seconds": 50,
        "next_run_at": None,
        "last_run_at": None,
        "last_run_outcome": None,
        "created_at": "2026-09-13T00:00:00Z",
        "updated_at": "2026-09-13T00:00:00Z",
    }

    def handler(request):
        calls.append(request)
        if len(calls) == 1:
            body["event"]["name"] = "changed"
            raise httpx.ReadError("lost acknowledgement")
        data = (
            {"requests": [ENQUEUED_REQUEST]}
            if operation == "batch"
            else schedule
            if operation == "schedule"
            else ENQUEUED_REQUEST
        )
        return _api_response(data)

    def submit(client):
        if operation == "batch":
            return client.send_batch(
                [BatchRequest(url="https://receiver.example/hook", body=body)]
            )
        if operation == "schedule":
            return client.create_schedule(
                name="test",
                timing=cron_timing("0 * * * *", "UTC"),
                url="https://receiver.example/hook",
                body=body,
            )
        return client.send("https://receiver.example/hook", body=body)

    async def run_async():
        client = AsyncStormedo("test-token", _transport=httpx.MockTransport(handler))
        try:
            await submit(client)
        finally:
            await client.aclose()

    if asynchronous:
        asyncio.run(run_async())
    else:
        client = Stormedo("test-token", _transport=httpx.MockTransport(handler))
        try:
            submit(client)
        finally:
            client.close()
    assert len(calls) == 2
    assert calls[0].headers["idempotency-key"] == calls[1].headers["idempotency-key"]
    assert calls[0].content == calls[1].content
    assert b'"initial"' in calls[1].content


REQUEST_SUMMARY = {
    "id": "req_test",
    "replayed_from_request_id": None,
    "schedule_id": None,
    "url": "https://receiver.example/hook",
    "method": "POST",
    "queue": "default",
    "status": "queued",
    "scheduled_at": None,
    "created_at": "2026-09-13T00:00:00Z",
    "started_at": None,
    "completed_at": None,
}
RETRY_DECISION = {
    "reason": "network_error",
    "retry_after_raw": None,
    "retry_after_truncated": False,
    "retry_after_escaped": False,
    "retry_after_status": None,
    "retry_after_delay_ms": None,
    "backoff_delay_ms": 1000,
    "selected_delay_ms": 1000,
    "delay_source": "exponential_backoff",
    "next_attempt_at": "2026-09-13T00:00:01Z",
    "future_field": True,
}
REQUEST_ATTEMPT = {
    "attempt_number": 1,
    "status": "failed",
    "response_status_code": None,
    "error_message": None,
    "duration_ms": 10,
    "started_at": "2026-09-13T00:00:00Z",
    "completed_at": "2026-09-13T00:00:00Z",
    "retry": RETRY_DECISION,
    "future_field": True,
}
REQUEST_DETAIL = {
    **REQUEST_SUMMARY,
    "max_attempts": 3,
    "max_wait_seconds": 3600,
    "timeout_seconds": 50,
    "metadata": {},
    "content_type": None,
    "headers": {},
    "updated_at": "2026-09-13T00:00:00Z",
    "cancelled_at": None,
    "attempts": [REQUEST_ATTEMPT],
    "future_field": True,
}


@pytest.mark.parametrize("asynchronous", [False, True])
def test_additive_response_fields_are_ignored(asynchronous):
    responses = iter(
        [
            {
                "items": [{**REQUEST_SUMMARY, "future_field": True}],
                "next_cursor": None,
                "history_retention_days": 7,
                "history_cutoff_at": "2026-09-06T00:00:00Z",
                "has_hidden_history": False,
                "future_field": True,
            },
            REQUEST_DETAIL,
            {
                "id": "req_test",
                "status": "cancellation_requested",
                "future_field": True,
            },
        ]
    )
    transport = httpx.MockTransport(lambda request: _api_response(next(responses)))

    def verify(page, detail, cancellation):
        assert page.items[0].id == "req_test"
        assert detail.attempts[0].retry.reason == "network_error"
        assert detail.max_wait_seconds == 3600
        assert cancellation.status == "cancellation_requested"

    async def run_async():
        client = AsyncStormedo("test-token", _transport=transport)
        try:
            verify(
                await client.list_requests(),
                await client.get_request("req_test"),
                await client.cancel_request("req_test"),
            )
        finally:
            await client.aclose()

    if asynchronous:
        asyncio.run(run_async())
    else:
        client = Stormedo("test-token", _transport=transport)
        try:
            verify(
                client.list_requests(),
                client.get_request("req_test"),
                client.cancel_request("req_test"),
            )
        finally:
            client.close()


def test_unknown_enum_values_are_preserved_but_wrong_types_are_rejected():
    retry = {
        **RETRY_DECISION,
        "reason": "dns_failure",
        "retry_after_status": "ignored",
        "delay_source": "rate_limit",
    }
    attempt = {**REQUEST_ATTEMPT, "status": "skipped", "retry": retry}
    detail = {**REQUEST_DETAIL, "method": "HEAD", "status": "expired"}
    responses = iter(
        [
            {**detail, "attempts": [attempt]},
            *(
                {**detail, "attempts": [{**attempt, "retry": {**retry, "reason": bad}}]}
                for bad in (7, None)
            ),
        ]
    )
    transport = httpx.MockTransport(lambda request: _api_response(next(responses)))
    client = Stormedo("test-token", _transport=transport)
    try:
        result = client.get_request("req_test")
        for _ in range(2):
            with pytest.raises(StormedoError) as error:
                client.get_request("req_test")
            assert error.value.code == "invalid_response"
    finally:
        client.close()
    assert result.status == "expired"
    assert result.method == "HEAD"
    assert result.attempts[0].status == "skipped"
    assert result.attempts[0].retry.reason == "dns_failure"
    assert result.attempts[0].retry.retry_after_status == "ignored"
    assert result.attempts[0].retry.delay_source == "rate_limit"


@pytest.mark.parametrize("asynchronous", [False, True])
@pytest.mark.parametrize(
    "operation,data",
    [
        ("send", {}),
        ("send", {**ENQUEUED_REQUEST, "id": 7}),
        ("list_requests", {"items": {}}),
        ("list_request_attempts", [{**REQUEST_ATTEMPT, "duration_ms": True}]),
        (
            "get_request",
            {
                **REQUEST_DETAIL,
                "attempts": [
                    {
                        **REQUEST_ATTEMPT,
                        "retry": {**RETRY_DECISION, "selected_delay_ms": "wrong"},
                    }
                ],
            },
        ),
        ("cancel_request", {"id": "req_test", "status": True}),
        ("get_schedule", {"request": {}}),
    ],
)
def test_invalid_remote_data_preserves_sdk_error_context(asynchronous, operation, data):
    calls = []

    def handler(request):
        calls.append(request)
        return httpx.Response(
            202,
            json={
                "success": True,
                "data": data,
                "error": None,
                "request_id": "api_invalid",
            },
        )

    args = (
        ("https://receiver.example/hook",)
        if operation == "send"
        else ()
        if operation == "list_requests"
        else ("resource_test",)
    )

    def check(error):
        assert error.value.code == "invalid_response"
        assert error.value.status == 202
        assert error.value.request_id == "api_invalid"

    async def run_async():
        client = AsyncStormedo("test-token", _transport=httpx.MockTransport(handler))
        try:
            with pytest.raises(StormedoError) as error:
                await getattr(client, operation)(*args)
            check(error)
        finally:
            await client.aclose()

    if asynchronous:
        asyncio.run(run_async())
    else:
        client = Stormedo("test-token", _transport=httpx.MockTransport(handler))
        try:
            with pytest.raises(StormedoError) as error:
                getattr(client, operation)(*args)
            check(error)
        finally:
            client.close()
    assert len(calls) == 1


def _replay_page(
    source_ids: list[str], has_more: bool, next_cursor: str | None
) -> dict[str, object]:
    return {
        "replayed": [
            {"source_request_id": source_id, "request_id": f"{source_id}_replay"}
            for source_id in source_ids
        ],
        "skipped": [],
        "stopped_by_plan_limit": False,
        "has_more": has_more,
        "next_cursor": next_cursor,
    }


PLAN_LIMIT_ERROR = {
    "code": "plan_limit_exceeded",
    "message": "Monthly request allowance exceeded.",
    "details": None,
}


def test_replay_failed_requests_sends_filters_and_maps_the_result() -> None:
    captured: httpx.Request | None = None

    def handler(request: httpx.Request) -> httpx.Response:
        nonlocal captured
        captured = request
        return _api_response(
            {
                "replayed": [{"source_request_id": "req_old", "request_id": "req_new"}],
                "skipped": [
                    {
                        "source_request_id": "req_bad",
                        "reason": "destination_rejected",
                        "message": "Destination URL must use HTTPS",
                    }
                ],
                "stopped_by_plan_limit": False,
                "has_more": True,
                "next_cursor": "cur_2",
            },
            status=200,
        )

    stormedo = Stormedo(
        "sm_key_test_secret",
        base_url="https://api.stormedo.test/",
        _transport=httpx.MockTransport(handler),
    )
    try:
        result = stormedo.replay_failed_requests(
            search="billing.example.com",
            method="POST",
            from_="2026-12-01T00:00:00Z",
            limit=50,
        )
        with pytest.raises(ValueError):
            stormedo.replay_failed_requests(limit=101)
    finally:
        stormedo.close()

    assert captured is not None
    assert captured.method == "POST"
    assert str(captured.url) == "https://api.stormedo.test/requests/replay"
    assert json.loads(captured.content) == {
        "search": "billing.example.com",
        "method": "POST",
        "from": "2026-12-01T00:00:00Z",
        "limit": 50,
    }
    assert result.replayed == (
        ReplayedRequest(source_request_id="req_old", request_id="req_new"),
    )
    assert result.skipped == (
        SkippedReplay(
            source_request_id="req_bad",
            reason="destination_rejected",
            message="Destination URL must use HTTPS",
        ),
    )
    assert result.stopped_by_plan_limit is False
    assert result.has_more is True
    assert result.next_cursor == "cur_2"


def _run_replay_all(asynchronous: bool, handler, **filters):
    async def run_async():
        client = AsyncStormedo("test-token", _transport=httpx.MockTransport(handler))
        try:
            return await client.replay_all_failed_requests(**filters)
        finally:
            await client.aclose()

    if asynchronous:
        return asyncio.run(run_async())
    client = Stormedo("test-token", _transport=httpx.MockTransport(handler))
    try:
        return client.replay_all_failed_requests(**filters)
    finally:
        client.close()


@pytest.mark.parametrize("asynchronous", [False, True])
def test_replay_all_failed_requests_follows_the_cursor(asynchronous):
    bodies = []
    pages = iter(
        [
            _replay_page(["req_1"], True, "cur_2"),
            _replay_page(["req_2"], True, "cur_3"),
            _replay_page(["req_3"], False, None),
        ]
    )

    def handler(request):
        bodies.append(json.loads(request.content))
        return _api_response(next(pages), status=200)

    result = _run_replay_all(asynchronous, handler, source="api")

    assert bodies == [
        {"source": "api"},
        {"source": "api", "cursor": "cur_2"},
        {"source": "api", "cursor": "cur_3"},
    ]
    assert [pair.source_request_id for pair in result.replayed] == [
        "req_1",
        "req_2",
        "req_3",
    ]
    assert result.has_more is False
    assert result.next_cursor is None
    assert result.stopped_by_plan_limit is False


@pytest.mark.parametrize("asynchronous", [False, True])
def test_replay_all_failed_requests_stops_at_the_plan_limit(asynchronous):
    calls = []
    pages = iter(
        [
            _replay_page(["req_1"], True, "cur_2"),
            {**_replay_page(["req_2"], True, "cur_3"), "stopped_by_plan_limit": True},
            _replay_page(["req_3"], False, None),
        ]
    )

    def handler(request):
        calls.append(request)
        return _api_response(next(pages), status=200)

    result = _run_replay_all(asynchronous, handler)

    assert len(calls) == 2
    assert [pair.source_request_id for pair in result.replayed] == ["req_1", "req_2"]
    assert result.stopped_by_plan_limit is True
    assert result.has_more is True
    assert result.next_cursor == "cur_3"


@pytest.mark.parametrize("asynchronous", [False, True])
def test_replay_all_failed_requests_keeps_progress_when_a_later_call_hits_the_limit(
    asynchronous,
):
    responses = iter(
        [
            _api_response(_replay_page(["req_1"], True, "cur_2"), status=200),
            _api_response(None, status=429, error=PLAN_LIMIT_ERROR),
        ]
    )
    result = _run_replay_all(asynchronous, lambda request: next(responses))

    assert [pair.source_request_id for pair in result.replayed] == ["req_1"]
    assert result.stopped_by_plan_limit is True
    assert result.next_cursor == "cur_2"

    with pytest.raises(StormedoError) as error:
        _run_replay_all(
            asynchronous,
            lambda request: _api_response(None, status=429, error=PLAN_LIMIT_ERROR),
        )
    assert error.value.code == "plan_limit_exceeded"


def test_lost_bulk_replay_response_never_retries() -> None:
    calls = 0

    def handler(request: httpx.Request) -> httpx.Response:
        nonlocal calls
        calls += 1
        raise httpx.ReadError("lost response", request=request)

    client = Stormedo("test", _transport=httpx.MockTransport(handler))
    try:
        with pytest.raises(StormedoError) as error:
            client.replay_failed_requests(limit=1)
        assert error.value.code == "network_error"
        assert calls == 1
    finally:
        client.close()


def test_submission_contract() -> None:
    url = "https://example.org"
    replies = iter([
        _api_response({"requests": []}),
        _api_response(None, status=400, error=42),
        _api_response({"id": "req", "status": "queued", "project_id": "prj", "created_at": "2026-01-01T00:00:00Z"}),
    ])
    client = Stormedo("test", _transport=httpx.MockTransport(lambda _: next(replies)))
    try:
        for key in ("", " ", "a\tb", "x" * 256):
            with pytest.raises(ValueError):
                client.send(url, idempotency_key=key)
            with pytest.raises(ValueError):
                client.send_batch([BatchRequest(url=url, idempotency_key=key)])
        with pytest.raises(StormedoError) as error:
            client.send_batch([BatchRequest(url=url)])
        assert error.value.code == "invalid_response"
        with pytest.raises(StormedoError) as error:
            client.send(url)
        assert error.value.request_id == "server-request-id"
        result = client.send(url)
        assert result.scheduled_at is None and result.replayed_from_request_id is None
    finally:
        client.close()
