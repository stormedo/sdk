use crate::{Bytes, Limits, Transport, TransportError, VerificationError as Error};
use async_lock::Mutex;
use base64::{Engine, engine::general_purpose::URL_SAFE_NO_PAD};
use ed25519_dalek::VerifyingKey;
use http::{HeaderValue, Request, StatusCode, header};
use serde_json::Value;
use std::{
    collections::{HashMap, VecDeque},
    sync::{Arc, LazyLock, Mutex as SyncMutex, Weak},
    time::{Duration, Instant},
};
use url::Url;

#[derive(Default)]
pub(crate) struct Cache {
    refresh: Mutex<()>,
    state: Mutex<State>,
}

#[derive(Clone, Default)]
struct State {
    generation: u64,
    last_error: Option<Error>,
    keys: HashMap<String, VerifyingKey>,
    etag: Option<HeaderValue>,
    expires: Option<Instant>,
    last_attempt: Option<Instant>,
}

struct Entry {
    url: Url,
    scope: Option<Weak<dyn Transport>>,
    cache: Arc<Cache>,
}

pub(crate) fn shared(url: &Url, scope: Option<Weak<dyn Transport>>) -> Arc<Cache> {
    static REGISTRY: LazyLock<SyncMutex<VecDeque<Entry>>> = LazyLock::new(Default::default);
    let mut entries = REGISTRY.lock().unwrap_or_else(|e| e.into_inner());
    lookup(&mut entries, url, scope)
}

fn lookup(
    entries: &mut VecDeque<Entry>,
    url: &Url,
    scope: Option<Weak<dyn Transport>>,
) -> Arc<Cache> {
    let index = entries.iter().position(|e| {
        e.url == *url
            && match (&e.scope, &scope) {
                (None, None) => true,
                (Some(a), Some(b)) => a.ptr_eq(b),
                _ => false,
            }
    });
    let entry = index
        .and_then(|i| entries.remove(i))
        .unwrap_or_else(|| Entry {
            url: url.clone(),
            scope,
            cache: Default::default(),
        });
    let cache = entry.cache.clone();
    entries.push_front(entry);
    entries.truncate(128);
    cache
}

impl Cache {
    pub(crate) async fn key(
        &self,
        url: &Url,
        transport: &dyn Transport,
        kid: &str,
    ) -> Result<VerifyingKey, Error> {
        let generation = {
            let state = self.state.lock().await;
            if state.fresh()
                && let Some(key) = state.keys.get(kid)
            {
                return Ok(*key);
            }
            state.generation
        };

        // Only refreshers wait for I/O. Hits can read the previous set until it expires.
        let _refresh = self.refresh.lock().await;
        let mut next = {
            let mut state = self.state.lock().await;
            if generation != state.generation {
                if let Some(error) = state.last_error {
                    return Err(error);
                }
                return state.lookup(kid);
            }
            if state.fresh()
                && state
                    .last_attempt
                    .is_some_and(|t| t.elapsed() < Duration::from_secs(30))
            {
                return Err(Error::UnknownSigningKey);
            }
            // Cancellation keeps the cooldown but leaves cold or expired entries retryable.
            state.last_attempt = Some(Instant::now());
            state.clone()
        };

        let result = next.refresh(url, transport).await;
        next.last_error = result.err();
        next.generation = next.generation.wrapping_add(1);
        let mut state = self.state.lock().await;
        *state = next;
        result?;
        state.lookup(kid)
    }
}

impl State {
    fn fresh(&self) -> bool {
        self.expires.is_some_and(|t| t > Instant::now())
    }

    fn lookup(&self, kid: &str) -> Result<VerifyingKey, Error> {
        self.keys.get(kid).copied().ok_or(Error::UnknownSigningKey)
    }

    async fn refresh(&mut self, url: &Url, transport: &dyn Transport) -> Result<(), Error> {
        let mut request = Request::get(url.as_str()).header(header::ACCEPT, "application/json");
        if let Some(etag) = &self.etag {
            request = request.header(header::IF_NONE_MATCH, etag);
        }
        let request = request
            .body(Bytes::new())
            .map_err(|_| Error::JwksUnavailable)?;
        let response = transport
            .execute(request, Limits::JWKS)
            .await
            .map_err(|e| match e {
                TransportError::TooLarge => Error::InvalidJwks,
                _ => Error::JwksUnavailable,
            })?;
        if response.status() == StatusCode::NOT_MODIFIED {
            if self.expires.is_none() {
                return Err(Error::InvalidJwks);
            }
        } else {
            if !response.status().is_success() {
                return Err(Error::JwksUnavailable);
            }
            if Limits::JWKS
                .max_response_bytes
                .is_some_and(|n| response.body().len() > n)
            {
                return Err(Error::InvalidJwks);
            }
            self.keys = parse_keys(response.body())?;
            self.etag = response.headers().get(header::ETAG).cloned();
        }
        self.expires = Instant::now().checked_add(lifetime(response.headers()));
        Ok(())
    }
}

fn lifetime(headers: &http::HeaderMap) -> Duration {
    let mut seconds = 0;
    for value in headers.get_all(header::CACHE_CONTROL) {
        for directive in value.to_str().unwrap_or_default().split(',') {
            let directive = directive.trim().to_ascii_lowercase();
            let (name, v) = directive.split_once('=').unwrap_or((&directive, ""));
            match name.trim() {
                "no-store" | "no-cache" => return Duration::ZERO,
                "max-age" => seconds = v.trim().trim_matches('"').parse::<u64>().unwrap_or(0),
                _ => {}
            }
        }
    }
    Duration::from_secs(seconds.min(315360000))
}

fn parse_keys(body: &[u8]) -> Result<HashMap<String, VerifyingKey>, Error> {
    #[derive(serde::Deserialize)]
    struct Document {
        keys: Vec<Value>,
    }
    let doc: Document = crate::client::parse_object(body).map_err(|_| Error::InvalidJwks)?;
    if doc.keys.len() > 8 {
        return Err(Error::InvalidJwks);
    }
    let mut keys = HashMap::new();
    for key in doc.keys {
        let kid = key["kid"]
            .as_str()
            .filter(|s| !s.is_empty())
            .ok_or(Error::InvalidJwks)?;
        if key["kty"] != "OKP"
            || key["crv"] != "Ed25519"
            || key["alg"] != "EdDSA"
            || key["use"] != "sig"
            || key.get("d").is_some()
            || keys.contains_key(kid)
        {
            return Err(Error::InvalidJwks);
        }
        let bytes = URL_SAFE_NO_PAD
            .decode(key["x"].as_str().ok_or(Error::InvalidJwks)?)
            .map_err(|_| Error::InvalidJwks)?;
        let public = VerifyingKey::try_from(bytes.as_slice()).map_err(|_| Error::InvalidJwks)?;
        keys.insert(kid.to_owned(), public);
    }
    Ok(keys)
}

#[cfg(test)]
#[path = "../tests/support/jwks.rs"]
mod tests;
