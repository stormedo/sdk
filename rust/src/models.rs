use serde::Deserialize;
use std::collections::BTreeMap;
use time::OffsetDateTime;

// Preserve new wire values while still rejecting non-string values.
macro_rules! wire_enum {
    ($name:ident { $($variant:ident => $value:literal),+ }) => {
        #[derive(Debug, Clone, PartialEq, Eq, Deserialize)]
        #[non_exhaustive]
        #[serde(from = "String")]
        pub enum $name { $($variant,)+ Unknown(String) }
        impl From<String> for $name {
            fn from(value: String) -> Self {
                match value.as_str() {
                    $($value => Self::$variant,)+
                    _ => Self::Unknown(value),
                }
            }
        }
        impl $name {
            pub fn as_str(&self) -> &str {
                match self {
                    $(Self::$variant => $value,)+
                    Self::Unknown(value) => value,
                }
            }
        }
    }
}

wire_enum!(RequestStatus {
    Scheduled => "scheduled",
    Queued => "queued",
    Delivering => "delivering",
    Succeeded => "succeeded",
    Failed => "failed",
    Cancelled => "cancelled"
});

wire_enum!(RequestMethod {
    Get => "GET",
    Post => "POST",
    Put => "PUT",
    Patch => "PATCH",
    Delete => "DELETE"
});

wire_enum!(AttemptStatus {
    Succeeded => "succeeded",
    Failed => "failed"
});

wire_enum!(RetryReason {
    NetworkError => "network_error",
    Timeout => "timeout",
    Http408 => "http_408",
    Http429 => "http_429",
    Http5xx => "http_5xx"
});

wire_enum!(RetryAfterStatus {
    Valid => "valid",
    Invalid => "invalid",
    Capped => "capped"
});

wire_enum!(DelaySource {
    ExponentialBackoff => "exponential_backoff",
    RetryAfter => "retry_after"
});

wire_enum!(CancellationStatus {
    Requested => "cancellation_requested",
    Cancelled => "cancelled"
});

wire_enum!(SkipReason {
    DestinationRejected => "destination_rejected",
    InvalidSource => "invalid_source"
});

wire_enum!(ScheduleStatus {
    Active => "active",
    Paused => "paused"
});

wire_enum!(ScheduleRunOutcome {
    Enqueued => "enqueued",
    SkippedUsageLimit => "skipped_usage_limit"
});

#[derive(Debug, Deserialize)]
pub struct RequestSummary {
    pub id: String,
    pub replayed_from_request_id: Option<String>,
    pub schedule_id: Option<String>,
    pub url: String,
    pub method: RequestMethod,
    pub queue: String,
    pub status: RequestStatus,
    #[serde(default, with = "time::serde::rfc3339::option")]
    pub scheduled_at: Option<OffsetDateTime>,
    #[serde(with = "time::serde::rfc3339")]
    pub created_at: OffsetDateTime,
    #[serde(default, with = "time::serde::rfc3339::option")]
    pub started_at: Option<OffsetDateTime>,
    #[serde(default, with = "time::serde::rfc3339::option")]
    pub completed_at: Option<OffsetDateTime>,
}

#[derive(Debug, Deserialize)]
pub struct RequestListPage {
    #[serde(deserialize_with = "crate::client::objects")]
    pub items: Vec<RequestSummary>,
    pub next_cursor: Option<String>,
    pub history_retention_days: u32,
    #[serde(with = "time::serde::rfc3339")]
    pub history_cutoff_at: OffsetDateTime,
    pub has_hidden_history: bool,
}

#[derive(Debug, Deserialize)]
pub struct RequestDetail {
    #[serde(flatten)]
    pub summary: RequestSummary,
    pub max_attempts: u32,
    pub max_wait_seconds: u32,
    pub timeout_seconds: u32,
    pub metadata: BTreeMap<String, String>,
    pub content_type: Option<String>,
    pub headers: BTreeMap<String, String>,
    #[serde(with = "time::serde::rfc3339")]
    pub updated_at: OffsetDateTime,
    #[serde(default, with = "time::serde::rfc3339::option")]
    pub cancelled_at: Option<OffsetDateTime>,
    #[serde(deserialize_with = "crate::client::objects")]
    pub attempts: Vec<RequestAttempt>,
}

#[derive(Debug, Deserialize)]
pub struct RequestAttempt {
    pub attempt_number: u32,
    pub status: AttemptStatus,
    pub response_status_code: Option<u16>,
    pub error_message: Option<String>,
    pub duration_ms: u64,
    #[serde(with = "time::serde::rfc3339")]
    pub started_at: OffsetDateTime,
    #[serde(with = "time::serde::rfc3339")]
    pub completed_at: OffsetDateTime,
    #[serde(default, deserialize_with = "crate::client::optional_object")]
    pub retry: Option<RetryDecision>,
}

#[derive(Debug, Deserialize)]
pub struct RetryDecision {
    pub reason: RetryReason,
    pub retry_after_raw: Option<String>,
    pub retry_after_truncated: bool,
    pub retry_after_escaped: bool,
    pub retry_after_status: Option<RetryAfterStatus>,
    pub retry_after_delay_ms: Option<u64>,
    pub backoff_delay_ms: u64,
    pub selected_delay_ms: u64,
    pub delay_source: DelaySource,
    #[serde(with = "time::serde::rfc3339")]
    pub next_attempt_at: OffsetDateTime,
}

#[derive(Debug, Deserialize)]
pub struct RequestCancellation {
    pub id: String,
    pub status: CancellationStatus,
}
#[derive(Debug, Deserialize)]
pub struct ReplayedRequest {
    pub source_request_id: String,
    pub request_id: String,
}
#[derive(Debug, Deserialize)]
pub struct SkippedReplay {
    pub source_request_id: String,
    pub reason: SkipReason,
    pub message: String,
}
#[derive(Debug, Default, Deserialize)]
pub struct FailedRequestReplay {
    #[serde(deserialize_with = "crate::client::objects")]
    pub replayed: Vec<ReplayedRequest>,
    #[serde(deserialize_with = "crate::client::objects")]
    pub skipped: Vec<SkippedReplay>,
    pub stopped_by_plan_limit: bool,
    pub has_more: bool,
    pub next_cursor: Option<String>,
}
