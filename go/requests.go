package stormedo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"time"
)

const (
	maxBatchRequests     = 100
	maxDeliveryDelay     = 30 * 24 * time.Hour
	maxDeliveryTimeout   = 5 * time.Minute
	minRetryMaxWait      = time.Hour
	maxRetryMaxWait      = 24 * time.Hour
	maxReplayFailedLimit = 100
	maxDeliveryAttempts  = 20
)

// SendOptions configures [Client.Send]. Zero values mean unset and leave the
// API default in place.
type SendOptions struct {
	// Method is the destination HTTP method. The API default is POST.
	Method RequestMethod
	// Headers are forwarded to the destination.
	Headers map[string]string
	// Body is encoded as JSON once, before the first attempt. nil omits the
	// body; use json.RawMessage("null") to send a JSON null.
	Body any
	// Metadata is stored with the request and not forwarded.
	Metadata map[string]string
	// Delay postpones delivery, from 1 second to 30 days in whole seconds.
	// It cannot be combined with DeliverAt.
	Delay time.Duration
	// DeliverAt is the delivery time, within 30 days of now.
	DeliverAt time.Time
	// Timeout is the destination timeout, from 1 second to 5 minutes in
	// whole seconds.
	Timeout time.Duration
	// MaxAttempts is the total number of delivery attempts, including the
	// first, from 1 to 20.
	MaxAttempts int
	// MaxWait caps the wait between retries, from 1 hour to 1 day in whole
	// seconds.
	MaxWait time.Duration
	// Queue names the queue that orders delivery.
	Queue string
	// IdempotencyKey deduplicates the submission. A random key is generated
	// when empty, and reused by the automatic network retry.
	IdempotencyKey string
}

// SendRawOptions configures [Client.SendRaw]. Zero values mean unset.
type SendRawOptions struct {
	Method RequestMethod
	// Headers are forwarded to the destination. Each is sent to Stormedo
	// with an X-Forward- prefix, so they never replace the Stormedo token.
	Headers map[string]string
	// ContentType is forwarded as the body's Content-Type.
	ContentType    string
	Delay          time.Duration
	DeliverAt      time.Time
	Timeout        time.Duration
	MaxAttempts    int
	MaxWait        time.Duration
	Queue          string
	IdempotencyKey string
}

// BatchRequest is one item of [Client.SendBatch]. Fields have the same
// meaning and limits as in [SendOptions].
type BatchRequest struct {
	URL         string
	Method      RequestMethod
	Headers     map[string]string
	Body        any
	Metadata    map[string]string
	Delay       time.Duration
	DeliverAt   time.Time
	Timeout     time.Duration
	MaxAttempts int
	MaxWait     time.Duration
	Queue       string
	// IdempotencyKey deduplicates this item. Keys must be unique within a
	// batch. Unlike the batch key, none is generated when empty.
	IdempotencyKey string
}

// SendBatchOptions configures [Client.SendBatch].
type SendBatchOptions struct {
	// IdempotencyKey deduplicates the whole batch. A random key is generated
	// when empty.
	IdempotencyKey string
}

// ListRequestsOptions filters [Client.ListRequests]. Zero values mean unset.
type ListRequestsOptions struct {
	Status RequestStatus
	// Search matches a fragment of the destination URL.
	Search string
	Method RequestMethod
	Source RequestSource
	// From is the inclusive creation time lower bound.
	From time.Time
	// To is the exclusive creation time upper bound.
	To time.Time
	// Cursor is the NextCursor of the preceding page.
	Cursor string
	Limit  int
}

// ReplayRequestOptions configures [Client.ReplayRequest].
type ReplayRequestOptions struct {
	// IdempotencyKey deduplicates the replay. A random key is generated when
	// empty.
	IdempotencyKey string
}

// ReplayFailedRequestsOptions filters failed requests to replay. It takes
// the [ListRequestsOptions] filters except Status. Zero values mean unset.
type ReplayFailedRequestsOptions struct {
	Search string
	Method RequestMethod
	Source RequestSource
	From   time.Time
	To     time.Time
	Cursor string
	// Limit is the number of failed requests to read per call, from 1 to
	// 100.
	Limit int
}

