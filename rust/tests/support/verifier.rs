use super::*;
use crate::{Bytes, Limits, TransportFuture};
use base64::engine::general_purpose::STANDARD;
use ed25519_dalek::{Signer, SigningKey};
use futures_lite::future::block_on;
use http::{Request, Response};
use serde_json::json;
use std::sync::atomic::{AtomicUsize, Ordering};

struct Keys(Value, AtomicUsize);
impl Keys {
    fn new(value: Value) -> Arc<Self> {
        Arc::new(Self(value, AtomicUsize::new(0)))
    }
}
impl Transport for Keys {
    fn execute(&self, request: Request<Bytes>, _: Limits) -> TransportFuture<'_> {
        assert!(request.headers().get("authorization").is_none());
        self.1.fetch_add(1, Ordering::SeqCst);
        Box::pin(async move {
            Ok(Response::builder()
                .header("cache-control", "max-age=60")
                .body(self.0.to_string().into())
                .unwrap())
        })
    }
}

#[test]
fn shared_vectors_bind_headers_context_time_and_bytes() {
    let path = std::path::Path::new("../fixtures/delivery-signature-fixtures.json");
    if !path.exists() && std::path::Path::new("Cargo.toml.orig").exists() {
        // The shared vectors live outside the published crate.
        return;
    }
    let fixture: Value = serde_json::from_slice(&std::fs::read(path).unwrap()).unwrap();
    let project = fixture["project_id"].as_str().unwrap();
    let url = fixture["expected_url"].as_str().unwrap();
    let keys = Keys::new(fixture["jwks"].clone());
    for case in fixture["cases"].as_array().unwrap() {
        let mut verifier = DeliveryVerifier::with_transport(project, keys.clone()).unwrap();
        verifier.now = || 1_700_000_000;
        assert_eq!(fixture["verified_at"], (verifier.now)());
        let mut map = HeaderMap::new();
        map.insert(
            "Stormedo-Signature",
            case["signature"].as_str().unwrap().parse().unwrap(),
        );
        map.insert(
            "Stormedo-Request-Id",
            case["request_id"].as_str().unwrap().parse().unwrap(),
        );
        let h = DeliveryHeaders::Headers(&map);
        let body = STANDARD
            .decode(case["body_base64"].as_str().unwrap())
            .unwrap();
        let d = block_on(verifier.verify_delivery(h, url, "post", &body)).unwrap();
        assert_eq!(d.request_id, case["request_id"]);
        assert_eq!(d.payload_integrity, PayloadIntegrity::Verified);
        assert_eq!(
            block_on(verifier.authenticate_delivery(h, url, "POST"))
                .unwrap()
                .payload_integrity,
            PayloadIntegrity::Unchecked
        );
        assert_eq!(
            block_on(verifier.verify_delivery(h, url, "POST", b"different")).unwrap_err(),
            BodyMismatch
        );
        assert_eq!(
            block_on(verifier.authenticate_delivery(h, "https://other", "POST")).unwrap_err(),
            AudienceMismatch
        );
        assert_eq!(
            block_on(verifier.authenticate_delivery(h, url, "PUT")).unwrap_err(),
            MethodMismatch
        );
        verifier.now = || 1_700_000_660;
        assert_eq!(
            block_on(verifier.authenticate_delivery(h, url, "POST")).unwrap_err(),
            TokenExpired
        );
        verifier.now = || 1_699_999_939;
        assert_eq!(
            block_on(verifier.authenticate_delivery(h, url, "POST")).unwrap_err(),
            TokenNotYetValid
        );
    }
    assert_eq!(keys.1.load(Ordering::SeqCst), 1);
}

