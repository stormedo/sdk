use futures_lite::future::block_on;
use http::{Request, Response};
use serde_json::{Value, json};
use std::{
    collections::VecDeque,
    sync::{Arc, Mutex},
    time::Duration,
};
use stormedo::*;

type Reply = Result<Response<Bytes>, TransportError>;
struct Stub {
    replies: Mutex<VecDeque<Reply>>,
    calls: Mutex<Vec<Request<Bytes>>>,
}

impl Transport for Stub {
    fn execute(&self, req: Request<Bytes>, _: Limits) -> TransportFuture<'_> {
        self.calls.lock().unwrap().push(req);
        Box::pin(async {
            self.replies
                .lock()
                .unwrap()
                .pop_front()
                .expect("unexpected retry")
        })
    }
}

fn setup(replies: Vec<Reply>) -> (Client, Arc<Stub>) {
    let stub = Arc::new(Stub {
        replies: Mutex::new(replies.into()),
        calls: Default::default(),
    });
    let client = Client::with_transport("project", stub.clone())
        .unwrap()
        .with_base_url("https://api.example/v1")
        .unwrap();
    (client, stub)
}
fn response(status: u16, body: Value) -> Reply {
    Ok(Response::builder()
        .status(status)
        .header("x-request-id", "fallback")
        .body(body.to_string().into())
        .unwrap())
}
fn success(data: Value) -> Reply {
    response(
        200,
        json!({"success":true,"request_id":"trace","error":null,"data":data}),
    )
}
fn enqueued() -> Value {
    json!({"id":"req","status":"future","project_id":"prj","scheduled_at":null,"replayed_from_request_id":null,"created_at":"2026-01-01T00:00:00Z","extra":1})
}
fn limit() -> Reply {
    response(
        429,
        json!({"success":false,"request_id":"trace","error":{"message":"limit","code":"plan_limit_exceeded","details":{"remaining":0}},"data":null}),
    )
}

#[test]
fn stable_bytes_and_key_across_one_retry() {
    let (client, stub) = setup(vec![Err(TransportError::Network), success(enqueued())]);
    let opts = SendOptions {
        body: Some(Value::Null),
        max_wait: Some(Duration::from_secs(3600)),
        max_attempts: Some(2),
        ..Default::default()
    };
    let result = block_on(client.send("https://hook.example", opts)).unwrap();
    assert_eq!(result.status, RequestStatus::Unknown("future".into()));
    let calls = stub.calls.lock().unwrap();
    assert_eq!(calls.len(), 2);
    assert_eq!(
        calls[0].headers()["idempotency-key"],
        calls[1].headers()["idempotency-key"]
    );
    assert_eq!(calls[0].body(), calls[1].body());
    assert_eq!(
        serde_json::from_slice::<Value>(calls[0].body()).unwrap(),
        json!({"url":"https://hook.example","body":null,"retry":{"backoff":"exponential","max_wait":"3600s","max_attempts":2}})
    );
}

#[test]
fn raw_forwarding_keeps_authentication_and_destination_separate() {
    let (client, stub) = setup(vec![Err(TransportError::Network), success(enqueued())]);
    let url = "https://example.org/path?a=b&c=d#fragment";
    let opts = SendRawOptions {
        headers: [("Authorization".into(), "secret".into())].into(),
        queue: Some("a+b".into()),
        ..Default::default()
    };
    let bytes = Bytes::from_static(&[0, 128, 255, 0]);
    block_on(client.send_raw(url, bytes.clone(), opts)).unwrap();
    for req in stub.calls.lock().unwrap().iter() {
        assert_eq!(req.body(), &bytes);
        assert_eq!(req.headers()["authorization"], "Bearer project");
        assert_eq!(req.headers()["x-forward-authorization"], "secret");
        assert!(req.headers()["x-forward-authorization"].is_sensitive());
        let endpoint = url::Url::parse(&req.uri().to_string()).unwrap();
        assert_eq!(endpoint.path(), "/v1/send");
        let query = endpoint
            .query_pairs()
            .collect::<std::collections::HashMap<_, _>>();
        assert_eq!(query["url"], url);
        assert_eq!(query["queue"], "a+b");
    }
}

#[test]
fn invalid_input_never_reaches_transport() {
    let (client, _) = setup(vec![]);
    for opts in [
        SendOptions {
            delay: Some(Duration::from_millis(1500)),
            ..Default::default()
        },
        SendOptions {
            delay: Some(Duration::from_secs(1)),
            deliver_at: Some(OffsetDateTime::now_utc()),
            ..Default::default()
        },
        SendOptions {
            max_wait: Some(Duration::from_secs(3599)),
            ..Default::default()
        },
    ] {
        assert_eq!(
            block_on(client.send("https://x", opts)).unwrap_err().code,
            "invalid_input"
        );
    }
    for n in [0, 2, 101] {
        let batch = (0..n)
            .map(|_| BatchRequest {
                url: "https://x".into(),
                options: SendOptions {
                    idempotency_key: Some("duplicate".into()),
                    ..Default::default()
                },
            })
            .collect();
        assert_eq!(
            block_on(client.send_batch(batch, None)).unwrap_err().code,
            "invalid_input"
        );
    }
    assert!(block_on(client.get_request("..")).is_err());
    assert!(block_on(client.update_schedule("id", Default::default())).is_err());
}