type retryPayload struct {
	MaxAttempts int    `json:"max_attempts,omitempty"`
	Backoff     string `json:"backoff,omitempty"`
	MaxWait     string `json:"max_wait,omitempty"`
}

type deliveryPayload struct {
	URL            string            `json:"url"`
	Method         RequestMethod     `json:"method,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	Body           json.RawMessage   `json:"body,omitempty"`
	Delay          string            `json:"delay,omitempty"`
	DeliverAt      string            `json:"deliver_at,omitempty"`
	Timeout        string            `json:"timeout,omitempty"`
	Retry          *retryPayload     `json:"retry,omitempty"`
	Queue          string            `json:"queue,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	IdempotencyKey string            `json:"idempotency_key,omitempty"`
}

type deliveryTiming struct {
	delay, deliverAt, timeout, maxWait string
}

func validateDeliveryTiming(delay time.Duration, deliverAt time.Time, timeout time.Duration, maxAttempts int, maxWait time.Duration) (deliveryTiming, error) {
	var timing deliveryTiming
	var err error
	if delay != 0 && !deliverAt.IsZero() {
		return timing, invalidInput("Delay and DeliverAt cannot be used together")
	}
	if delay != 0 {
		if timing.delay, err = durationSeconds(delay, "Delay", time.Second, maxDeliveryDelay); err != nil {
			return timing, err
		}
	}
	if !deliverAt.IsZero() {
		if timing.deliverAt, err = deliveryTimestamp(deliverAt); err != nil {
			return timing, err
		}
	}
	if timeout != 0 {
		if timing.timeout, err = durationSeconds(timeout, "Timeout", time.Second, maxDeliveryTimeout); err != nil {
			return timing, err
		}
	}
	if err := validateMaxAttempts(maxAttempts); err != nil {
		return timing, err
	}
	if maxWait != 0 {
		if timing.maxWait, err = durationSeconds(maxWait, "MaxWait", minRetryMaxWait, maxRetryMaxWait); err != nil {
			return timing, err
		}
	}
	return timing, nil
}

func durationSeconds(value time.Duration, name string, minimum, maximum time.Duration) (string, error) {
	if value%time.Second != 0 {
		return "", invalidInput("%s must use whole seconds", name)
	}
	if value < minimum || value > maximum {
		return "", invalidInput("%s must be between %d and %d seconds", name, int64(minimum/time.Second), int64(maximum/time.Second))
	}
	return strconv.FormatInt(int64(value/time.Second), 10) + "s", nil
}

func deliveryTimestamp(value time.Time) (string, error) {
	distance := time.Until(value)
	if distance < -maxDeliveryDelay || distance > maxDeliveryDelay {
		return "", invalidInput("DeliverAt must be within 30 days of the current time")
	}
	return value.UTC().Format(time.RFC3339Nano), nil
}

func validateMaxAttempts(maxAttempts int) error {
	if maxAttempts != 0 && (maxAttempts < 1 || maxAttempts > maxDeliveryAttempts) {
		return invalidInput("MaxAttempts must be between 1 and %d", maxDeliveryAttempts)
	}
	return nil
}

func buildDeliveryPayload(item BatchRequest) (deliveryPayload, error) {
	timing, err := validateDeliveryTiming(item.Delay, item.DeliverAt, item.Timeout, item.MaxAttempts, item.MaxWait)
	if err != nil {
		return deliveryPayload{}, err
	}
	payload := deliveryPayload{
		URL:            item.URL,
		Method:         item.Method,
		Headers:        item.Headers,
		Delay:          timing.delay,
		DeliverAt:      timing.deliverAt,
		Timeout:        timing.timeout,
		Queue:          item.Queue,
		Metadata:       item.Metadata,
		IdempotencyKey: item.IdempotencyKey,
	}
	if !isNilBody(item.Body) {
		if payload.Body, err = json.Marshal(item.Body); err != nil {
			return deliveryPayload{}, invalidInput("Body must be JSON serializable: %v", err)
		}
	}
	if item.MaxAttempts != 0 || timing.maxWait != "" {
		payload.Retry = &retryPayload{MaxAttempts: item.MaxAttempts, Backoff: "exponential", MaxWait: timing.maxWait}
	}
	return payload, nil
}

