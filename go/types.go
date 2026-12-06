package stormedo

import "time"

// RequestMethod is an HTTP method. Responses may hold methods not listed here.
type RequestMethod string

const (
	MethodGet    RequestMethod = "GET"
	MethodPost   RequestMethod = "POST"
	MethodPut    RequestMethod = "PUT"
	MethodPatch  RequestMethod = "PATCH"
	MethodDelete RequestMethod = "DELETE"
)

// RequestStatus is the state of a request. Responses may hold values not
// listed here.
type RequestStatus string

const (
	RequestStatusScheduled  RequestStatus = "scheduled"
	RequestStatusQueued     RequestStatus = "queued"
	RequestStatusDelivering RequestStatus = "delivering"
	RequestStatusSucceeded  RequestStatus = "succeeded"
	RequestStatusFailed     RequestStatus = "failed"
	RequestStatusCancelled  RequestStatus = "cancelled"
)

// RequestSource is how a request was created.
type RequestSource string

const (
	RequestSourceAPI       RequestSource = "api"
	RequestSourceRecurring RequestSource = "recurring"
	RequestSourceReplay    RequestSource = "replay"
)

// AttemptStatus is the outcome of one delivery attempt. Responses may hold
// values not listed here.
type AttemptStatus string

const (
	AttemptStatusSucceeded AttemptStatus = "succeeded"
	AttemptStatusFailed    AttemptStatus = "failed"
)

// RetryReason is why an attempt is retried. Responses may hold values not
// listed here.
type RetryReason string

const (
	RetryReasonNetworkError RetryReason = "network_error"
	RetryReasonTimeout      RetryReason = "timeout"
	RetryReasonHTTP408      RetryReason = "http_408"
	RetryReasonHTTP429      RetryReason = "http_429"
	RetryReasonHTTP5xx      RetryReason = "http_5xx"
)

// RetryAfterStatus is how the destination's Retry-After header was handled.
// Responses may hold values not listed here.
type RetryAfterStatus string

const (
	RetryAfterValid   RetryAfterStatus = "valid"
	RetryAfterInvalid RetryAfterStatus = "invalid"
	RetryAfterCapped  RetryAfterStatus = "capped"
)

// DelaySource is what chose the delay before the next attempt. Responses may
// hold values not listed here.
type DelaySource string

const (
	DelaySourceExponentialBackoff DelaySource = "exponential_backoff"
	DelaySourceRetryAfter         DelaySource = "retry_after"
)

// CancellationStatus is the result of a cancel call. Responses may hold
// values not listed here.
type CancellationStatus string

const (
	CancellationRequested CancellationStatus = "cancellation_requested"
	CancellationCancelled CancellationStatus = "cancelled"
)

// SkipReason is why a failed request was not replayed. Responses may hold
// values not listed here.
type SkipReason string

const (
	SkipReasonDestinationRejected SkipReason = "destination_rejected"
	SkipReasonInvalidSource       SkipReason = "invalid_source"
)

// EnqueuedRequest is a request accepted by Stormedo.
type EnqueuedRequest struct {
	ID                    string
	ProjectID             string
	ReplayedFromRequestID *string
	Status                RequestStatus
	ScheduledAt           *time.Time
	CreatedAt             time.Time
}

// RequestSummary is one request in a list page.
type RequestSummary struct {
	ID                    string
	ReplayedFromRequestID *string
	ScheduleID            *string
	URL                   string
	Method                RequestMethod
	Queue                 string
	Status                RequestStatus
	ScheduledAt           *time.Time
	CreatedAt             time.Time
	StartedAt             *time.Time
	CompletedAt           *time.Time
}

// RequestListPage is one page of request history.
type RequestListPage struct {
	Items []RequestSummary
	// NextCursor is passed as Cursor to read the next page, or nil on the
	// last page.
	NextCursor           *string
	HistoryRetentionDays int
	HistoryCutoffAt      time.Time
	HasHiddenHistory     bool
}

// RequestDetail is a request with its delivery settings and attempts.
type RequestDetail struct {
	RequestSummary
	MaxAttempts    int
	MaxWaitSeconds int
	TimeoutSeconds int
	Metadata       map[string]string
	ContentType    *string
	Headers        map[string]string
	UpdatedAt      time.Time
	CancelledAt    *time.Time
	Attempts       []RequestAttempt
}

// RequestAttempt is one delivery attempt.
type RequestAttempt struct {
	AttemptNumber      int
	Status             AttemptStatus
	ResponseStatusCode *int
	ErrorMessage       *string
	DurationMs         int
	StartedAt          time.Time
	CompletedAt        time.Time
	// Retry is set when the attempt is followed by a retry.
	Retry *RequestRetryDecision
}

// RequestRetryDecision explains when and why an attempt is retried.
type RequestRetryDecision struct {
	Reason              RetryReason
	RetryAfterRaw       *string
	RetryAfterTruncated bool
	RetryAfterEscaped   bool
	RetryAfterStatus    *RetryAfterStatus
	RetryAfterDelayMs   *int
	BackoffDelayMs      int
	SelectedDelayMs     int
	DelaySource         DelaySource
	NextAttemptAt       time.Time
}

// RequestCancellation is the result of cancelling a request.
type RequestCancellation struct {
	ID     string
	Status CancellationStatus
}

// FailedRequestReplay is the result of replaying failed requests.
type FailedRequestReplay struct {
	Replayed []ReplayedRequest
	Skipped  []SkippedReplay
	// StoppedByPlanLimit is true when the plan's request allowance stopped
	// the replay. HasMore is then true as well.
	StoppedByPlanLimit bool
	HasMore            bool
	// NextCursor is passed as Cursor to continue the same pass, or nil when
	// nothing remains.
	NextCursor *string
}

// ReplayedRequest pairs a failed request with its new replay.
type ReplayedRequest struct {
	SourceRequestID string
	RequestID       string
}

// SkippedReplay is a failed request that was not replayed.
type SkippedReplay struct {
	SourceRequestID string
	Reason          SkipReason
	Message         string
}
