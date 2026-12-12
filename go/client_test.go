package stormedo_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	stormedo "github.com/stormedo/sdk/go"
)

const enqueuedJSON = `{"id":"req_test","project_id":"prj_test","replayed_from_request_id":null,"status":"queued","scheduled_at":null,"created_at":"2026-09-13T00:00:00Z"}`

func envelope(data string) string {
	return `{"success":true,"data":` + data + `,"error":null,"request_id":"api_test"}`
}

type recorded struct {
	method string
	path   string
	query  string
	header http.Header
	body   string
}

type stub struct {
	mu    sync.Mutex
	calls []recorded
}

func (s *stub) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func (s *stub) call(i int) recorded {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[i]
}

// newServer starts a server whose handler receives the zero-based call number.
func newServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, n int)) (*stormedo.Client, *stub) {
	t.Helper()
	s := &stub{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		n := len(s.calls)
		s.calls = append(s.calls, recorded{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Clone(), string(body)})
		s.mu.Unlock()
		handler(w, r, n)
	}))
	t.Cleanup(server.Close)
	client, err := stormedo.New("sm_key_test_secret", stormedo.WithBaseURL(server.URL+"/v1"))
	if err != nil {
		t.Fatal(err)
	}
	return client, s
}

func respond(status int, body string) func(http.ResponseWriter, *http.Request, int) {
	return func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// cutConnection sends response headers and a partial body, then drops the
// connection, so the client fails while reading the body.
func cutConnection(w http.ResponseWriter) {
	w.Header().Set("Content-Length", "100")
	w.WriteHeader(http.StatusAccepted)
	_, _ = io.WriteString(w, `{"success":`)
	w.(http.Flusher).Flush()
	conn, _, err := http.NewResponseController(w).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

func asError(t *testing.T, err error) *stormedo.Error {
	t.Helper()
	var apiErr *stormedo.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("error %v is not a *stormedo.Error", err)
	}
	return apiErr
}

func TestRetriesTruncatedResponseWithSameBodyAndKey(t *testing.T) {
	client, s := newServer(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if n == 0 {
			cutConnection(w)
			return
		}
		respond(http.StatusAccepted, envelope(enqueuedJSON))(w, r, n)
	})
	result, err := client.Send(context.Background(), "https://receiver.example/hook", stormedo.SendOptions{
		Body: map[string]string{"event": "created"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.ID != "req_test" || s.count() != 2 {
		t.Fatalf("got %+v after %d calls", result, s.count())
	}
	first, second := s.call(0), s.call(1)
	key := first.header.Get("Idempotency-Key")
	if key == "" || second.header.Get("Idempotency-Key") != key || second.body != first.body {
		t.Fatalf("retry changed the submission: %q %q / %q %q", key, second.header.Get("Idempotency-Key"), first.body, second.body)
	}
	if first.header.Get("Authorization") != "Bearer sm_key_test_secret" || first.path != "/v1/requests" {
		t.Fatalf("unexpected request %+v", first)
	}
}

func TestGeneratesDifferentKeysForSeparateSends(t *testing.T) {
	client, s := newServer(t, respond(http.StatusAccepted, envelope(enqueuedJSON)))
	for range 2 {
		if _, err := client.Send(context.Background(), "https://receiver.example/hook", stormedo.SendOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if s.call(0).header.Get("Idempotency-Key") == s.call(1).header.Get("Idempotency-Key") {
		t.Fatal("separate sends reused an idempotency key")
	}
}

func TestReportsExhaustedTransportFailuresAsNetworkErrors(t *testing.T) {
	client, s := newServer(t, func(w http.ResponseWriter, _ *http.Request, _ int) { cutConnection(w) })
	_, err := client.Send(context.Background(), "https://receiver.example/hook", stormedo.SendOptions{})
	apiErr := asError(t, err)
	if apiErr.Code != stormedo.CodeNetworkError || apiErr.Status != 0 || s.count() != 2 {
		t.Fatalf("got %v after %d calls", err, s.count())
	}
	if errors.Unwrap(err) == nil {
		t.Fatal("network error does not wrap the transport error")
	}
}

func TestDoesNotRetryCancellation(t *testing.T) {
	headersSent := make(chan struct{}, 1)
	release := make(chan struct{})
	client, s := newServer(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, "{")
		w.(http.Flusher).Flush()
		headersSent <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	defer close(release)

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := client.Send(cancelled, "https://receiver.example/hook", stormedo.SendOptions{})
	if asError(t, err).Code != stormedo.CodeRequestAborted || !errors.Is(err, context.Canceled) || s.count() != 0 {
		t.Fatalf("got %v after %d calls", err, s.count())
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-headersSent
		cancel()
	}()
	_, err = client.Send(ctx, "https://receiver.example/hook", stormedo.SendOptions{})
	if asError(t, err).Code != stormedo.CodeRequestAborted || s.count() != 1 {
		t.Fatalf("got %v after %d calls", err, s.count())
	}

	deadline, cancelDeadline := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelDeadline()
	_, err = client.Send(deadline, "https://receiver.example/hook", stormedo.SendOptions{})
	if asError(t, err).Code != stormedo.CodeRequestAborted || !errors.Is(err, context.DeadlineExceeded) || s.count() != 2 {
		t.Fatalf("got %v after %d calls", err, s.count())
	}
}

func TestPreservesStructuredAPIFailuresWithoutRetrying(t *testing.T) {
	client, s := newServer(t, respond(http.StatusUnprocessableEntity,
		`{"success":false,"data":null,"error":{"code":"validation_error","message":"Please check your input.","details":{"url":["URL is invalid"]}},"meta":null,"request_id":"server-request-id"}`))
	_, err := client.Send(context.Background(), "not-a-url", stormedo.SendOptions{})
	apiErr := asError(t, err)
	if apiErr.Code != "validation_error" || apiErr.Status != 422 || apiErr.RequestID != "server-request-id" || apiErr.Message != "Please check your input." {
		t.Fatalf("got %+v", apiErr)
	}
	var details map[string][]string
	if json.Unmarshal(apiErr.Details, &details) != nil || details["url"][0] != "URL is invalid" {
		t.Fatalf("details %s", apiErr.Details)
	}
	if s.count() != 1 {
		t.Fatalf("an HTTP failure was retried: %d calls", s.count())
	}

	client, _ = newServer(t, respond(http.StatusBadGateway, `{"success":false,"data":null,"error":null,"request_id":""}`))
	_, err = client.GetRequest(context.Background(), "req_test")
	if apiErr := asError(t, err); apiErr.Code != stormedo.CodeHTTPError || apiErr.Status != 502 {
		t.Fatalf("got %+v", apiErr)
	}
}

func TestDoesNotFollowRedirects(t *testing.T) {
	client, s := newServer(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	})
	_, err := client.GetRequest(context.Background(), "req_test")
	if apiErr := asError(t, err); apiErr.Code != stormedo.CodeInvalidResponse || apiErr.Status != http.StatusFound || s.count() != 1 {
		t.Fatalf("got %v after %d calls", err, s.count())
	}
}

func TestRejectsMalformedResponsesWithContext(t *testing.T) {
	ctx := context.Background()
	send := func(c *stormedo.Client) error {
		_, err := c.Send(ctx, "https://receiver.example/hook", stormedo.SendOptions{})
		return err
	}
	cases := []struct {
		name string
		data string
		call func(*stormedo.Client) error
	}{
		{"empty object", `{}`, send},
		{"wrong id type", strings.Replace(enqueuedJSON, `"req_test"`, `7`, 1), send},
		{"null required string", strings.Replace(enqueuedJSON, `"req_test"`, `null`, 1), send},
		{"bad timestamp", strings.Replace(enqueuedJSON, `"2026-09-13T00:00:00Z"`, `"yesterday"`, 1), send},
		{"null data", `null`, send},
		{"items not array", `{"items":{}}`, func(c *stormedo.Client) error {
			_, err := c.ListRequests(ctx, stormedo.ListRequestsOptions{})
			return err
		}},
		{"retry is an array", `[{"attempt_number":1,"retry":[]}]`, func(c *stormedo.Client) error {
			_, err := c.ListRequestAttempts(ctx, "req_test")
			return err
		}},
		{"null batch item", `{"requests":[null]}`, func(c *stormedo.Client) error {
			_, err := c.SendBatch(ctx, []stormedo.BatchRequest{{URL: "https://receiver.example/hook"}}, stormedo.SendBatchOptions{})
			return err
		}},
		{"null metadata value", strings.Replace(detailJSON, `"metadata":{}`, `"metadata":{"tenant":null}`, 1), func(c *stormedo.Client) error {
			_, err := c.GetRequest(ctx, "req_test")
			return err
		}},
		{"replay page with more but no cursor", replayPage([]string{"req_1"}, true, ""), func(c *stormedo.Client) error {
			_, err := c.ReplayAllFailedRequests(ctx, stormedo.ReplayFailedRequestsOptions{})
			return err
		}},
		{"boolean status", `{"id":"req_test","status":true}`, func(c *stormedo.Client) error {
			_, err := c.CancelRequest(ctx, "req_test")
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, s := newServer(t, respond(http.StatusAccepted, envelope(tc.data)))
			apiErr := asError(t, tc.call(client))
			if apiErr.Code != stormedo.CodeInvalidResponse || apiErr.Status != 202 || apiErr.RequestID != "api_test" || s.count() != 1 {
				t.Fatalf("got %+v after %d calls", apiErr, s.count())
			}
		})
	}

	for _, body := range []string{`{`, `[]`, `{"success":true,"data":{},"request_id":"x"}`, `{"success":"yes","data":{},"error":null,"request_id":"x"}`} {
		client, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
			w.Header().Set("X-Request-Id", "header_id")
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, body)
		})
		apiErr := asError(t, send(client))
		if apiErr.Code != stormedo.CodeInvalidResponse || apiErr.RequestID != "header_id" {
			t.Fatalf("body %s: got %+v", body, apiErr)
		}
	}
}

const detailJSON = `{
	"id":"req_test","replayed_from_request_id":null,"schedule_id":null,
	"url":"https://receiver.example/hook","method":"HEAD","queue":"default","status":"expired",
	"scheduled_at":null,"created_at":"2026-09-13T00:00:00Z","started_at":null,"completed_at":"2026-09-13T00:00:01.5Z",
	"max_attempts":3,"max_wait_seconds":3600,"timeout_seconds":50,"metadata":{},"content_type":null,"headers":{},
	"updated_at":"2026-09-13T00:00:00Z","cancelled_at":null,"future_field":true,
	"attempts":[{"attempt_number":1,"status":"skipped","response_status_code":null,"error_message":null,"duration_ms":0,
		"started_at":"2026-09-13T00:00:00Z","completed_at":"2026-09-13T00:00:00Z",
		"retry":{"reason":"dns_failure","retry_after_raw":null,"retry_after_truncated":false,"retry_after_escaped":false,
			"retry_after_status":"ignored","retry_after_delay_ms":null,"backoff_delay_ms":1000,"selected_delay_ms":1000,
			"delay_source":"rate_limit","next_attempt_at":"2026-09-13T00:00:11Z"}}]
}`

func TestPreservesUnknownEnumValuesButRejectsWrongTypes(t *testing.T) {
	client, _ := newServer(t, respond(http.StatusOK, envelope(detailJSON)))
	detail, err := client.GetRequest(context.Background(), "req_test")
	if err != nil {
		t.Fatal(err)
	}
	retry := detail.Attempts[0].Retry
	if detail.Status != "expired" || detail.Method != "HEAD" || detail.Attempts[0].Status != "skipped" ||
		retry.Reason != "dns_failure" || *retry.RetryAfterStatus != "ignored" || retry.DelaySource != "rate_limit" {
		t.Fatalf("unknown enum values changed: %+v %+v", detail, retry)
	}
	if !detail.CompletedAt.Equal(time.Date(2026, 9, 13, 0, 0, 1, 5e8, time.UTC)) || detail.MaxWaitSeconds != 3600 {
		t.Fatalf("got %+v", detail)
	}

	for _, reason := range []string{`7`, `null`} {
		bad := strings.Replace(detailJSON, `"dns_failure"`, reason, 1)
		client, _ := newServer(t, respond(http.StatusOK, envelope(bad)))
		_, err := client.GetRequest(context.Background(), "req_test")
		if asError(t, err).Code != stormedo.CodeInvalidResponse {
			t.Fatalf("reason %s: got %v", reason, err)
		}
	}
}

func TestSendRawKeepsStormedoCredentialsSeparate(t *testing.T) {
	client, s := newServer(t, respond(http.StatusAccepted, envelope(enqueuedJSON)))
	_, err := client.SendRaw(context.Background(), "https://example.com/events", []byte("event=created"), stormedo.SendRawOptions{
		ContentType: "application/x-www-form-urlencoded",
		Headers:     map[string]string{"Authorization": "Bearer destination-token"},
		Delay:       5 * time.Minute,
		Timeout:     30 * time.Second,
		MaxAttempts: 3,
		MaxWait:     24 * time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := s.call(0)
	if got.path != "/v1/send" || got.body != "event=created" ||
		got.header.Get("Authorization") != "Bearer sm_key_test_secret" ||
		got.header.Get("X-Forward-Authorization") != "Bearer destination-token" ||
		got.header.Get("Content-Type") != "application/x-www-form-urlencoded" ||
		got.header.Get("Idempotency-Key") == "" {
		t.Fatalf("unexpected request %+v", got)
	}
	want := "delay=300s&max_attempts=3&max_wait=86400s&timeout=30s&url=https%3A%2F%2Fexample.com%2Fevents"
	if got.query != want {
		t.Fatalf("query %s, want %s", got.query, want)
	}
}

func TestSerializesBatchTimingAndRetry(t *testing.T) {
	client, s := newServer(t, respond(http.StatusAccepted, envelope(`{"requests":[`+enqueuedJSON+`,`+strings.Replace(enqueuedJSON, "req_test", "req_audit", 1)+`]}`)))
	deliverAt := time.Now().Add(time.Minute).Truncate(time.Millisecond)
	_, err := client.SendBatch(context.Background(), []stormedo.BatchRequest{
		{
			URL:            "https://example.com/orders",
			Body:           map[string]string{"orderId": "ord_123"},
			DeliverAt:      deliverAt,
			Timeout:        30 * time.Second,
			MaxAttempts:    4,
			MaxWait:        6 * time.Hour,
			IdempotencyKey: "order-ord_123",
		},
		{URL: "https://example.com/audit", MaxWait: 2 * time.Hour, Body: json.RawMessage("null")},
	}, stormedo.SendBatchOptions{IdempotencyKey: "daily-orders"})
	if err != nil {
		t.Fatal(err)
	}
	got := s.call(0)
	var body, want any
	_ = json.Unmarshal([]byte(got.body), &body)
	_ = json.Unmarshal([]byte(`{"requests":[
		{"url":"https://example.com/orders","body":{"orderId":"ord_123"},"deliver_at":"`+deliverAt.UTC().Format(time.RFC3339Nano)+`",
		 "timeout":"30s","retry":{"max_attempts":4,"backoff":"exponential","max_wait":"21600s"},"idempotency_key":"order-ord_123"},
		{"url":"https://example.com/audit","body":null,"retry":{"backoff":"exponential","max_wait":"7200s"}}]}`), &want)
	gotJSON, _ := json.Marshal(body)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("body\n%s\nwant\n%s", gotJSON, wantJSON)
	}
	if got.header.Get("Idempotency-Key") != "daily-orders" || got.path != "/v1/requests/batch" {
		t.Fatalf("unexpected request %+v", got)
	}
}

func TestRejectsInvalidInputBeforeAnyRequest(t *testing.T) {
	client, s := newServer(t, respond(http.StatusAccepted, envelope(enqueuedJSON)))
	ctx := context.Background()
	send := func(opts stormedo.SendOptions) error {
		_, err := client.Send(ctx, "https://example.com/hook", opts)
		return err
	}
	raw := func(opts stormedo.SendRawOptions) error {
		_, err := client.SendRaw(ctx, "https://example.com/hook", []byte("ping"), opts)
		return err
	}
	batch := func(items []stormedo.BatchRequest) error {
		_, err := client.SendBatch(ctx, items, stormedo.SendBatchOptions{})
		return err
	}
	tooMany := make([]stormedo.BatchRequest, 101)
	for i := range tooMany {
		tooMany[i].URL = "https://example.com/hook"
	}
	cases := map[string]error{
		"delay below 1s":         send(stormedo.SendOptions{Delay: 500 * time.Millisecond}),
		"delay fraction":         send(stormedo.SendOptions{Delay: 1500 * time.Millisecond}),
		"delay over 30 days":     send(stormedo.SendOptions{Delay: 30*24*time.Hour + time.Second}),
		"negative delay":         send(stormedo.SendOptions{Delay: -time.Second}),
		"delay with deliverAt":   send(stormedo.SendOptions{Delay: time.Minute, DeliverAt: time.Now().Add(time.Hour)}),
		"deliverAt past 30 days": send(stormedo.SendOptions{DeliverAt: time.Now().Add(31 * 24 * time.Hour)}),
		"timeout over 5 minutes": send(stormedo.SendOptions{Timeout: 5*time.Minute + time.Second}),
		"max attempts 21":        send(stormedo.SendOptions{MaxAttempts: 21}),
		"max attempts negative":  send(stormedo.SendOptions{MaxAttempts: -1}),
		"max wait 59 minutes":    send(stormedo.SendOptions{MaxWait: 59 * time.Minute}),
		"raw max wait over 1d":   raw(stormedo.SendRawOptions{MaxWait: 24*time.Hour + time.Second}),
		"unserializable body":    send(stormedo.SendOptions{Body: func() {}}),
		"empty batch":            batch(nil),
		"batch of 101":           batch(tooMany),
		"batch max wait 2 days":  batch([]stormedo.BatchRequest{{URL: "https://example.com/hook", MaxWait: 48 * time.Hour}}),
		"duplicate item keys": batch([]stormedo.BatchRequest{
			{URL: "https://example.com/first", IdempotencyKey: "duplicate"},
			{URL: "https://example.com/second", IdempotencyKey: "duplicate"},
		}),
	}
	cases["forwarded header name with a space"] = raw(stormedo.SendRawOptions{Headers: map[string]string{"Bad Header": "x"}})
	cases["forwarded header value with a newline"] = raw(stormedo.SendRawOptions{Headers: map[string]string{"X-Trace": "a\r\nInjected: 1"}})
	cases["content type with NUL"] = raw(stormedo.SendRawOptions{ContentType: "text/plain\x00"})
	cases["idempotency key with a newline"] = send(stormedo.SendOptions{IdempotencyKey: "key\n"})
	_, cases["replay key with a newline"] = client.ReplayRequest(ctx, "req_test", stormedo.ReplayRequestOptions{IdempotencyKey: "key\r"})
	_, cases["replay limit 101"] = client.ReplayFailedRequests(ctx, stormedo.ReplayFailedRequestsOptions{Limit: 101})
	_, cases["empty request ID"] = client.GetRequest(ctx, "")
	for name, err := range cases {
		if !errors.Is(err, stormedo.ErrInvalidInput) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if s.count() != 0 {
		t.Fatalf("invalid input sent %d requests", s.count())
	}

	for name, err := range map[string]error{
		"delay 30 days":   send(stormedo.SendOptions{Delay: 30 * 24 * time.Hour}),
		"max wait 1 hour": send(stormedo.SendOptions{MaxWait: time.Hour, MaxAttempts: 20, Timeout: 5 * time.Minute}),
		"batch of 100":    batch(tooMany[:100]),
	} {
		if errors.Is(err, stormedo.ErrInvalidInput) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestNewValidatesConfiguration(t *testing.T) {
	cases := map[string]func() (*stormedo.Client, error){
		"empty token":       func() (*stormedo.Client, error) { return stormedo.New(" ") },
		"padded token":      func() (*stormedo.Client, error) { return stormedo.New("token ") },
		"ftp base URL":      func() (*stormedo.Client, error) { return stormedo.New("t", stormedo.WithBaseURL("ftp://api.example")) },
		"relative base URL": func() (*stormedo.Client, error) { return stormedo.New("t", stormedo.WithBaseURL("/api")) },
		"credentials": func() (*stormedo.Client, error) {
			return stormedo.New("t", stormedo.WithBaseURL("https://u:p@api.example"))
		},
		"query": func() (*stormedo.Client, error) {
			return stormedo.New("t", stormedo.WithBaseURL("https://api.example?x=1"))
		},
		"fragment": func() (*stormedo.Client, error) {
			return stormedo.New("t", stormedo.WithBaseURL("https://api.example#x"))
		},
		"token with a newline": func() (*stormedo.Client, error) { return stormedo.New("tok\nen") },
		"nil HTTP client":      func() (*stormedo.Client, error) { return stormedo.New("t", stormedo.WithHTTPClient(nil)) },
	}
	for name, create := range cases {
		if _, err := create(); !errors.Is(err, stormedo.ErrInvalidInput) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func replayPage(ids []string, hasMore bool, cursor string) string {
	replayed := make([]string, len(ids))
	for i, id := range ids {
		replayed[i] = `{"source_request_id":"` + id + `","request_id":"` + id + `_replay"}`
	}
	next := "null"
	if cursor != "" {
		next = `"` + cursor + `"`
	}
	more := "false"
	if hasMore {
		more = "true"
	}
	return `{"replayed":[` + strings.Join(replayed, ",") + `],"skipped":[],"stopped_by_plan_limit":false,"has_more":` + more + `,"next_cursor":` + next + `}`
}

const planLimitError = `{"success":false,"data":null,"error":{"code":"plan_limit_exceeded","message":"Monthly request allowance exceeded.","details":null},"request_id":"api_test"}`

func sources(result *stormedo.FailedRequestReplay) string {
	ids := make([]string, len(result.Replayed))
	for i, pair := range result.Replayed {
		ids[i] = pair.SourceRequestID
	}
	return strings.Join(ids, ",")
}

func TestReplayAllFollowsTheCursor(t *testing.T) {
	pages := []string{replayPage([]string{"req_1"}, true, "cur_2"), replayPage([]string{"req_2"}, true, "cur_3"), replayPage([]string{"req_3"}, false, "")}
	client, s := newServer(t, func(w http.ResponseWriter, r *http.Request, n int) {
		respond(http.StatusOK, envelope(pages[n]))(w, r, n)
	})
	result, err := client.ReplayAllFailedRequests(context.Background(), stormedo.ReplayFailedRequestsOptions{Source: stormedo.RequestSourceAPI})
	if err != nil {
		t.Fatal(err)
	}
	wantBodies := []string{`{"source":"api"}`, `{"source":"api","cursor":"cur_2"}`, `{"source":"api","cursor":"cur_3"}`}
	for i, want := range wantBodies {
		if got := s.call(i); got.body != want || got.path != "/v1/requests/replay" || got.header.Get("Idempotency-Key") != "" {
			t.Fatalf("call %d: %+v", i, got)
		}
	}
	if sources(result) != "req_1,req_2,req_3" || result.HasMore || result.NextCursor != nil || result.StoppedByPlanLimit {
		t.Fatalf("got %+v", result)
	}
}

func TestReplayAllStopsAtThePlanLimit(t *testing.T) {
	limited := strings.Replace(replayPage([]string{"req_2"}, true, "cur_3"), `"stopped_by_plan_limit":false`, `"stopped_by_plan_limit":true`, 1)
	pages := []string{replayPage([]string{"req_1"}, true, "cur_2"), limited}
	client, s := newServer(t, func(w http.ResponseWriter, r *http.Request, n int) {
		respond(http.StatusOK, envelope(pages[n]))(w, r, n)
	})
	result, err := client.ReplayAllFailedRequests(context.Background(), stormedo.ReplayFailedRequestsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if s.count() != 2 || sources(result) != "req_1,req_2" || !result.StoppedByPlanLimit || !result.HasMore || *result.NextCursor != "cur_3" {
		t.Fatalf("got %+v after %d calls", result, s.count())
	}
}

func TestReplayAllKeepsProgressWhenALaterCallHitsThePlanLimit(t *testing.T) {
	client, _ := newServer(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if n == 0 {
			respond(http.StatusOK, envelope(replayPage([]string{"req_1"}, true, "cur_2")))(w, r, n)
			return
		}
		respond(http.StatusTooManyRequests, planLimitError)(w, r, n)
	})
	result, err := client.ReplayAllFailedRequests(context.Background(), stormedo.ReplayFailedRequestsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sources(result) != "req_1" || !result.StoppedByPlanLimit || !result.HasMore || *result.NextCursor != "cur_2" {
		t.Fatalf("got %+v", result)
	}

	client, _ = newServer(t, respond(http.StatusTooManyRequests, planLimitError))
	_, err = client.ReplayAllFailedRequests(context.Background(), stormedo.ReplayFailedRequestsOptions{})
	if asError(t, err).Code != "plan_limit_exceeded" {
		t.Fatalf("first call plan limit: got %v", err)
	}
}

func TestOmitsTypedNilBodies(t *testing.T) {
	client, s := newServer(t, respond(http.StatusAccepted, envelope(enqueuedJSON)))
	var nilMap map[string]any
	var nilPointer *struct{ Event string }
	for _, body := range []any{nilMap, nilPointer, []int(nil)} {
		if _, err := client.Send(context.Background(), "https://example.com/hook", stormedo.SendOptions{Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := client.Send(context.Background(), "https://example.com/hook", stormedo.SendOptions{Body: json.RawMessage("null")}); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if got := s.call(i).body; got != `{"url":"https://example.com/hook"}` {
			t.Fatalf("typed nil %d sent %s", i, got)
		}
	}
	if got := s.call(3).body; got != `{"url":"https://example.com/hook","body":null}` {
		t.Fatalf("explicit null sent %s", got)
	}
}

func TestBulkReplayLostResponse(t *testing.T) {
	c, s := newServer(t, func(w http.ResponseWriter, _ *http.Request, _ int) { cutConnection(w) })
	_, err := c.ReplayFailedRequests(context.Background(), stormedo.ReplayFailedRequestsOptions{Limit: 1})
	if asError(t, err).Code != stormedo.CodeNetworkError || s.count() != 1 {
		t.Fatalf("replay after a lost response: calls=%d err=%v", s.count(), err)
	}
}

func TestSubmissionContract(t *testing.T) {
	ctx := context.Background()
	url := "https://receiver.example/hook"
	client, s := newServer(t, respond(202, envelope(`{"requests":[]}`)))
	for _, key := range []string{" ", "a\tb", strings.Repeat("a", 256)} {
		_, err := client.Send(ctx, url, stormedo.SendOptions{IdempotencyKey: key})
		if !errors.Is(err, stormedo.ErrInvalidInput) || s.count() != 0 {
			t.Fatalf("invalid key reached transport: %v", err)
		}
	}
	_, err := client.SendBatch(ctx, []stormedo.BatchRequest{{URL: url}}, stormedo.SendBatchOptions{})
	if asError(t, err).Code != stormedo.CodeInvalidResponse {
		t.Fatalf("accepted incomplete batch: %v", err)
	}

	client, _ = newServer(t, respond(400, `{"success":false,"data":null,"error":42,"request_id":"trace"}`))
	_, err = client.Send(ctx, url, stormedo.SendOptions{})
	if asError(t, err).RequestID != "trace" {
		t.Fatalf("lost envelope request ID: %v", err)
	}

	client, _ = newServer(t, respond(202, envelope(`{"id":"req","project_id":"prj","status":"queued","created_at":"2026-01-01T00:00:00Z"}`)))
	result, err := client.Send(ctx, url, stormedo.SendOptions{})
	if err != nil || result.ScheduledAt != nil || result.ReplayedFromRequestID != nil {
		t.Fatalf("omitted optional fields: %v", err)
	}
}
