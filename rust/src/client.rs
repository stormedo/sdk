use crate::{Bytes, Limits, Transport, TransportError};
use base64::{Engine, engine::general_purpose::URL_SAFE_NO_PAD};
use http::{HeaderValue, Method, Request, Response, header};
use serde::{
    Deserialize, Deserializer,
    de::{DeserializeOwned, Error as _, MapAccess, Visitor, value::MapAccessDeserializer},
};
use serde_json::Value;
use std::sync::Arc;
use url::Url;

pub(crate) const API: &str = "https://api.stormedo.com";

/// An API failure or local validation error.
#[derive(Debug, thiserror::Error)]
#[error("{code}: {message}")]
#[non_exhaustive]
pub struct Error {
    pub status: Option<u16>,
    pub request_id: Option<String>,
    pub code: String,
    pub message: String,
    pub details: Option<Value>,
}

impl Error {
    fn new(code: &str, message: &str) -> Self {
        Self {
            code: code.into(),
            message: message.into(),
            status: None,
            request_id: None,
            details: None,
        }
    }
    pub(crate) fn input(message: &str) -> Self {
        Self::new("invalid_input", message)
    }
    fn invalid(status: u16, request_id: Option<String>) -> Self {
        Self {
            status: Some(status),
            request_id,
            ..Self::new("invalid_response", "Invalid Stormedo response")
        }
    }
}

impl From<TransportError> for Error {
    fn from(err: TransportError) -> Self {
        let code = match err {
            TransportError::Network => "network_error",
            TransportError::Cancelled => "request_aborted",
            TransportError::TooLarge => "invalid_response",
            TransportError::Configuration => "invalid_input",
        };
        Self::new(code, &err.to_string())
    }
}

// Serde also accepts structs encoded as positional arrays. The API requires named fields.
pub(crate) fn object<'de, D: Deserializer<'de>, T: DeserializeOwned>(de: D) -> Result<T, D::Error> {
    struct NamedFields<T>(std::marker::PhantomData<T>);
    impl<'de, T: DeserializeOwned> Visitor<'de> for NamedFields<T> {
        type Value = T;
        fn expecting(&self, f: &mut std::fmt::Formatter) -> std::fmt::Result {
            f.write_str("a JSON object")
        }
        fn visit_map<M: MapAccess<'de>>(self, map: M) -> Result<T, M::Error> {
            T::deserialize(MapAccessDeserializer::new(map))
        }
    }
    de.deserialize_map(NamedFields(std::marker::PhantomData))
}

pub(crate) fn parse_object<T: DeserializeOwned>(body: &[u8]) -> serde_json::Result<T> {
    let mut de = serde_json::Deserializer::from_slice(body);
    let value = object(&mut de)?;
    de.end()?;
    Ok(value)
}

pub(crate) fn objects<'de, D: Deserializer<'de>, T: DeserializeOwned>(
    de: D,
) -> Result<Vec<T>, D::Error> {
    let items = Vec::<Value>::deserialize(de)?;
    items
        .into_iter()
        .map(|item| object(item).map_err(D::Error::custom))
        .collect()
}

pub(crate) fn optional_object<'de, D: Deserializer<'de>, T: DeserializeOwned>(
    de: D,
) -> Result<Option<T>, D::Error> {
    Option::<Value>::deserialize(de)?
        .map(object)
        .transpose()
        .map_err(D::Error::custom)
}

#[derive(Deserialize)]
struct Envelope {
    success: bool,
    request_id: String,
    data: Value,
    error: Value,
}
#[derive(Deserialize)]
struct Failure {
    code: String,
    message: String,
    details: Option<Value>,
}

pub(crate) fn decode<T: DeserializeOwned>(response: Response<Bytes>) -> Result<T, Error> {
    decode_checked(response, |_| true)
}

pub(crate) fn decode_checked<T: DeserializeOwned>(
    response: Response<Bytes>,
    valid: impl FnOnce(&T) -> bool,
) -> Result<T, Error> {
    decode_with(response, |data| object(data).ok().filter(valid))
}

pub(crate) fn decode_list<T: DeserializeOwned>(response: Response<Bytes>) -> Result<Vec<T>, Error> {
    decode_with(response, |data| objects(data).ok())
}

fn decode_with<T>(
    response: Response<Bytes>,
    parse: impl FnOnce(Value) -> Option<T>,
) -> Result<T, Error> {
    let status = response.status();
    let fallback = response
        .headers()
        .get("x-request-id")
        .and_then(|v| v.to_str().ok())
        .map(String::from);
    let env: Envelope = parse_object(response.body())
        .map_err(|_| Error::invalid(status.as_u16(), fallback.clone()))?;
    let id = if env.request_id.is_empty() {
        fallback
    } else {
        Some(env.request_id)
    };
    let failure: Option<Failure> =
        optional_object(env.error).map_err(|_| Error::invalid(status.as_u16(), id.clone()))?;
    if !status.is_success() || !env.success {
        let mut err = Error::new("http_error", "Stormedo rejected the request");
        err.status = Some(status.as_u16());
        err.request_id = id;
        if let Some(f) = failure {
            if !f.code.is_empty() {
                err.code = f.code;
            }
            if !f.message.is_empty() {
                err.message = f.message;
            }
            err.details = f.details;
        }
        return Err(err);
    }
    parse(env.data).ok_or_else(|| Error::invalid(status.as_u16(), id))
}