// Send submits a request with a JSON body to be delivered to url.
func (c *Client) Send(ctx context.Context, url string, opts SendOptions) (*EnqueuedRequest, error) {
	payload, err := buildDeliveryPayload(BatchRequest{
		URL:         url,
		Method:      opts.Method,
		Headers:     opts.Headers,
		Body:        opts.Body,
		Metadata:    opts.Metadata,
		Delay:       opts.Delay,
		DeliverAt:   opts.DeliverAt,
		Timeout:     opts.Timeout,
		MaxAttempts: opts.MaxAttempts,
		MaxWait:     opts.MaxWait,
		Queue:       opts.Queue,
	})
	if err != nil {
		return nil, err
	}
	req, err := jsonRequest(http.MethodPost, "requests", payload, idempotencyKey(opts.IdempotencyKey))
	if err != nil {
		return nil, err
	}
	return call(c, ctx, req, parseEnqueued)
}

// SendRaw submits a request whose body is forwarded to url byte for byte.
func (c *Client) SendRaw(ctx context.Context, url string, body []byte, opts SendRawOptions) (*EnqueuedRequest, error) {
	timing, err := validateDeliveryTiming(opts.Delay, opts.DeliverAt, opts.Timeout, opts.MaxAttempts, opts.MaxWait)
	if err != nil {
		return nil, err
	}
	query := map[string]string{
		"url":        url,
		"method":     string(opts.Method),
		"delay":      timing.delay,
		"deliver_at": timing.deliverAt,
		"timeout":    timing.timeout,
		"max_wait":   timing.maxWait,
		"queue":      opts.Queue,
	}
	if opts.MaxAttempts != 0 {
		query["max_attempts"] = strconv.Itoa(opts.MaxAttempts)
	}
	header := http.Header{}
	header.Set("Idempotency-Key", idempotencyKey(opts.IdempotencyKey))
	if opts.ContentType != "" {
		header.Set("Content-Type", opts.ContentType)
	}
	for name, value := range opts.Headers {
		header.Set("X-Forward-"+name, value)
	}
	if body == nil {
		body = []byte{}
	}
	req := apiRequest{
		method: http.MethodPost,
		path:   "send",
		query:  queryValues(query),
		header: header,
		body:   body,
		retry:  true,
	}
	return call(c, ctx, req, parseEnqueued)
}