#[test]
fn unsafe_inputs_rejected_before_fetch() {
    let keys = Keys::new(Value::Null);
    let verifier = DeliveryVerifier::with_transport("prj", keys.clone()).unwrap();
    for url in [
        "http://example.org",
        "https://user@test",
        "https://test?x",
        "https://test#fragment",
        "ftp://localhost",
    ] {
        assert!(verifier.clone().with_endpoints("issuer", url).is_err());
    }
    let check = |map: &HeaderMap| {
        block_on(verifier.authenticate_delivery(DeliveryHeaders::Headers(map), "u", "POST"))
            .unwrap_err()
    };
    let mut map = HeaderMap::new();
    assert_eq!(check(&map), MissingHeader);
    map.insert("Stormedo-Signature", "abc".parse().unwrap());
    map.insert("Stormedo-Request-Id", "".parse().unwrap());
    assert_eq!(check(&map), MissingHeader);
    map.insert("Stormedo-Request-Id", "a,b".parse().unwrap());
    assert_eq!(check(&map), DuplicatedHeader);
    map.insert("Stormedo-Request-Id", "a".parse().unwrap());
    map.append("stormedo-request-id", "b".parse().unwrap());
    assert_eq!(check(&map), DuplicatedHeader);
    map.insert("Stormedo-Request-Id", "x".repeat(256).parse().unwrap());
    assert_eq!(check(&map), MalformedHeader);
    map.insert("Stormedo-Request-Id", "a".parse().unwrap());
    map.insert("Stormedo-Signature", "a".repeat(16385).parse().unwrap());
    assert_eq!(check(&map), TokenTooLarge);
    for extra in [
        r#""jku":"https://evil""#,
        r#""kid":"other""#,
        r#""b64":true"#,
    ] {
        let header =
            format!(r#"{{"alg":"EdDSA","typ":"stormedo-delivery+jwt","kid":"a",{extra}}}"#);
        let token = format!("{}.e30.AA", URL_SAFE_NO_PAD.encode(header));
        map.insert("Stormedo-Signature", token.parse().unwrap());
        assert_eq!(check(&map), MalformedToken);
    }
    assert_eq!(keys.1.load(Ordering::SeqCst), 0);
}

fn test_signer() -> (Value, impl Fn(String) -> String) {
    let key = SigningKey::from_bytes(&[42; 32]);
    let public = URL_SAFE_NO_PAD.encode(key.verifying_key().as_bytes());
    let jwks = json!({"keys":[{"alg":"EdDSA","crv":"Ed25519","kty":"OKP","use":"sig","kid":"k","x":public}]});
    let header =
        URL_SAFE_NO_PAD.encode(br#"{"alg":"EdDSA","typ":"stormedo-delivery+jwt","kid":"k"}"#);
    let sign = move |claims: String| {
        let signed = format!("{}.{}", header, URL_SAFE_NO_PAD.encode(claims));
        format!(
            "{}.{}",
            signed,
            URL_SAFE_NO_PAD.encode(key.sign(signed.as_bytes()).to_bytes())
        )
    };
    (jwks, sign)
}

fn claims(url: &str) -> Value {
    json!({"ver":1,"iss":API,"aud":url,"sub":"prj","method":"POST","jti":"id","iat":100,"nbf":40,"exp":700,"body_sha256":URL_SAFE_NO_PAD.encode(Sha256::digest(b""))})
}

#[test]
fn rejects_signed_duplicate_claims_wrong_types_and_corruption() {
    let (jwks, sign) = test_signer();
    let mut verifier = DeliveryVerifier::with_transport("prj", Keys::new(jwks)).unwrap();
    verifier.now = || 100;
    let check = |signature: &str| {
        block_on(verifier.verify_delivery(
            DeliveryHeaders::Values {
                signature,
                request_id: "id",
            },
            "u",
            "POST",
            b"",
        ))
    };
    let valid = claims("u");
    let mut token = sign(valid.to_string());
    check(&token).unwrap();
    let last = token.rfind('.').unwrap() + 1;
    let replace = if &token[last..last + 1] == "A" {
        "B"
    } else {
        "A"
    };
    token.replace_range(last..last + 1, replace);
    assert_eq!(check(&token).unwrap_err(), InvalidSignature);
    let duplicate = valid.to_string().replacen('{', r#"{"jti":"other","#, 1);
    assert_eq!(check(&sign(duplicate)).unwrap_err(), MalformedToken);
    for (field, value, error) in [
        ("sub", json!("other"), ProjectMismatch),
        ("iss", json!("other"), IssuerMismatch),
        ("jti", json!("other"), RequestIdMismatch),
        ("exp", json!(1.5), MalformedToken),
        ("iat", json!("100"), MalformedToken),
        ("nbf", json!(161), TokenNotYetValid),
        ("body_sha256", json!("bad"), MalformedBodyDigest),
        ("ver", json!(2), UnsupportedProfileVersion),
    ] {
        let mut claims = valid.clone();
        claims[field] = value;
        assert_eq!(check(&sign(claims.to_string())).unwrap_err(), error);
    }
}

#[cfg(feature = "reqwest")]
#[tokio::test]
async fn shared_http_pool_does_not_forward_project_token_to_jwks() {
    use crate::{Client, ReqwestTransport};
    use std::io::{BufRead, BufReader, Read, Write};

    let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    let origin = format!("http://{}", listener.local_addr().unwrap());
    let (jwks, sign) = test_signer();
    let jwks = jwks.to_string();
    let server = tokio::task::spawn_blocking(move || {
        let (stream, _) = listener.accept().unwrap();
        stream
            .set_read_timeout(Some(std::time::Duration::from_secs(4)))
            .unwrap();
        let mut reader = BufReader::new(stream);
        for path in ["/requests", "/keys"] {
            let mut headers = String::new();
            while !headers.ends_with("\r\n\r\n") {
                assert_ne!(reader.read_line(&mut headers).unwrap(), 0);
            }
            let headers = headers.to_ascii_lowercase();
            assert!(headers.lines().next().unwrap().contains(path));
            let response = if path == "/requests" {
                assert!(headers.contains("authorization: bearer local"));
                let length = headers
                    .lines()
                    .find_map(|l| l.strip_prefix("content-length: "))
                    .unwrap()
                    .parse()
                    .unwrap();
                reader.read_exact(&mut vec![0; length]).unwrap();
                r#"{"success":true,"data":{"id":"a","project_id":"prj_1","status":"queued","created_at":"2026-01-01T00:00:00Z","scheduled_at":null,"replayed_from_request_id":null},"error":null,"request_id":"trace"}"#
            } else {
                assert!(!headers.contains("authorization:"));
                &jwks
            };
            write!(
                reader.get_mut(),
                "HTTP/1.1 200 OK\r\nContent-Length: {}\r\n\r\n{}",
                response.len(),
                response
            )
            .unwrap();
        }
    });
    let transport = Arc::new(ReqwestTransport::new().unwrap());
    let client = Client::with_transport("local", transport.clone())
        .unwrap()
        .with_base_url(&origin)
        .unwrap();
    let url = "https://example.org";
    client.send(url, Default::default()).await.unwrap();
    let mut verifier = DeliveryVerifier::with_transport("prj", transport)
        .unwrap()
        .with_endpoints(API, &format!("{origin}/keys"))
        .unwrap();
    verifier.now = || 100;
    let signature = sign(claims(url).to_string());
    let headers = DeliveryHeaders::Values {
        signature: &signature,
        request_id: "id",
    };
    verifier
        .verify_delivery(headers, url, "POST", b"")
        .await
        .unwrap();
    server.await.unwrap();
}