pub(crate) fn base_url(value: &str) -> Result<Url, Error> {
    let url = Url::parse(value).map_err(|_| Error::input("Invalid URL"))?;
    if !matches!(url.scheme(), "http" | "https")
        || !url.has_host()
        || !url.username().is_empty()
        || url.password().is_some()
        || url.query().is_some()
        || url.fragment().is_some()
    {
        return Err(Error::input(
            "Expected an absolute HTTP(S) URL without credentials, query or fragment",
        ));
    }
    Ok(url)
}

pub(crate) fn append(mut url: Url, segments: &[&str]) -> Result<Url, Error> {
    if segments.iter().any(|s| matches!(*s, "" | "." | "..")) {
        return Err(Error::input("Invalid resource ID"));
    }
    url.path_segments_mut()
        .map_err(|_| Error::input("Invalid base URL"))?
        .pop_if_empty()
        .extend(segments);
    Ok(url)
}

pub(crate) enum Retry {
    Never,
    Once,
}

/// Async API client scoped to a single project. Clones share the transport.
#[derive(Clone)]
pub struct Client {
    base: Url,
    authorization: HeaderValue,
    transport: Arc<dyn Transport>,
}

impl Client {
    /// Build with the default Tokio transport. Supply the project API key without a Bearer prefix.
    #[cfg(feature = "reqwest")]
    pub fn new(token: &str) -> Result<Self, Error> {
        Self::with_transport(token, Arc::new(crate::ReqwestTransport::new()?))
    }
    /// Use a caller-supplied HTTP transport for every API operation.
    pub fn with_transport(token: &str, transport: Arc<dyn Transport>) -> Result<Self, Error> {
        if token.is_empty() || token.trim() != token || token.chars().any(char::is_control) {
            return Err(Error::input("Invalid project token"));
        }
        let mut authorization = HeaderValue::from_str(&format!("Bearer {token}"))
            .map_err(|_| Error::input("Invalid project token"))?;
        authorization.set_sensitive(true);
        Ok(Self {
            base: base_url(API)?,
            authorization,
            transport,
        })
    }
    /// Override the trusted API base, preserving any path prefix. The project token goes to this URL.
    pub fn with_base_url(mut self, url: &str) -> Result<Self, Error> {
        self.base = base_url(url)?;
        Ok(self)
    }
    pub(crate) fn url(&self, path: &[&str]) -> Result<Url, Error> {
        append(self.base.clone(), path)
    }
    pub(crate) fn request(&self, method: Method, url: Url) -> http::request::Builder {
        Request::builder()
            .method(method)
            .uri(url.as_str())
            .header(header::AUTHORIZATION, self.authorization.clone())
            .header(
                header::USER_AGENT,
                concat!("stormedo-rust/", env!("CARGO_PKG_VERSION")),
            )
    }
    pub(crate) async fn execute(
        &self,
        builder: http::request::Builder,
        body: Bytes,
        retry: Retry,
    ) -> Result<Response<Bytes>, Error> {
        let request = builder
            .body(body)
            .map_err(|_| Error::input("Invalid request URL or headers"))?;
        if matches!(retry, Retry::Once) {
            match self.transport.execute(request.clone(), Limits::API).await {
                Err(TransportError::Network) => {}
                other => return Ok(other?),
            }
        }
        Ok(self.transport.execute(request, Limits::API).await?)
    }
    pub(crate) async fn retrying(
        &self,
        method: Method,
        path: &[&str],
    ) -> Result<Response<Bytes>, Error> {
        self.execute(
            self.request(method, self.url(path)?),
            Bytes::new(),
            Retry::Once,
        )
        .await
    }

    pub(crate) async fn json(
        &self,
        method: Method,
        path: &[&str],
        payload: Value,
        key: Option<String>,
        retry: Retry,
    ) -> Result<Response<Bytes>, Error> {
        let mut builder = self
            .request(method, self.url(path)?)
            .header(header::CONTENT_TYPE, "application/json");
        if let Some(key) = key {
            builder = builder.header("idempotency-key", key);
        }
        self.execute(builder, Bytes::from(payload.to_string()), retry)
            .await
    }
}

pub(crate) fn validate_key(value: &str) -> Result<(), Error> {
    if value.trim().is_empty() || value.len() > 255 || value.chars().any(char::is_control) {
        return Err(Error::input(
            "Expected a nonblank idempotency key of at most 255 bytes without control characters",
        ));
    }
    Ok(())
}

pub(crate) fn key(value: Option<String>) -> Result<String, Error> {
    if let Some(value) = value {
        validate_key(&value)?;
        if !value.is_ascii() {
            return Err(Error::input("Idempotency-Key headers must be ASCII"));
        }
        return Ok(value);
    }
    let mut bytes = [0u8; 16];
    getrandom::fill(&mut bytes).map_err(|_| {
        Error::new(
            "randomness_unavailable",
            "Could not generate an idempotency key",
        )
    })?;
    Ok(URL_SAFE_NO_PAD.encode(bytes))
}
