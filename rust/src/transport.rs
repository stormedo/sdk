use bytes::Bytes;
use http::{Request, Response};
use std::{future::Future, pin::Pin, time::Duration};

/// Per-attempt bounds, including the complete response body.
#[derive(Debug, Clone, Copy)]
#[non_exhaustive]
pub struct Limits {
    pub timeout: Duration,
    pub max_response_bytes: Option<usize>,
}

impl Limits {
    pub(crate) const API: Self = Self {
        timeout: Duration::from_secs(30),
        max_response_bytes: None,
    };
    pub(crate) const JWKS: Self = Self {
        timeout: Duration::from_secs(5),
        max_response_bytes: Some(65536),
    };
}

/// Only network failures (including timeouts and incomplete reads) are retryable.
#[derive(Debug, Clone, Copy, PartialEq, Eq, thiserror::Error)]
#[non_exhaustive]
pub enum TransportError {
    #[error("network failure")]
    Network,
    #[error("request cancelled")]
    Cancelled,
    #[error("response too large")]
    TooLarge,
    #[error("invalid transport configuration")]
    Configuration,
}

pub type TransportFuture<'a> =
    Pin<Box<dyn Future<Output = Result<Response<Bytes>, TransportError>> + Send + 'a>>;

/// Perform a single exchange. Validate TLS, enforce both limits during I/O,
/// preserve status and headers, and never redirect, retry or log credentials.
/// Dropping the future must cancel outstanding work.
pub trait Transport: Send + Sync {
    fn execute(&self, request: Request<Bytes>, limits: Limits) -> TransportFuture<'_>;
}

/// A pooled, Tokio-based transport.
#[cfg(feature = "reqwest")]
#[derive(Clone)]
pub struct ReqwestTransport(reqwest::Client);

#[cfg(feature = "reqwest")]
impl ReqwestTransport {
    pub fn new() -> Result<Self, TransportError> {
        reqwest::Client::builder()
            .tls_backend_rustls()
            .redirect(reqwest::redirect::Policy::none())
            .retry(reqwest::retry::never())
            .no_gzip()
            .no_brotli()
            .no_deflate()
            .no_zstd()
            .build()
            .map(Self)
            .map_err(|_| TransportError::Configuration)
    }
}

#[cfg(feature = "reqwest")]
impl Transport for ReqwestTransport {
    fn execute(&self, request: Request<Bytes>, limits: Limits) -> TransportFuture<'_> {
        Box::pin(async move {
            let (parts, body) = request.into_parts();
            let mut response = self
                .0
                .request(parts.method, parts.uri.to_string())
                .headers(parts.headers)
                .body(body)
                .timeout(limits.timeout)
                .send()
                .await
                .map_err(|e| {
                    if e.is_builder() {
                        TransportError::Configuration
                    } else {
                        TransportError::Network
                    }
                })?;
            let max = limits.max_response_bytes.unwrap_or(usize::MAX);
            if response
                .content_length()
                .is_some_and(|len| len > max as u64)
            {
                return Err(TransportError::TooLarge);
            }
            let mut bytes = Vec::new();
            while let Some(chunk) = response
                .chunk()
                .await
                .map_err(|_| TransportError::Network)?
            {
                if chunk.len() > max - bytes.len() {
                    return Err(TransportError::TooLarge);
                }
                bytes.extend_from_slice(&chunk);
            }
            let mut result = Response::new(Bytes::from(bytes));
            *result.status_mut() = response.status();
            *result.headers_mut() = std::mem::take(response.headers_mut());
            Ok(result)
        })
    }
}

#[cfg(all(test, feature = "reqwest"))]
mod tests {
    use super::*;
    use std::{
        io::{BufRead, BufReader, Read, Write},
        net::TcpListener,
        thread,
    };

    fn read_headers(reader: &mut impl BufRead) -> String {
        let mut headers = String::new();
        while !headers.ends_with("\r\n\r\n") {
            assert_ne!(reader.read_line(&mut headers).unwrap(), 0);
        }
        headers
    }

    async fn exchange(response: Vec<u8>, stall: bool) -> Result<Response<Bytes>, TransportError> {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = listener.local_addr().unwrap();
        let server = thread::spawn(move || {
            let (mut s, _) = listener.accept().unwrap();
            let mut reader = BufReader::new(&mut s);
            read_headers(&mut reader);
            let _ = s.write_all(&response);
            if stall {
                s.set_read_timeout(Some(Duration::from_secs(2))).unwrap();
                let mut buf = [0; 1];
                assert_eq!(s.read(&mut buf).unwrap(), 0);
            }
        });
        let mut limits = Limits::JWKS;
        if stall {
            limits.timeout = Duration::from_millis(150);
        }
        let req = Request::get(format!("http://{addr}/keys"))
            .body(Bytes::new())
            .unwrap();
        let result = ReqwestTransport::new().unwrap().execute(req, limits).await;
        tokio::task::spawn_blocking(move || server.join().unwrap())
            .await
            .unwrap();
        result
    }

    #[tokio::test]
    async fn enforces_limit_with_and_without_content_length() {
        for size in [65536, 65537] {
            let body = "x".repeat(size);
            for data in [
                format!("Content-Length: {size}\r\n\r\n{body}"),
                format!("Transfer-Encoding: chunked\r\n\r\n{size:x}\r\n{body}\r\n0\r\n\r\n"),
            ] {
                let result =
                    exchange(format!("HTTP/1.1 200 OK\r\n{data}").into_bytes(), false).await;
                if size == 65536 {
                    assert_eq!(result.unwrap().body().len(), size);
                } else {
                    assert_eq!(result.unwrap_err(), TransportError::TooLarge);
                }
            }
        }
    }

    #[tokio::test]
    async fn returns_redirect_and_bounds_slow_or_truncated_body() {
        let target = TcpListener::bind("127.0.0.1:0").unwrap();
        target.set_nonblocking(true).unwrap();
        let response = format!(
            "HTTP/1.1 307 Temporary Redirect\r\nLocation: http://{}/\r\nContent-Length: 0\r\n\r\n",
            target.local_addr().unwrap()
        );
        assert_eq!(
            exchange(response.into_bytes(), false)
                .await
                .unwrap()
                .status(),
            307
        );
        assert_eq!(
            target.accept().unwrap_err().kind(),
            std::io::ErrorKind::WouldBlock
        );
        for stall in [true, false] {
            let partial = b"HTTP/1.1 200 OK\r\nContent-Length: 8\r\n\r\nx";
            assert_eq!(
                exchange(partial.to_vec(), stall).await.unwrap_err(),
                TransportError::Network
            );
        }
    }
}
