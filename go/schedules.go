package stormedo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxScheduleInterval = 43_200 * time.Minute

// ScheduleStatus is the state of a schedule. Responses may hold values not
// listed here.
type ScheduleStatus string

const (
	ScheduleStatusActive ScheduleStatus = "active"
	ScheduleStatusPaused ScheduleStatus = "paused"
)

// ScheduleRunOutcome is the result of a schedule's last run. Responses may
// hold values not listed here.
type ScheduleRunOutcome string

const (
	ScheduleRunEnqueued          ScheduleRunOutcome = "enqueued"
	ScheduleRunSkippedUsageLimit ScheduleRunOutcome = "skipped_usage_limit"
)

// Schedule timing types in [ScheduleTimingDefinition]. Responses may hold
// types not listed here.
const (
	TimingTypeCron     = "cron"
	TimingTypeInterval = "interval"
)

// ScheduleTiming is when a schedule runs. Create one with [CronTiming] or
// [IntervalTiming]; it is validated when the schedule is created or updated.
type ScheduleTiming interface {
	timingPayload(requireFutureStart bool) (any, error)
}

type cronTiming struct {
	expression string
	timezone   string
}

type intervalTiming struct {
	every    time.Duration
	startsAt time.Time
}

// CronTiming runs a schedule on a five-field cron expression in an IANA
// timezone such as "UTC" or "Europe/Berlin".
func CronTiming(expression, timezone string) ScheduleTiming {
	return cronTiming{expression: expression, timezone: timezone}
}

// IntervalTiming runs a schedule every interval, from 1 minute to 30 days in
// whole minutes. startsAt is the first run; the zero time lets the API choose.
// On create it must be in the future.
func IntervalTiming(every time.Duration, startsAt time.Time) ScheduleTiming {
	return intervalTiming{every: every, startsAt: startsAt}
}

func (t cronTiming) timingPayload(bool) (any, error) {
	expression := strings.TrimSpace(t.expression)
	if expression == "" || len(expression) > 255 || len(strings.Fields(expression)) != 5 {
		return nil, invalidInput("cron expression must be a five-field expression")
	}
	timezone := strings.TrimSpace(t.timezone)
	if timezone == "" || len(timezone) > 64 {
		return nil, invalidInput("cron timezone must contain between 1 and 64 bytes")
	}
	return struct {
		Type       string `json:"type"`
		Expression string `json:"expression"`
		Timezone   string `json:"timezone"`
	}{TimingTypeCron, t.expression, t.timezone}, nil
}

func (t intervalTiming) timingPayload(requireFutureStart bool) (any, error) {
	if t.every%time.Minute != 0 || t.every < time.Minute || t.every > maxScheduleInterval {
		return nil, invalidInput("schedule interval must be a whole number of minutes between 1 and 43200")
	}
	if requireFutureStart && !t.startsAt.IsZero() && !t.startsAt.After(time.Now()) {
		return nil, invalidInput("schedule start time must be in the future")
	}
	return struct {
		Type         string `json:"type"`
		EverySeconds int64  `json:"every_seconds"`
		StartsAt     string `json:"starts_at,omitempty"`
	}{TimingTypeInterval, int64(t.every / time.Second), formatTime(t.startsAt)}, nil
}

// ScheduleRequest is the request a schedule sends on every run. Fields have
// the same meaning and limits as in [SendOptions]. URL must be an absolute
// HTTP or HTTPS URL.
type ScheduleRequest struct {
	URL         string
	Method      RequestMethod
	Body        any
	Headers     map[string]string
	Timeout     time.Duration
	MaxAttempts int
	MaxWait     time.Duration
}

// CreateScheduleInput is a new schedule: its name, timing, and the request it
// sends. Zero values mean unset.
type CreateScheduleInput struct {
	// Name is 1 to 120 bytes after trimming surrounding whitespace.
	Name        string
	Timing      ScheduleTiming
	URL         string
	Method      RequestMethod
	Body        any
	Headers     map[string]string
	Timeout     time.Duration
	MaxAttempts int
	MaxWait     time.Duration
}

// CreateScheduleOptions configures [Client.CreateSchedule].
type CreateScheduleOptions struct {
	// IdempotencyKey deduplicates the creation. A random key is generated
	// when empty.
	IdempotencyKey string
}

// UpdateScheduleInput changes a schedule. Empty Name, nil Timing and nil
// Request leave that part unchanged; at least one must be set. Request
// replaces the whole request definition.
type UpdateScheduleInput struct {
	Name    string
	Timing  ScheduleTiming
	Request *ScheduleRequest
}

// ScheduleTimingDefinition is a schedule's timing as returned by the API.
// Expression and Timezone are set for cron timing, EverySeconds and StartsAt
// for interval timing. For a Type this SDK does not know, only Type is set.
type ScheduleTimingDefinition struct {
	Type         string
	Expression   string
	Timezone     string
	EverySeconds int
	StartsAt     time.Time
}

