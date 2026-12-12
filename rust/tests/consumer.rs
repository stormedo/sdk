use std::sync::{
    Arc,
    atomic::{AtomicUsize, Ordering},
};
use stormedo::{
    Bytes, Client, DeliveryHeaders, DeliveryVerifier, Limits, Transport, TransportFuture,
    VerificationError,
    http::{Request, Response},
};

#[derive(Default)]
struct Local(AtomicUsize);

impl Transport for Local {
    fn execute(&self, req: Request<Bytes>, limits: Limits) -> TransportFuture<'_> {
        Box::pin(async move {
            self.0.fetch_add(1, Ordering::SeqCst);
            let body = match req.uri().path() {
                "/requests" => {
                    assert_eq!(req.headers()["authorization"], "Bearer test");
                    assert!(req.headers()["authorization"].is_sensitive());
                    assert!(req.headers().contains_key("idempotency-key"));
                    assert_eq!(req.body(), r#"{"url":"https://example.org"}"#);
                    Bytes::from_static(br#"{"success":true,"data":{"id":"req_a","project_id":"prj_1","status":"queued","created_at":"2026-01-01T00:00:00Z","scheduled_at":null,"replayed_from_request_id":null},"error":null,"request_id":"api_a"}"#)
                }
                "/projects/prj_1/delivery-signing-keys/jwks.json" => {
                    assert_eq!(limits.max_response_bytes, Some(65536));
                    assert_eq!(limits.timeout.as_secs(), 5);
                    assert!(!req.headers().contains_key("authorization"));
                    Bytes::from_static(br#"{"keys":[]}"#)
                }
                _ => panic!("unexpected endpoint"),
            };
            Ok(Response::new(body))
        })
    }
}

#[cfg_attr(test, test)]
fn main() {
    let transport = Arc::new(Local::default());
    let client = Client::with_transport("test", transport.clone()).unwrap();
    let verifier = DeliveryVerifier::with_transport("prj_1", transport.clone()).unwrap();
    futures_lite::future::block_on(async {
        assert_eq!(
            client
                .send("https://example.org", Default::default())
                .await
                .unwrap()
                .id,
            "req_a"
        );
        let headers = DeliveryHeaders::Values {
            signature: "eyJhbGciOiJFZERTQSIsInR5cCI6InN0b3JtZWRvLWRlbGl2ZXJ5K2p3dCIsImtpZCI6ImEifQ.e30.AA",
            request_id: "req_a",
        };
        assert_eq!(
            verifier
                .verify_delivery(headers, "https://example.org", "POST", b"")
                .await
                .unwrap_err(),
            VerificationError::UnknownSigningKey
        );
    });
    assert_eq!(transport.0.load(Ordering::SeqCst), 2);
}