// SendBatch submits 1 to 100 JSON requests in one call. The result holds one
// enqueued request per item, in order.
func (c *Client) SendBatch(ctx context.Context, requests []BatchRequest, opts SendBatchOptions) ([]EnqueuedRequest, error) {
	if len(requests) < 1 || len(requests) > maxBatchRequests {
		return nil, invalidInput("a batch must contain between 1 and %d requests", maxBatchRequests)
	}
	seen := make(map[string]bool, len(requests))
	items := make([]deliveryPayload, 0, len(requests))
	for _, request := range requests {
		if request.IdempotencyKey != "" {
			if !validIdempotencyKey(request.IdempotencyKey) {
				return nil, invalidInput("expected a nonblank item idempotency key of at most 255 bytes without control characters")
			}
			if seen[request.IdempotencyKey] {
				return nil, invalidInput("per-item idempotency keys must be unique within a batch")
			}
			seen[request.IdempotencyKey] = true
		}
		item, err := buildDeliveryPayload(request)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	payload := struct {
		Requests []deliveryPayload `json:"requests"`
	}{items}
	req, err := jsonRequest(http.MethodPost, "requests/batch", payload, idempotencyKey(opts.IdempotencyKey))
	if err != nil {
		return nil, err
	}
	return call(c, ctx, req, func(r *reader, raw json.RawMessage) []EnqueuedRequest {
		data := r.object(raw, "data")
		results := objects(r, data.get("requests"), "data.requests", readEnqueued)
		if len(results) != len(items) {
			r.fail("data.requests", "expected one result per submitted request")
		}
		return results
	})
}

// ListRequests returns one page of request history, newest first.
func (c *Client) ListRequests(ctx context.Context, opts ListRequestsOptions) (*RequestListPage, error) {
	query := map[string]string{
		"status": string(opts.Status),
		"search": opts.Search,
		"method": string(opts.Method),
		"source": string(opts.Source),
		"from":   formatTime(opts.From),
		"to":     formatTime(opts.To),
		"cursor": opts.Cursor,
	}
	if opts.Limit != 0 {
		query["limit"] = strconv.Itoa(opts.Limit)
	}
	req := apiRequest{method: http.MethodGet, path: "requests", query: queryValues(query), retry: true}
	return call(c, ctx, req, parseRequestListPage)
}

// GetRequest returns a request with its settings and attempts.
func (c *Client) GetRequest(ctx context.Context, requestID string) (*RequestDetail, error) {
	path, err := resourcePath("requests/%s", requestID)
	if err != nil {
		return nil, err
	}
	return call(c, ctx, apiRequest{method: http.MethodGet, path: path, retry: true}, parseRequestDetail)
}

// ListRequestAttempts returns the delivery attempts of a request.
func (c *Client) ListRequestAttempts(ctx context.Context, requestID string) ([]RequestAttempt, error) {
	path, err := resourcePath("requests/%s/attempts", requestID)
	if err != nil {
		return nil, err
	}
	return call(c, ctx, apiRequest{method: http.MethodGet, path: path, retry: true}, func(r *reader, raw json.RawMessage) []RequestAttempt {
		return objects(r, raw, "data", readAttempt)
	})
}

// CancelRequest cancels a request that has not been delivered yet.
func (c *Client) CancelRequest(ctx context.Context, requestID string) (*RequestCancellation, error) {
	path, err := resourcePath("requests/%s/cancel", requestID)
	if err != nil {
		return nil, err
	}
	return call(c, ctx, apiRequest{method: http.MethodPost, path: path, retry: true}, func(r *reader, raw json.RawMessage) *RequestCancellation {
		data := r.object(raw, "data")
		return &RequestCancellation{ID: data.str("id"), Status: CancellationStatus(data.str("status"))}
	})
}

// ReplayRequest enqueues a new copy of a request.
func (c *Client) ReplayRequest(ctx context.Context, requestID string, opts ReplayRequestOptions) (*EnqueuedRequest, error) {
	path, err := resourcePath("requests/%s/replay", requestID)
	if err != nil {
		return nil, err
	}
	header := http.Header{}
	header.Set("Idempotency-Key", idempotencyKey(opts.IdempotencyKey))
	return call(c, ctx, apiRequest{method: http.MethodPost, path: path, header: header, retry: true}, parseEnqueued)
}

// ReplayFailedRequests replays up to Limit failed requests that match the
// filters in one call. Pass the result's NextCursor as Cursor to continue.
func (c *Client) ReplayFailedRequests(ctx context.Context, opts ReplayFailedRequestsOptions) (*FailedRequestReplay, error) {
	return c.replayFailedRequests(ctx, opts, false)
}

// replayFailedRequests with requireCursor rejects a page that has more
// results but no cursor, which would otherwise restart the pass.
func (c *Client) replayFailedRequests(ctx context.Context, opts ReplayFailedRequestsOptions, requireCursor bool) (*FailedRequestReplay, error) {
	if opts.Limit != 0 && (opts.Limit < 1 || opts.Limit > maxReplayFailedLimit) {
		return nil, invalidInput("Limit must be between 1 and %d", maxReplayFailedLimit)
	}
	payload := struct {
		Search string        `json:"search,omitempty"`
		Method RequestMethod `json:"method,omitempty"`
		Source RequestSource `json:"source,omitempty"`
		From   string        `json:"from,omitempty"`
		To     string        `json:"to,omitempty"`
		Cursor string        `json:"cursor,omitempty"`
		Limit  int           `json:"limit,omitempty"`
	}{opts.Search, opts.Method, opts.Source, formatTime(opts.From), formatTime(opts.To), opts.Cursor, opts.Limit}
	req, err := jsonRequest(http.MethodPost, "requests/replay", payload, "")
	if err != nil {
		return nil, err
	}
	req.retry = false
	if !requireCursor {
		return call(c, ctx, req, parseFailedRequestReplay)
	}
	return call(c, ctx, req, func(r *reader, raw json.RawMessage) *FailedRequestReplay {
		page := parseFailedRequestReplay(r, raw)
		if page.HasMore && !page.StoppedByPlanLimit && (page.NextCursor == nil || *page.NextCursor == "") {
			r.fail("data.next_cursor", "expected a cursor while has_more is true")
		}
		return page
	})
}

// ReplayAllFailedRequests calls [Client.ReplayFailedRequests] and follows
// NextCursor until no failed requests remain or the plan limit stops the
// pass, then returns one combined result. A plan limit error after the first
// call returns the progress so far with StoppedByPlanLimit set instead of an
// error.
func (c *Client) ReplayAllFailedRequests(ctx context.Context, opts ReplayFailedRequestsOptions) (*FailedRequestReplay, error) {
	combined := &FailedRequestReplay{Replayed: []ReplayedRequest{}, Skipped: []SkippedReplay{}}
	firstCall := true
	for {
		page, err := c.replayFailedRequests(ctx, opts, true)
		if err != nil {
			var apiErr *Error
			if !firstCall && errors.As(err, &apiErr) && apiErr.Status == http.StatusTooManyRequests && apiErr.Code == codePlanLimitExceeded {
				cursor := opts.Cursor
				combined.StoppedByPlanLimit = true
				combined.HasMore = true
				combined.NextCursor = &cursor
				return combined, nil
			}
			return nil, err
		}
		firstCall = false
		combined.Replayed = append(combined.Replayed, page.Replayed...)
		combined.Skipped = append(combined.Skipped, page.Skipped...)
		if page.StoppedByPlanLimit || !page.HasMore {
			combined.StoppedByPlanLimit = page.StoppedByPlanLimit
			combined.HasMore = page.HasMore
			combined.NextCursor = page.NextCursor
			return combined, nil
		}
		opts.Cursor = *page.NextCursor
	}
}

// isNilBody reports whether a body is nil, including a nil map, slice or
// pointer stored in the interface, so only json.RawMessage("null") sends null.
func isNilBody(body any) bool {
	if body == nil {
		return true
	}
	value := reflect.ValueOf(body)
	switch value.Kind() {
	case reflect.Map, reflect.Slice, reflect.Pointer, reflect.Interface:
		return value.IsNil()
	}
	return false
}

func queryValues(values map[string]string) url.Values {
	query := url.Values{}
	for name, value := range values {
		if value != "" {
			query.Set(name, value)
		}
	}
	return query
}

func formatTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func parseEnqueued(r *reader, raw json.RawMessage) *EnqueuedRequest {
	request := readEnqueued(r.object(raw, "data"))
	return &request
}

func readEnqueued(o object) EnqueuedRequest {
	return EnqueuedRequest{
		ID:                    o.str("id"),
		ProjectID:             o.str("project_id"),
		ReplayedFromRequestID: o.optStr("replayed_from_request_id"),
		Status:                RequestStatus(o.str("status")),
		ScheduledAt:           o.optTime("scheduled_at"),
		CreatedAt:             o.time("created_at"),
	}
}

func readRequestSummary(o object) RequestSummary {
	return RequestSummary{
		ID:                    o.str("id"),
		ReplayedFromRequestID: o.optStr("replayed_from_request_id"),
		ScheduleID:            o.optStr("schedule_id"),
		URL:                   o.str("url"),
		Method:                RequestMethod(o.str("method")),
		Queue:                 o.str("queue"),
		Status:                RequestStatus(o.str("status")),
		ScheduledAt:           o.optTime("scheduled_at"),
		CreatedAt:             o.time("created_at"),
		StartedAt:             o.optTime("started_at"),
		CompletedAt:           o.optTime("completed_at"),
	}
}

func parseRequestListPage(r *reader, raw json.RawMessage) *RequestListPage {
	data := r.object(raw, "data")
	return &RequestListPage{
		Items:                objects(r, data.get("items"), "data.items", readRequestSummary),
		NextCursor:           data.optStr("next_cursor"),
		HistoryRetentionDays: data.integer("history_retention_days"),
		HistoryCutoffAt:      data.time("history_cutoff_at"),
		HasHiddenHistory:     data.boolean("has_hidden_history"),
	}
}

func parseRequestDetail(r *reader, raw json.RawMessage) *RequestDetail {
	data := r.object(raw, "data")
	return &RequestDetail{
		RequestSummary: readRequestSummary(data),
		MaxAttempts:    data.integer("max_attempts"),
		MaxWaitSeconds: data.integer("max_wait_seconds"),
		TimeoutSeconds: data.integer("timeout_seconds"),
		Metadata:       data.strings("metadata"),
		ContentType:    data.optStr("content_type"),
		Headers:        data.strings("headers"),
		UpdatedAt:      data.time("updated_at"),
		CancelledAt:    data.optTime("cancelled_at"),
		Attempts:       objects(r, data.get("attempts"), "data.attempts", readAttempt),
	}
}

func readAttempt(o object) RequestAttempt {
	attempt := RequestAttempt{
		AttemptNumber:      o.integer("attempt_number"),
		Status:             AttemptStatus(o.str("status")),
		ResponseStatusCode: o.optInt("response_status_code"),
		ErrorMessage:       o.optStr("error_message"),
		DurationMs:         o.integer("duration_ms"),
		StartedAt:          o.time("started_at"),
		CompletedAt:        o.time("completed_at"),
	}
	if o.present("retry") {
		retry := readRetryDecision(o.r.object(o.get("retry"), o.key("retry")))
		attempt.Retry = &retry
	}
	return attempt
}

func readRetryDecision(o object) RequestRetryDecision {
	return RequestRetryDecision{
		Reason:              RetryReason(o.str("reason")),
		RetryAfterRaw:       o.optStr("retry_after_raw"),
		RetryAfterTruncated: o.boolean("retry_after_truncated"),
		RetryAfterEscaped:   o.boolean("retry_after_escaped"),
		RetryAfterStatus:    optEnum[RetryAfterStatus](o.optStr("retry_after_status")),
		RetryAfterDelayMs:   o.optInt("retry_after_delay_ms"),
		BackoffDelayMs:      o.integer("backoff_delay_ms"),
		SelectedDelayMs:     o.integer("selected_delay_ms"),
		DelaySource:         DelaySource(o.str("delay_source")),
		NextAttemptAt:       o.time("next_attempt_at"),
	}
}

func parseFailedRequestReplay(r *reader, raw json.RawMessage) *FailedRequestReplay {
	data := r.object(raw, "data")
	result := &FailedRequestReplay{
		Replayed: objects(r, data.get("replayed"), "data.replayed", func(o object) ReplayedRequest {
			return ReplayedRequest{SourceRequestID: o.str("source_request_id"), RequestID: o.str("request_id")}
		}),
		Skipped: objects(r, data.get("skipped"), "data.skipped", func(o object) SkippedReplay {
			return SkippedReplay{
				SourceRequestID: o.str("source_request_id"),
				Reason:          SkipReason(o.str("reason")),
				Message:         o.str("message"),
			}
		}),
		StoppedByPlanLimit: data.boolean("stopped_by_plan_limit"),
		HasMore:            data.boolean("has_more"),
		NextCursor:         data.optStr("next_cursor"),
	}
	return result
}