// ScheduleSummary is a schedule with its request settings.
type ScheduleSummary struct {
	ID             string
	Name           string
	Timing         ScheduleTimingDefinition
	Status         ScheduleStatus
	URL            string
	Method         RequestMethod
	MaxAttempts    int
	MaxWaitSeconds int
	TimeoutSeconds int
	NextRunAt      *time.Time
	LastRunAt      *time.Time
	LastRunOutcome *ScheduleRunOutcome
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// ScheduleRequestDefinition is the request a schedule sends.
type ScheduleRequestDefinition struct {
	URL    string
	Method RequestMethod
	// Body is the raw JSON body, which is "null" when the request has none.
	Body           json.RawMessage
	Headers        map[string]string
	MaxAttempts    int
	MaxWaitSeconds int
	TimeoutSeconds int
}

// ScheduleDetail is a schedule with its full request definition.
type ScheduleDetail struct {
	ID             string
	Name           string
	Timing         ScheduleTimingDefinition
	Status         ScheduleStatus
	Request        ScheduleRequestDefinition
	NextRunAt      *time.Time
	LastRunAt      *time.Time
	LastRunOutcome *ScheduleRunOutcome
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

type schedulePayload struct {
	Name    string                 `json:"name,omitempty"`
	Timing  any                    `json:"timing,omitempty"`
	Request *scheduleRequestFields `json:"request,omitempty"`
}

type scheduleRequestFields struct {
	URL     string            `json:"url"`
	Method  RequestMethod     `json:"method,omitempty"`
	Body    json.RawMessage   `json:"body,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Timeout string            `json:"timeout,omitempty"`
	Retry   *retryPayload     `json:"retry,omitempty"`
}

func validateScheduleName(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || len(trimmed) > 120 {
		return invalidInput("schedule name must contain between 1 and 120 bytes")
	}
	return nil
}

func validateTiming(timing ScheduleTiming, requireFutureStart bool) (any, error) {
	if timing == nil {
		return nil, invalidInput("schedule timing must use CronTiming or IntervalTiming")
	}
	return timing.timingPayload(requireFutureStart)
}

func buildScheduleRequest(request ScheduleRequest) (*scheduleRequestFields, error) {
	parsed, err := url.Parse(request.URL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, invalidInput("schedule URL must be an absolute HTTP or HTTPS URL")
	}
	timing, err := validateDeliveryTiming(0, time.Time{}, request.Timeout, request.MaxAttempts, request.MaxWait)
	if err != nil {
		return nil, err
	}
	fields := &scheduleRequestFields{
		URL:     request.URL,
		Method:  request.Method,
		Headers: request.Headers,
		Timeout: timing.timeout,
	}
	if !isNilBody(request.Body) {
		if fields.Body, err = json.Marshal(request.Body); err != nil {
			return nil, invalidInput("Body must be JSON serializable: %v", err)
		}
	}
	if request.MaxAttempts != 0 || timing.maxWait != "" {
		fields.Retry = &retryPayload{MaxAttempts: request.MaxAttempts, MaxWait: timing.maxWait}
	}
	return fields, nil
}

// CreateSchedule creates a schedule that sends the request on its timing.
func (c *Client) CreateSchedule(ctx context.Context, input CreateScheduleInput, opts CreateScheduleOptions) (*ScheduleSummary, error) {
	if err := validateScheduleName(input.Name); err != nil {
		return nil, err
	}
	timing, err := validateTiming(input.Timing, true)
	if err != nil {
		return nil, err
	}
	request, err := buildScheduleRequest(ScheduleRequest{
		URL:         input.URL,
		Method:      input.Method,
		Body:        input.Body,
		Headers:     input.Headers,
		Timeout:     input.Timeout,
		MaxAttempts: input.MaxAttempts,
		MaxWait:     input.MaxWait,
	})
	if err != nil {
		return nil, err
	}
	payload := schedulePayload{Name: input.Name, Timing: timing, Request: request}
	req, err := jsonRequest(http.MethodPost, "schedules", payload, idempotencyKey(opts.IdempotencyKey))
	if err != nil {
		return nil, err
	}
	return call(c, ctx, req, parseScheduleSummary)
}

// ListSchedules returns every schedule of the project.
func (c *Client) ListSchedules(ctx context.Context) ([]ScheduleSummary, error) {
	req := apiRequest{method: http.MethodGet, path: "schedules", retry: true}
	return call(c, ctx, req, func(r *reader, raw json.RawMessage) []ScheduleSummary {
		return objects(r, raw, "data", readScheduleSummary)
	})
}

// GetSchedule returns a schedule with its full request definition.
func (c *Client) GetSchedule(ctx context.Context, scheduleID string) (*ScheduleDetail, error) {
	path, err := resourcePath("schedules/%s", scheduleID)
	if err != nil {
		return nil, err
	}
	return call(c, ctx, apiRequest{method: http.MethodGet, path: path, retry: true}, parseScheduleDetail)
}

// UpdateSchedule changes a schedule's name, timing, or request. It is not
// retried after a network failure, since the outcome of a partial update is
// unknown.
func (c *Client) UpdateSchedule(ctx context.Context, scheduleID string, input UpdateScheduleInput) (*ScheduleSummary, error) {
	path, err := resourcePath("schedules/%s", scheduleID)
	if err != nil {
		return nil, err
	}
	if input.Name == "" && input.Timing == nil && input.Request == nil {
		return nil, invalidInput("at least one schedule field must be provided")
	}
	var payload schedulePayload
	if input.Name != "" {
		if err := validateScheduleName(input.Name); err != nil {
			return nil, err
		}
		payload.Name = input.Name
	}
	if input.Timing != nil {
		if payload.Timing, err = validateTiming(input.Timing, false); err != nil {
			return nil, err
		}
	}
	if input.Request != nil {
		if payload.Request, err = buildScheduleRequest(*input.Request); err != nil {
			return nil, err
		}
	}
	req, err := jsonRequest(http.MethodPatch, path, payload, "")
	if err != nil {
		return nil, err
	}
	req.retry = false
	return call(c, ctx, req, parseScheduleSummary)
}

// PauseSchedule stops a schedule from running until it is resumed.
func (c *Client) PauseSchedule(ctx context.Context, scheduleID string) (*ScheduleSummary, error) {
	return c.scheduleAction(ctx, scheduleID, "pause")
}

// ResumeSchedule restarts a paused schedule.
func (c *Client) ResumeSchedule(ctx context.Context, scheduleID string) (*ScheduleSummary, error) {
	return c.scheduleAction(ctx, scheduleID, "resume")
}

func (c *Client) scheduleAction(ctx context.Context, scheduleID, action string) (*ScheduleSummary, error) {
	path, err := resourcePath("schedules/%s/"+action, scheduleID)
	if err != nil {
		return nil, err
	}
	return call(c, ctx, apiRequest{method: http.MethodPost, path: path, retry: true}, parseScheduleSummary)
}

// DeleteSchedule deletes a schedule. It is not retried after a network
// failure.
func (c *Client) DeleteSchedule(ctx context.Context, scheduleID string) error {
	path, err := resourcePath("schedules/%s", scheduleID)
	if err != nil {
		return err
	}
	response, err := c.execute(ctx, apiRequest{method: http.MethodDelete, path: path})
	if err != nil {
		return err
	}
	if response.status == http.StatusNoContent {
		return nil
	}
	_, requestID, err := parseEnvelope(response)
	if err != nil {
		return err
	}
	return &Error{
		Code:      CodeInvalidResponse,
		Status:    response.status,
		RequestID: requestID,
		Message:   "Stormedo returned an unexpected API response.",
	}
}

func readScheduleTiming(o object) ScheduleTimingDefinition {
	timing := ScheduleTimingDefinition{Type: o.str("type")}
	switch timing.Type {
	case TimingTypeCron:
		timing.Expression = o.str("expression")
		timing.Timezone = o.str("timezone")
	case TimingTypeInterval:
		timing.EverySeconds = o.integer("every_seconds")
		timing.StartsAt = o.time("starts_at")
	}
	return timing
}

func readScheduleSummary(o object) ScheduleSummary {
	return ScheduleSummary{
		ID:             o.str("id"),
		Name:           o.str("name"),
		Timing:         readScheduleTiming(o.r.object(o.get("timing"), o.key("timing"))),
		Status:         ScheduleStatus(o.str("status")),
		URL:            o.str("url"),
		Method:         RequestMethod(o.str("method")),
		MaxAttempts:    o.integer("max_attempts"),
		MaxWaitSeconds: o.integer("max_wait_seconds"),
		TimeoutSeconds: o.integer("timeout_seconds"),
		NextRunAt:      o.optTime("next_run_at"),
		LastRunAt:      o.optTime("last_run_at"),
		LastRunOutcome: optEnum[ScheduleRunOutcome](o.optStr("last_run_outcome")),
		CreatedAt:      o.time("created_at"),
		UpdatedAt:      o.time("updated_at"),
	}
}

func parseScheduleSummary(r *reader, raw json.RawMessage) *ScheduleSummary {
	schedule := readScheduleSummary(r.object(raw, "data"))
	return &schedule
}

func parseScheduleDetail(r *reader, raw json.RawMessage) *ScheduleDetail {
	data := r.object(raw, "data")
	request := r.object(data.get("request"), "data.request")
	return &ScheduleDetail{
		ID:     data.str("id"),
		Name:   data.str("name"),
		Timing: readScheduleTiming(r.object(data.get("timing"), "data.timing")),
		Status: ScheduleStatus(data.str("status")),
		Request: ScheduleRequestDefinition{
			URL:            request.str("url"),
			Method:         RequestMethod(request.str("method")),
			Body:           append(json.RawMessage(nil), request.get("body")...),
			Headers:        request.strings("headers"),
			MaxAttempts:    request.integer("max_attempts"),
			MaxWaitSeconds: request.integer("max_wait_seconds"),
			TimeoutSeconds: request.integer("timeout_seconds"),
		},
		NextRunAt:      data.optTime("next_run_at"),
		LastRunAt:      data.optTime("last_run_at"),
		LastRunOutcome: optEnum[ScheduleRunOutcome](data.optStr("last_run_outcome")),
		CreatedAt:      data.time("created_at"),
		UpdatedAt:      data.time("updated_at"),
	}
}
