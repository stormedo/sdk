use crate::models::*;
use crate::{
    Bytes, Client, Error, OffsetDateTime,
    client::{Retry, decode, decode_checked, decode_list, key, validate_key},
};
use http::Method;
use serde::Deserialize;
use serde_json::{Value, json};
use std::{collections::BTreeMap, time::Duration};
use time::format_description::well_known::Rfc3339;

pub(crate) fn timestamp(t: OffsetDateTime) -> Result<String, Error> {
    t.format(&Rfc3339)
        .map_err(|_| Error::input("Invalid RFC 3339 timestamp"))
}

fn duration(value: Duration, min: u64, max: u64) -> Result<String, Error> {
    if value.subsec_nanos() != 0 || !(min..=max).contains(&value.as_secs()) {
        return Err(Error::input(&format!(
            "Duration must be {min} to {max} whole seconds"
        )));
    }
    Ok(format!("{}s", value.as_secs()))
}

pub(crate) fn delivery_settings(
    out: &mut Value,
    timeout: Option<Duration>,
    max_attempts: Option<u8>,
    max_wait: Option<Duration>,
    schedule: bool,
) -> Result<(), Error> {
    if let Some(t) = timeout {
        out["timeout"] = duration(t, 1, 300)?.into();
    }
    if max_attempts.is_some() || max_wait.is_some() {
        let mut retry = json!({});
        if !schedule {
            retry["backoff"] = "exponential".into();
        }
        if let Some(n) = max_attempts {
            if !(1..=20).contains(&n) {
                return Err(Error::input("max_attempts must be between 1 and 20"));
            }
            retry["max_attempts"] = n.into();
        }
        if let Some(t) = max_wait {
            retry["max_wait"] = duration(t, 3600, 86400)?.into();
        }
        out["retry"] = retry;
    }
    Ok(())
}

fn timing(delay: Option<Duration>, deliver_at: Option<OffsetDateTime>) -> Result<Value, Error> {
    let mut out = json!({});
    match (delay, deliver_at) {
        (Some(_), Some(_)) => return Err(Error::input("Choose delay or deliver_at")),
        (Some(d), None) => out["delay"] = duration(d, 1, 2592000)?.into(),
        (None, Some(t)) => {
            if (t - OffsetDateTime::now_utc()).abs() > time::Duration::days(30) {
                return Err(Error::input("deliver_at must be within 30 days"));
            }
            out["deliver_at"] = timestamp(t)?.into();
        }
        _ => {}
    }
    Ok(out)
}

/// Delivery settings for a JSON request or batch entry. Unset fields use API defaults.
#[derive(Default, Clone)]
pub struct SendOptions {
    pub method: Option<String>,
    pub headers: BTreeMap<String, String>,
    /// None omits the body. Some(Value::Null) sends JSON null.
    pub body: Option<Value>,
    pub metadata: BTreeMap<String, String>,
    pub delay: Option<Duration>,
    pub deliver_at: Option<OffsetDateTime>,
    pub timeout: Option<Duration>,
    pub max_attempts: Option<u8>,
    pub max_wait: Option<Duration>,
    pub queue: Option<String>,
    pub idempotency_key: Option<String>,
}

impl SendOptions {
    fn payload(self, url: &str) -> Result<Value, Error> {
        let mut out = timing(self.delay, self.deliver_at)?;
        out["url"] = url.into();
        if let Some(method) = self.method {
            out["method"] = method.into();
        }
        if let Some(body) = self.body {
            out["body"] = body;
        }
        if let Some(queue) = self.queue {
            out["queue"] = queue.into();
        }
        if !self.headers.is_empty() {
            out["headers"] = json!(self.headers);
        }
        if !self.metadata.is_empty() {
            out["metadata"] = json!(self.metadata);
        }
        delivery_settings(
            &mut out,
            self.timeout,
            self.max_attempts,
            self.max_wait,
            false,
        )?;
        Ok(out)
    }
}

#[derive(Debug, Deserialize)]
pub struct EnqueuedRequest {
    pub id: String,
    pub project_id: String,
    pub replayed_from_request_id: Option<String>,
    pub status: RequestStatus,
    #[serde(default, with = "time::serde::rfc3339::option")]
    pub scheduled_at: Option<OffsetDateTime>,
    #[serde(with = "time::serde::rfc3339")]
    pub created_at: OffsetDateTime,
}

impl Client {
    /// Enqueue a JSON request with an optional body. Use [Client::send_raw] to preserve exact bytes.
    pub async fn send(
        &self,
        url: &str,
        mut options: SendOptions,
    ) -> Result<EnqueuedRequest, Error> {
        let k = key(options.idempotency_key.take())?;
        decode(
            self.json(
                Method::POST,
                &["requests"],
                options.payload(url)?,
                Some(k),
                Retry::Once,
            )
            .await?,
        )
    }
}