#[test]
fn cancellation_errors_and_incomplete_data_never_retry() {
    let mut malformed = enqueued();
    malformed["status"] = true.into();
    let (client, _) = setup(vec![
        Err(TransportError::Cancelled),
        limit(),
        success(malformed),
        response(503, json!({})),
    ]);
    let call = || block_on(client.replay_request("req", None)).unwrap_err();
    assert_eq!(call().code, "request_aborted");
    let err = call();
    assert_eq!(err.status, Some(429));
    assert_eq!(err.details.unwrap()["remaining"], 0);
    let err = call();
    assert_eq!(err.code, "invalid_response");
    assert_eq!(err.request_id.as_deref(), Some("trace"));
    let err = call();
    assert_eq!(err.status, Some(503));
    assert_eq!(err.request_id.as_deref(), Some("fallback"));
}

#[test]
fn cursor_progress_survives_later_plan_limit_and_rejects_cycles() {
    let page = |next: &str| {
        success(
            json!({"replayed":[{"source_request_id":"a","request_id":"b"}],"skipped":[],"stopped_by_plan_limit":false,"has_more":true,"next_cursor":next}),
        )
    };
    let (client, stub) = setup(vec![
        limit(),
        page("second"),
        limit(),
        page("repeat"),
        page("repeat"),
        page(""),
    ]);
    let pass = || {
        block_on(client.replay_all_failed_requests(RequestFilters {
            search: Some("url".into()),
            limit: Some(42),
            ..Default::default()
        }))
    };
    assert_eq!(pass().unwrap_err().code, "plan_limit_exceeded");
    let result = pass().unwrap();
    assert!(result.has_more && result.stopped_by_plan_limit);
    assert_eq!(result.replayed.len(), 1);
    assert_eq!(result.next_cursor.as_deref(), Some("second"));
    for _ in 0..2 {
        let err = pass().unwrap_err();
        assert_eq!(err.code, "invalid_response");
        assert_eq!(err.request_id.as_deref(), Some("trace"));
    }
    let calls = stub.calls.lock().unwrap();
    assert!(!calls[2].headers().contains_key("idempotency-key"));
    assert_eq!(
        serde_json::from_slice::<Value>(calls[2].body()).unwrap(),
        json!({"cursor":"second","limit":42,"search":"url"})
    );
}

