use super::*;
use crate::TransportFuture;
use futures_lite::future::{block_on, poll_once, yield_now, zip};
use http::Response;
use serde_json::json;
use std::sync::atomic::{AtomicUsize, Ordering};

struct Server {
    count: AtomicUsize,
    replies: SyncMutex<VecDeque<Response<Bytes>>>,
}
impl Server {
    fn new(replies: Vec<Response<Bytes>>) -> Self {
        Self {
            count: AtomicUsize::new(0),
            replies: SyncMutex::new(replies.into()),
        }
    }
}
impl Transport for Server {
    fn execute(&self, req: Request<Bytes>, _: Limits) -> TransportFuture<'_> {
        Box::pin(async move {
            self.count.fetch_add(1, Ordering::Relaxed);
            yield_now().await;
            let response = self.replies.lock().unwrap().pop_front().unwrap();
            if response.status() == 304 {
                assert_eq!(req.headers()["if-none-match"], "tag");
            }
            Ok(response)
        })
    }
}
fn jwk(kid: &str) -> Value {
    json!({"kid":kid,"kty":"OKP","alg":"EdDSA","crv":"Ed25519","use":"sig","x":"40Urd4URjtWo975rA-wP7U8aVodpMUYjvE7MaWvuua0"})
}
fn keys(kid: &str, max_age: u64) -> Response<Bytes> {
    Response::builder()
        .header("etag", "tag")
        .header("cache-control", format!("max-age={max_age}"))
        .body(json!({"keys":[jwk(kid)]}).to_string().into())
        .unwrap()
}

#[test]
fn revalidation_cooldown_and_rotation() {
    let url = Url::parse("https://example.org/keys").unwrap();
    let cache = Cache::default();
    let revalidated = Response::builder()
        .status(304)
        .header("cache-control", "max-age=60")
        .body(Bytes::new())
        .unwrap();
    let server = Server::new(vec![keys("old", 0), revalidated, keys("new", 60)]);
    block_on(async {
        cache.key(&url, &server, "old").await.unwrap();
        cache.key(&url, &server, "old").await.unwrap();
        assert_eq!(
            cache.key(&url, &server, "new").await.unwrap_err(),
            Error::UnknownSigningKey
        );
        cache.state.lock().await.last_attempt = Some(Instant::now() - Duration::from_secs(31));
        let (a, b) = zip(
            cache.key(&url, &server, "new"),
            cache.key(&url, &server, "new"),
        )
        .await;
        assert_eq!(a.unwrap(), b.unwrap());
        assert_eq!(
            cache.key(&url, &server, "old").await.unwrap_err(),
            Error::UnknownSigningKey
        );
    });
    assert_eq!(server.count.load(Ordering::Relaxed), 3);
}

#[test]
fn cancellation_releases_waiters_and_failed_refresh_never_serves_stale_keys() {
    let url = Url::parse("https://example.org/keys").unwrap();
    let cache = Cache::default();
    let unavailable = Response::builder().status(503).body(Bytes::new()).unwrap();
    let server = Server::new(vec![keys("known", 0), unavailable, keys("known", 60)]);
    block_on(async {
        assert!(poll_once(cache.key(&url, &server, "known")).await.is_none());
        cache.key(&url, &server, "known").await.unwrap();
        let (a, b) = zip(
            cache.key(&url, &server, "known"),
            cache.key(&url, &server, "known"),
        )
        .await;
        assert_eq!(a.unwrap_err(), Error::JwksUnavailable);
        assert_eq!(b.unwrap_err(), Error::JwksUnavailable);
        cache.key(&url, &server, "known").await.unwrap();
    });
    assert_eq!(server.count.load(Ordering::Relaxed), 4);
}

#[test]
fn rotation_keeps_fresh_hits_available_and_cancellation_keeps_cooldown() {
    let url = Url::parse("https://example.org/keys").unwrap();
    let cache = Cache::default();
    let server = Server::new(vec![keys("known", 60)]);
    block_on(async {
        let known = cache.key(&url, &server, "known").await.unwrap();
        cache.state.lock().await.last_attempt = Some(Instant::now() - Duration::from_secs(31));
        let mut refresh = Box::pin(cache.key(&url, &server, "unknown"));
        assert!(poll_once(refresh.as_mut()).await.is_none());
        assert_eq!(
            poll_once(cache.key(&url, &server, "known")).await,
            Some(Ok(known))
        );
        drop(refresh);
        assert_eq!(
            cache.key(&url, &server, "other").await,
            Err(Error::UnknownSigningKey)
        );
    });
    assert_eq!(server.count.load(Ordering::Relaxed), 2);
}

#[test]
fn reject_invalid_key_sets_and_isolate_custom_trust() {
    assert_eq!(
        parse_keys(json!([[jwk("a")]]).to_string().as_bytes()).unwrap_err(),
        Error::InvalidJwks
    );
    let mut private = jwk("a");
    private["d"] = "secret".into();
    let mut invalid = jwk("a");
    invalid["x"] = "invalid".into();
    let too_many = (0..9).map(|i| jwk(&i.to_string())).collect::<Vec<_>>();
    for list in [
        vec![private],
        vec![invalid],
        vec![jwk("a"), jwk("a")],
        too_many,
    ] {
        assert_eq!(
            parse_keys(json!({"keys":list}).to_string().as_bytes()).unwrap_err(),
            Error::InvalidJwks
        );
    }
    let url = Url::parse("https://example.org/keys").unwrap();
    let a: Arc<dyn Transport> = Arc::new(Server::new(vec![]));
    let b: Arc<dyn Transport> = Arc::new(Server::new(vec![]));
    let cache = shared(&url, Some(Arc::downgrade(&a)));
    assert!(Arc::ptr_eq(&cache, &shared(&url, Some(Arc::downgrade(&a)))));
    assert!(!Arc::ptr_eq(
        &cache,
        &shared(&url, Some(Arc::downgrade(&b)))
    ));
    assert!(!Arc::ptr_eq(&cache, &shared(&url, None)));
}

#[test]
fn registry_evicts_the_least_recently_used_url() {
    let mut registry = VecDeque::new();
    let mut cache = |index| {
        lookup(
            &mut registry,
            &Url::parse(&format!("https://example.org/{index}")).unwrap(),
            None,
        )
    };
    let first = cache(0);
    let second = cache(1);
    for i in 2..128 {
        cache(i);
    }
    assert!(Arc::ptr_eq(&first, &cache(0)));
    cache(128);
    assert!(!Arc::ptr_eq(&second, &cache(1)));
    assert!(Arc::ptr_eq(&first, &cache(0)));
}