/// Options for a byte-preserving send. Headers are forwarded to the destination.
#[derive(Default, Clone)]
pub struct SendRawOptions {
    pub method: Option<String>,
    pub headers: BTreeMap<String, String>,
    pub content_type: Option<String>,
    pub delay: Option<Duration>,
    pub deliver_at: Option<OffsetDateTime>,
    pub timeout: Option<Duration>,
    pub max_attempts: Option<u8>,
    pub max_wait: Option<Duration>,
    pub queue: Option<String>,
    pub idempotency_key: Option<String>,
}

/// One batch item. A supplied item key must be unique across the batch.
pub struct BatchRequest {
    pub url: String,
    pub options: SendOptions,
}

/// Filters shared by request history and failed replay. The creation window includes `from` and excludes `to`.
#[derive(Default, Clone)]
pub struct RequestFilters {
    pub search: Option<String>,
    pub method: Option<String>,
    pub source: Option<String>,
    pub from: Option<OffsetDateTime>,
    pub to: Option<OffsetDateTime>,
    pub cursor: Option<String>,
    pub limit: Option<u32>,
}

impl RequestFilters {
    fn fields(&self) -> Result<BTreeMap<&'static str, String>, Error> {
        let mut fields = BTreeMap::new();
        for (k, v) in [
            ("search", &self.search),
            ("method", &self.method),
            ("source", &self.source),
            ("cursor", &self.cursor),
        ] {
            if let Some(v) = v {
                fields.insert(k, v.clone());
            }
        }
        if let Some(t) = self.from {
            fields.insert("from", timestamp(t)?);
        }
        if let Some(t) = self.to {
            fields.insert("to", timestamp(t)?);
        }
        Ok(fields)
    }
}

impl Client {
    /// Forward exact bytes, including an empty body, without JSON encoding.
    pub async fn send_raw(
        &self,
        url: &str,
        body: Bytes,
        options: SendRawOptions,
    ) -> Result<EnqueuedRequest, Error> {
        let mut endpoint = self.url(&["send"])?;
        let mut params = timing(options.delay, options.deliver_at)?;
        delivery_settings(
            &mut params,
            options.timeout,
            options.max_attempts,
            options.max_wait,
            false,
        )?;
        {
            let mut query = endpoint.query_pairs_mut();
            query.append_pair("url", url);
            for (k, v) in [
                ("method", options.method.as_deref()),
                ("queue", options.queue.as_deref()),
                ("delay", params["delay"].as_str()),
                ("deliver_at", params["deliver_at"].as_str()),
                ("timeout", params["timeout"].as_str()),
                ("max_wait", params["retry"]["max_wait"].as_str()),
            ] {
                if let Some(v) = v {
                    query.append_pair(k, v);
                }
            }
            if let Some(n) = options.max_attempts {
                query.append_pair("max_attempts", &n.to_string());
            }
        }
        let mut request = self
            .request(Method::POST, endpoint)
            .header("idempotency-key", key(options.idempotency_key)?);
        if let Some(content_type) = options.content_type {
            request = request.header("content-type", content_type);
        }
        for (name, value) in options.headers {
            let name = http::HeaderName::try_from(name)
                .map_err(|_| Error::input("Invalid forwarded header name"))?;
            let mut value = http::HeaderValue::try_from(value)
                .map_err(|_| Error::input("Invalid forwarded header value"))?;
            value.set_sensitive(true);
            request = request.header(format!("x-forward-{name}"), value);
        }
        decode(self.execute(request, body, Retry::Once).await?)
    }

    /// Submit 1 to 100 JSON requests in order with one batch-level idempotency key.
    pub async fn send_batch(
        &self,
        requests: Vec<BatchRequest>,
        idempotency_key: Option<String>,
    ) -> Result<Vec<EnqueuedRequest>, Error> {
        #[derive(Deserialize)]
        struct Batch {
            #[serde(deserialize_with = "crate::client::objects")]
            requests: Vec<EnqueuedRequest>,
        }
        if !(1..=100).contains(&requests.len()) {
            return Err(Error::input("Expected 1 to 100 batch items"));
        }
        let mut keys = std::collections::HashSet::new();
        let mut items = Vec::with_capacity(requests.len());
        for BatchRequest { url, mut options } in requests {
            let item_key = options.idempotency_key.take();
            let mut item = options.payload(&url)?;
            if let Some(k) = item_key {
                validate_key(&k)?;
                if !keys.insert(k.clone()) {
                    return Err(Error::input("Duplicate batch item idempotency key"));
                }
                item["idempotency_key"] = k.into();
            }
            items.push(item);
        }
        let count = items.len();
        let response = self
            .json(
                Method::POST,
                &["requests", "batch"],
                json!({"requests":items}),
                Some(key(idempotency_key)?),
                Retry::Once,
            )
            .await?;
        let batch = decode_checked(response, |b: &Batch| b.requests.len() == count)?;
        Ok(batch.requests)
    }

