use crate::{
    Bytes, Client, Error, OffsetDateTime, RequestMethod, ScheduleRunOutcome, ScheduleStatus,
    client::{Retry, decode, decode_checked, decode_list, key},
    requests::{delivery_settings, timestamp},
};
use http::{Method, StatusCode};
use serde::Deserialize;
use serde_json::{Value, json};
use std::{collections::BTreeMap, time::Duration};
use time::format_description::well_known::Rfc3339;
use url::Url;

#[derive(Clone, Debug)]
pub enum Timing {
    Cron {
        expression: String,
        timezone: String,
    },
    Interval {
        every: Duration,
        starts_at: Option<OffsetDateTime>,
    },
}

impl Timing {
    /// Use a five-field cron expression and IANA timezone.
    pub fn cron(expression: &str, timezone: &str) -> Self {
        Self::Cron {
            expression: expression.into(),
            timezone: timezone.into(),
        }
    }
    /// Run every 1 to 43,200 whole minutes. On creation an explicit start must be in the future.
    pub fn interval(every: Duration, starts_at: Option<OffsetDateTime>) -> Self {
        Self::Interval { every, starts_at }
    }

    fn payload(self, create: bool) -> Result<Value, Error> {
        match self {
            Self::Cron {
                expression,
                timezone,
            } => {
                if expression.trim().len() > 255
                    || expression.split_whitespace().count() != 5
                    || !(1..=64).contains(&timezone.trim().len())
                {
                    return Err(Error::input("Expected a five-field cron and timezone"));
                }
                Ok(json!({"type":"cron","expression":expression,"timezone":timezone}))
            }
            Self::Interval { every, starts_at } => {
                let seconds = every.as_secs();
                if !(60..=2592000).contains(&seconds)
                    || seconds % 60 != 0
                    || every.subsec_nanos() != 0
                {
                    return Err(Error::input("Interval must be 1 to 43200 whole minutes"));
                }
                let mut out = json!({"type":"interval","every_seconds":seconds});
                if let Some(t) = starts_at {
                    if create && t <= OffsetDateTime::now_utc() {
                        return Err(Error::input("Start time must be in the future"));
                    }
                    out["starts_at"] = timestamp(t)?.into();
                }
                Ok(out)
            }
        }
    }
}

#[derive(Default, Clone)]
pub struct ScheduleRequest {
    pub url: String,
    pub method: Option<String>,
    pub body: Option<Value>,
    pub headers: BTreeMap<String, String>,
    pub timeout: Option<Duration>,
    pub max_wait: Option<Duration>,
    pub max_attempts: Option<u8>,
}

impl ScheduleRequest {
    fn payload(self) -> Result<Value, Error> {
        if !Url::parse(&self.url)
            .is_ok_and(|url| url.has_host() && matches!(url.scheme(), "http" | "https"))
        {
            return Err(Error::input("Expected an absolute HTTP(S) destination"));
        }
        let mut out = json!({"url":self.url});
        if let Some(method) = self.method {
            out["method"] = method.into();
        }
        if let Some(body) = self.body {
            out["body"] = body;
        }
        if !self.headers.is_empty() {
            out["headers"] = json!(self.headers);
        }
        delivery_settings(
            &mut out,
            self.timeout,
            self.max_attempts,
            self.max_wait,
            true,
        )?;
        Ok(out)
    }
}

#[derive(Default, Clone)]
pub struct ScheduleUpdate {
    pub name: Option<String>,
    pub timing: Option<Timing>,
    /// Replaces the complete request definition when present.
    pub request: Option<ScheduleRequest>,
}

impl ScheduleUpdate {
    fn payload(self, create: bool) -> Result<Value, Error> {
        let mut out = json!({});
        if let Some(name) = self.name {
            if !(1..=120).contains(&name.trim().len()) {
                return Err(Error::input("Expected a schedule name of 1 to 120 bytes"));
            }
            out["name"] = name.into();
        }
        if let Some(t) = self.timing {
            out["timing"] = t.payload(create)?;
        }
        if let Some(req) = self.request {
            out["request"] = req.payload()?;
        }
        if out.as_object().is_none_or(|m| m.is_empty()) {
            return Err(Error::input("No schedule changes supplied"));
        }
        Ok(out)
    }
}

#[derive(Debug, Deserialize)]
#[serde(try_from = "Value")]
pub enum ScheduleTiming {
    Cron {
        expression: String,
        timezone: String,
    },
    Interval {
        every_seconds: u64,
        starts_at: OffsetDateTime,
    },
    Unknown(String),
}
impl TryFrom<Value> for ScheduleTiming {
    type Error = &'static str;
    fn try_from(v: Value) -> Result<Self, Self::Error> {
        let string = |k: &str| v[k].as_str().ok_or("Invalid schedule timing");
        Ok(match string("type")? {
            "cron" => Self::Cron {
                expression: string("expression")?.into(),
                timezone: string("timezone")?.into(),
            },
            "interval" => Self::Interval {
                every_seconds: v["every_seconds"].as_u64().ok_or("Invalid interval")?,
                starts_at: OffsetDateTime::parse(string("starts_at")?, &Rfc3339)
                    .map_err(|_| "Invalid start time")?,
            },
            other => Self::Unknown(other.into()),
        })
    }
}