#[test]
fn schedule_patch_and_delete_do_not_retry() {
    let summary = json!({"id":"sch","name":"n","status":"active","url":"https://x","method":"POST","timing":{"type":"future"},"max_attempts":3,"max_wait_seconds":3600,"timeout_seconds":10,"next_run_at":null,"last_run_at":null,"last_run_outcome":null,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"});
    let (client, stub) = setup(vec![
        Err(TransportError::Network),
        success(summary),
        Err(TransportError::Network),
        Err(TransportError::Network),
        response(204, Value::Null),
    ]);
    let request = ScheduleRequest {
        url: "https://x".into(),
        method: Some("PUT".into()),
        timeout: Some(Duration::from_secs(10)),
        max_wait: Some(Duration::from_secs(3600)),
        ..Default::default()
    };
    let result = block_on(client.create_schedule(
        "n",
        Timing::interval(Duration::from_secs(60), None),
        request,
        None,
    ))
    .unwrap();
    assert!(matches!(result.timing,ScheduleTiming::Unknown(ref t) if t=="future"));
    let update = ScheduleUpdate {
        name: Some("changed".into()),
        ..Default::default()
    };
    assert_eq!(
        block_on(client.update_schedule("id/part", update))
            .unwrap_err()
            .code,
        "network_error"
    );
    assert_eq!(
        block_on(client.delete_schedule("id")).unwrap_err().code,
        "network_error"
    );
    block_on(client.delete_schedule("id")).unwrap();
    let calls = stub.calls.lock().unwrap();
    assert_eq!(
        calls[0].headers()["idempotency-key"],
        calls[1].headers()["idempotency-key"]
    );
    assert_eq!(
        serde_json::from_slice::<Value>(calls[0].body()).unwrap()["request"],
        json!({"url":"https://x","method":"PUT","timeout":"10s","retry":{"max_wait":"3600s"}})
    );
    assert_eq!(calls[2].uri().path(), "/v1/schedules/id%2Fpart");
    assert_eq!(
        serde_json::from_slice::<Value>(calls[2].body()).unwrap(),
        json!({"name":"changed"})
    );
}

#[test]
fn lost_bulk_replay_response_does_not_advance_to_another_page() {
    let (client, stub) = setup(vec![
        Err(TransportError::Network),
        Err(TransportError::Network),
    ]);
    let filters = RequestFilters {
        limit: Some(1),
        ..Default::default()
    };
    assert_eq!(
        block_on(client.replay_failed_requests(filters.clone()))
            .unwrap_err()
            .code,
        "network_error"
    );
    assert_eq!(
        block_on(client.replay_all_failed_requests(filters))
            .unwrap_err()
            .code,
        "network_error"
    );
    assert_eq!(stub.calls.lock().unwrap().len(), 2);
}

#[test]
fn invalid_supplied_keys_never_generate_replacements() {
    let (client, _) = setup(vec![]);
    for key in [String::new(), "   ".into(), "a\tb".into(), "x".repeat(256)] {
        let options = SendOptions {
            idempotency_key: Some(key),
            ..Default::default()
        };
        let url = "https://example.org";
        assert_eq!(
            block_on(client.send(url, options.clone()))
                .unwrap_err()
                .code,
            "invalid_input"
        );
        let item = BatchRequest {
            url: url.into(),
            options,
        };
        assert_eq!(
            block_on(client.send_batch(vec![item], None))
                .unwrap_err()
                .code,
            "invalid_input"
        );
    }
}

#[test]
fn batches_require_one_object_per_submitted_item() {
    let item = || BatchRequest {
        url: "https://example.org".into(),
        options: Default::default(),
    };
    let positional = json!(["req", "prj", null, "queued", null, "2026-01-01T00:00:00Z"]);
    for requests in [
        json!([]),
        json!([enqueued(), enqueued()]),
        json!([positional]),
    ] {
        let (client, _) = setup(vec![success(json!({"requests":requests}))]);
        let err = block_on(client.send_batch(vec![item()], None)).unwrap_err();
        assert_eq!(err.code, "invalid_response");
        assert_eq!(err.request_id.as_deref(), Some("trace"));
    }
    let (client, _) = setup(vec![success(json!({"requests":[enqueued()]}))]);
    assert_eq!(
        block_on(client.send_batch(vec![item()], None)).unwrap()[0].id,
        "req"
    );
}

#[test]
fn positional_arrays_are_not_objects_and_invalid_errors_keep_request_ids() {
    let (client, _) = setup(vec![
        response(
            200,
            json!([true,"trace",{"id":"req","status":"cancelled"},null]),
        ),
        success(json!(["req", "cancelled"])),
        response(
            400,
            json!({"success":false,"request_id":"trace","data":null,"error":42}),
        ),
        response(
            400,
            json!({"success":false,"request_id":"trace","data":null,"error":["code","message",null]}),
        ),
    ]);
    for expected in ["fallback", "trace", "trace", "trace"] {
        let err = block_on(client.cancel_request("req")).unwrap_err();
        assert_eq!(err.code, "invalid_response");
        assert_eq!(err.request_id.as_deref(), Some(expected));
    }
}

#[test]
fn optional_response_fields_can_be_omitted_but_must_have_the_right_type() {
    let mut data = json!({"id":"req","project_id":"prj","status":"queued","created_at":"2026-01-01T00:00:00Z"});
    let valid = success(data.clone());
    data["scheduled_at"] = true.into();
    let (client, _) = setup(vec![valid, success(data)]);
    let send = || block_on(client.send("https://example.org", SendOptions::default()));
    let result = send().unwrap();
    assert!(result.replayed_from_request_id.is_none() && result.scheduled_at.is_none());
    assert_eq!(send().unwrap_err().code, "invalid_response");
}

#[test]
fn attempts_accept_optional_retry_objects_and_reject_positional_values() {
    let timestamp = "2026-01-01T00:00:00Z";
    let mut attempt = json!({
        "attempt_number":1, "status":"failed", "duration_ms":12,
        "started_at":timestamp, "completed_at":timestamp,
        "retry":{"reason":"timeout","retry_after_truncated":false,"retry_after_escaped":false,
            "backoff_delay_ms":20,"selected_delay_ms":20,"delay_source":"exponential_backoff","next_attempt_at":timestamp}
    });
    let valid = success(json!([attempt]));
    attempt["retry"] = json!([
        "timeout",
        null,
        false,
        false,
        null,
        null,
        20,
        20,
        "exponential_backoff",
        timestamp
    ]);
    let (client, _) = setup(vec![valid, success(json!([attempt]))]);
    let list = || block_on(client.list_request_attempts("req"));
    let attempts = list().unwrap();
    assert_eq!(
        attempts[0].retry.as_ref().unwrap().reason,
        RetryReason::Timeout
    );
    assert_eq!(list().unwrap_err().code, "invalid_response");
}