    /// List one page of request history, newest first. Pass the next cursor in the filters.
    pub async fn list_requests(
        &self,
        status: Option<RequestStatus>,
        filters: RequestFilters,
    ) -> Result<RequestListPage, Error> {
        let mut url = self.url(&["requests"])?;
        let mut fields = filters.fields()?;
        if let Some(s) = status {
            fields.insert("status", s.as_str().into());
        }
        if let Some(limit) = filters.limit {
            fields.insert("limit", limit.to_string());
        }
        if !fields.is_empty() {
            url.query_pairs_mut().extend_pairs(fields);
        }
        decode(
            self.execute(self.request(Method::GET, url), Bytes::new(), Retry::Once)
                .await?,
        )
    }

    /// Retrieve a request, including its delivery settings and attempts.
    pub async fn get_request(&self, id: &str) -> Result<RequestDetail, Error> {
        decode(self.retrying(Method::GET, &["requests", id]).await?)
    }

    /// Read delivery attempts and retry decisions for one request.
    pub async fn list_request_attempts(&self, id: &str) -> Result<Vec<RequestAttempt>, Error> {
        decode_list(
            self.retrying(Method::GET, &["requests", id, "attempts"])
                .await?,
        )
    }

    /// Cancel an outstanding request or request cancellation of an in-flight delivery.
    pub async fn cancel_request(&self, id: &str) -> Result<RequestCancellation, Error> {
        decode(
            self.retrying(Method::POST, &["requests", id, "cancel"])
                .await?,
        )
    }

    /// Enqueue a new copy of a request with a separate idempotency key.
    pub async fn replay_request(
        &self,
        id: &str,
        idempotency_key: Option<String>,
    ) -> Result<EnqueuedRequest, Error> {
        let builder = self
            .request(Method::POST, self.url(&["requests", id, "replay"])?)
            .header("idempotency-key", key(idempotency_key)?);
        decode(self.execute(builder, Bytes::new(), Retry::Once).await?)
    }

    /// Replay one page of failures. Supply the returned cursor to continue the same pass.
    pub async fn replay_failed_requests(
        &self,
        filters: RequestFilters,
    ) -> Result<FailedRequestReplay, Error> {
        self.replay_page(&filters, None).await
    }

    async fn replay_page(
        &self,
        filters: &RequestFilters,
        seen: Option<&std::collections::HashSet<String>>,
    ) -> Result<FailedRequestReplay, Error> {
        let mut payload = json!(filters.fields()?);
        if let Some(limit) = filters.limit {
            if !(1..=100).contains(&limit) {
                return Err(Error::input("Replay limit must be between 1 and 100"));
            }
            payload["limit"] = limit.into();
        }
        // Accepted sources disappear from the next query, so retrying can replay another page.
        let response = self
            .json(
                Method::POST,
                &["requests", "replay"],
                payload,
                None,
                Retry::Never,
            )
            .await?;
        decode_checked(response, |page: &FailedRequestReplay| {
            !page.has_more
                || page.stopped_by_plan_limit
                || seen.is_none_or(|seen| {
                    page.next_cursor
                        .as_ref()
                        .is_some_and(|c| !c.is_empty() && !seen.contains(c))
                })
        })
    }

    /// Follow the replay cursor until complete or the plan limit interrupts progress.
    pub async fn replay_all_failed_requests(
        &self,
        mut filters: RequestFilters,
    ) -> Result<FailedRequestReplay, Error> {
        let mut combined = FailedRequestReplay::default();
        let mut seen = std::collections::HashSet::new();
        loop {
            if let Some(cursor) = &filters.cursor {
                seen.insert(cursor.clone());
            }
            let page = match self.replay_page(&filters, Some(&seen)).await {
                Ok(page) => page,
                Err(e)
                    if combined.has_more
                        && e.status == Some(429)
                        && e.code == "plan_limit_exceeded" =>
                {
                    combined.stopped_by_plan_limit = true;
                    return Ok(combined);
                }
                Err(e) => return Err(e),
            };
            combined.replayed.extend(page.replayed);
            combined.skipped.extend(page.skipped);
            combined.next_cursor = page.next_cursor;
            combined.has_more = page.has_more;
            combined.stopped_by_plan_limit = page.stopped_by_plan_limit;
            if !combined.has_more || combined.stopped_by_plan_limit {
                return Ok(combined);
            }
            filters.cursor = combined.next_cursor.clone();
        }
    }
}