#[derive(Debug, Deserialize)]
pub struct ScheduleSummary {
    pub id: String,
    pub name: String,
    pub timing: ScheduleTiming,
    pub status: ScheduleStatus,
    pub url: String,
    pub method: RequestMethod,
    pub max_attempts: u32,
    pub max_wait_seconds: u32,
    pub timeout_seconds: u32,
    #[serde(default, with = "time::serde::rfc3339::option")]
    pub next_run_at: Option<OffsetDateTime>,
    #[serde(default, with = "time::serde::rfc3339::option")]
    pub last_run_at: Option<OffsetDateTime>,
    pub last_run_outcome: Option<ScheduleRunOutcome>,
    #[serde(with = "time::serde::rfc3339")]
    pub created_at: OffsetDateTime,
    #[serde(with = "time::serde::rfc3339")]
    pub updated_at: OffsetDateTime,
}

#[derive(Debug, Deserialize)]
pub struct ScheduleDetail {
    pub id: String,
    pub name: String,
    pub timing: ScheduleTiming,
    pub status: ScheduleStatus,
    #[serde(deserialize_with = "crate::client::object")]
    pub request: ScheduleRequestDefinition,
    #[serde(default, with = "time::serde::rfc3339::option")]
    pub next_run_at: Option<OffsetDateTime>,
    #[serde(default, with = "time::serde::rfc3339::option")]
    pub last_run_at: Option<OffsetDateTime>,
    pub last_run_outcome: Option<ScheduleRunOutcome>,
    #[serde(with = "time::serde::rfc3339")]
    pub created_at: OffsetDateTime,
    #[serde(with = "time::serde::rfc3339")]
    pub updated_at: OffsetDateTime,
}

#[derive(Debug, Deserialize)]
pub struct ScheduleRequestDefinition {
    pub url: String,
    pub method: RequestMethod,
    pub body: Value,
    pub headers: BTreeMap<String, String>,
    pub max_attempts: u32,
    pub max_wait_seconds: u32,
    pub timeout_seconds: u32,
}

impl Client {
    /// Create a recurring request. The optional key deduplicates schedule creation.
    pub async fn create_schedule(
        &self,
        name: &str,
        timing: Timing,
        request: ScheduleRequest,
        idempotency_key: Option<String>,
    ) -> Result<ScheduleSummary, Error> {
        let payload = ScheduleUpdate {
            name: Some(name.into()),
            timing: Some(timing),
            request: Some(request),
        }
        .payload(true)?;
        decode(
            self.json(
                Method::POST,
                &["schedules"],
                payload,
                Some(key(idempotency_key)?),
                Retry::Once,
            )
            .await?,
        )
    }

    /// List all schedules in the project.
    pub async fn list_schedules(&self) -> Result<Vec<ScheduleSummary>, Error> {
        decode_list(self.retrying(Method::GET, &["schedules"]).await?)
    }

    /// Read the full request definition and schedule timing.
    pub async fn get_schedule(&self, id: &str) -> Result<ScheduleDetail, Error> {
        decode(self.retrying(Method::GET, &["schedules", id]).await?)
    }

    /// Change only supplied fields. A transport failure leaves the outcome unknown.
    pub async fn update_schedule(
        &self,
        id: &str,
        changes: ScheduleUpdate,
    ) -> Result<ScheduleSummary, Error> {
        decode(
            self.json(
                Method::PATCH,
                &["schedules", id],
                changes.payload(false)?,
                None,
                Retry::Never,
            )
            .await?,
        )
    }

    /// Suspend future runs until the schedule is resumed.
    pub async fn pause_schedule(&self, id: &str) -> Result<ScheduleSummary, Error> {
        decode(
            self.retrying(Method::POST, &["schedules", id, "pause"])
                .await?,
        )
    }
    /// Resume a paused schedule.
    pub async fn resume_schedule(&self, id: &str) -> Result<ScheduleSummary, Error> {
        decode(
            self.retrying(Method::POST, &["schedules", id, "resume"])
                .await?,
        )
    }

    /// Delete a schedule. A transport failure is never retried.
    pub async fn delete_schedule(&self, id: &str) -> Result<(), Error> {
        let response = self
            .execute(
                self.request(Method::DELETE, self.url(&["schedules", id])?),
                Bytes::new(),
                Retry::Never,
            )
            .await?;
        if response.status() == StatusCode::NO_CONTENT {
            return Ok(());
        }
        decode_checked(response, |_| false)
    }
}
