package stormedo_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	stormedo "github.com/stormedo/sdk/go"
)

const scheduleJSON = `{"id":"sch_123","name":"sync-inventory","timing":{"type":"interval","every_seconds":5400,"starts_at":"2026-08-22T11:00:00Z"},
	"status":"active","url":"https://example.com/inventory/sync","method":"PUT","max_attempts":4,"max_wait_seconds":43200,"timeout_seconds":120,
	"next_run_at":"2026-08-22T11:00:00Z","last_run_at":null,"last_run_outcome":null,"created_at":"2026-08-22T10:00:00Z","updated_at":"2026-08-22T10:00:00Z"}`

func sameJSON(t *testing.T, got, want string) {
	t.Helper()
	var a, b any
	if err := json.Unmarshal([]byte(got), &a); err != nil {
		t.Fatalf("invalid JSON %s", got)
	}
	_ = json.Unmarshal([]byte(want), &b)
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	if string(x) != string(y) {
		t.Fatalf("body\n%s\nwant\n%s", x, y)
	}
}

func TestCreatesAnIntervalScheduleFromNativeInputs(t *testing.T) {
	client, s := newServer(t, respond(http.StatusCreated, envelope(scheduleJSON)))
	startsAt := time.Now().Add(time.Minute).Truncate(time.Second)
	schedule, err := client.CreateSchedule(context.Background(), stormedo.CreateScheduleInput{
		Name:        "sync-inventory",
		Timing:      stormedo.IntervalTiming(90*time.Minute, startsAt),
		URL:         "https://example.com/inventory/sync",
		Method:      stormedo.MethodPut,
		Body:        map[string]bool{"fullSync": true},
		Timeout:     2 * time.Minute,
		MaxAttempts: 4,
		MaxWait:     12 * time.Hour,
	}, stormedo.CreateScheduleOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := s.call(0)
	sameJSON(t, got.body, `{"name":"sync-inventory",
		"timing":{"type":"interval","every_seconds":5400,"starts_at":"`+startsAt.UTC().Format(time.RFC3339)+`"},
		"request":{"url":"https://example.com/inventory/sync","method":"PUT","body":{"fullSync":true},"timeout":"120s",
			"retry":{"max_attempts":4,"max_wait":"43200s"}}}`)
	if got.path != "/v1/schedules" || got.header.Get("Idempotency-Key") == "" {
		t.Fatalf("unexpected request %+v", got)
	}
	if schedule.Timing.EverySeconds != 5400 || schedule.MaxWaitSeconds != 43200 || schedule.Method != "PUT" || schedule.LastRunOutcome != nil {
		t.Fatalf("got %+v", schedule)
	}
}

func TestUpdatesAScheduleWithoutRetrying(t *testing.T) {
	client, s := newServer(t, respond(http.StatusOK, envelope(scheduleJSON)))
	_, err := client.UpdateSchedule(context.Background(), "sch_123", stormedo.UpdateScheduleInput{
		Timing: stormedo.CronTiming("0 * * * *", "UTC"),
		Request: &stormedo.ScheduleRequest{
			URL:     "https://example.com/cache",
			Method:  stormedo.MethodDelete,
			Timeout: 45 * time.Second,
			MaxWait: time.Hour,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := s.call(0)
	sameJSON(t, got.body, `{"timing":{"type":"cron","expression":"0 * * * *","timezone":"UTC"},
		"request":{"url":"https://example.com/cache","method":"DELETE","timeout":"45s","retry":{"max_wait":"3600s"}}}`)
	if got.method != http.MethodPatch || got.path != "/v1/schedules/sch_123" || got.header.Get("Idempotency-Key") != "" {
		t.Fatalf("unexpected request %+v", got)
	}

	for name, call := range map[string]func(*stormedo.Client) error{
		"update": func(c *stormedo.Client) error {
			_, err := c.UpdateSchedule(context.Background(), "sch_123", stormedo.UpdateScheduleInput{Name: "renamed"})
			return err
		},
		"delete": func(c *stormedo.Client) error { return c.DeleteSchedule(context.Background(), "sch_123") },
	} {
		client, s := newServer(t, func(w http.ResponseWriter, _ *http.Request, _ int) { cutConnection(w) })
		if err := call(client); asError(t, err).Code != stormedo.CodeNetworkError || s.count() != 1 {
			t.Fatalf("%s: got %v after %d calls", name, err, s.count())
		}
	}
}

func TestDeleteScheduleAcceptsOnlyAnEmptyResponse(t *testing.T) {
	client, s := newServer(t, func(w http.ResponseWriter, _ *http.Request, _ int) { w.WriteHeader(http.StatusNoContent) })
	if err := client.DeleteSchedule(context.Background(), "sch_123"); err != nil || s.call(0).method != http.MethodDelete {
		t.Fatalf("got %v", err)
	}

	client, _ = newServer(t, respond(http.StatusOK, envelope(`{"deleted":true}`)))
	if apiErr := asError(t, client.DeleteSchedule(context.Background(), "sch_123")); apiErr.Code != stormedo.CodeInvalidResponse || apiErr.RequestID != "api_test" {
		t.Fatalf("got %+v", apiErr)
	}

	client, _ = newServer(t, respond(http.StatusNotFound, `{"success":false,"data":null,"error":{"code":"not_found","message":"Schedule not found."},"request_id":"api_test"}`))
	if apiErr := asError(t, client.DeleteSchedule(context.Background(), "sch_123")); apiErr.Code != "not_found" || apiErr.Status != 404 {
		t.Fatalf("got %+v", apiErr)
	}
}

func TestParsesAScheduleWithAnUnknownTimingType(t *testing.T) {
	detail := `{"id":"sch_123","name":"launch","timing":{"type":"once","run_at":"2026-09-13T00:00:00Z"},"status":"archived",
		"request":{"url":"https://example.com/launch","method":"GET","body":null,"headers":{},"max_attempts":7,"max_wait_seconds":86400,"timeout_seconds":50},
		"next_run_at":"2026-09-13T00:00:00Z","last_run_at":null,"last_run_outcome":"skipped_for_maintenance",
		"created_at":"2026-08-22T10:00:00Z","updated_at":"2026-08-22T10:00:00Z"}`
	client, _ := newServer(t, respond(http.StatusOK, envelope(detail)))
	schedule, err := client.GetSchedule(context.Background(), "sch_123")
	if err != nil {
		t.Fatal(err)
	}
	if schedule.Timing != (stormedo.ScheduleTimingDefinition{Type: "once"}) || schedule.Status != "archived" ||
		*schedule.LastRunOutcome != "skipped_for_maintenance" || string(schedule.Request.Body) != "null" ||
		schedule.Request.MaxAttempts != 7 || schedule.Request.MaxWaitSeconds != 86400 {
		t.Fatalf("got %+v", schedule)
	}

	for _, bad := range []string{
		strings.Replace(detail, `"body":null,`, ``, 1),
		strings.Replace(detail, `"type":"once"`, `"type":7`, 1),
		strings.Replace(detail, `{"type":"once","run_at":"2026-09-13T00:00:00Z"}`, `{"type":"cron","expression":"0 * * * *"}`, 1),
	} {
		client, _ := newServer(t, respond(http.StatusOK, envelope(bad)))
		_, err := client.GetSchedule(context.Background(), "sch_123")
		if asError(t, err).Code != stormedo.CodeInvalidResponse {
			t.Fatalf("got %v for %s", err, bad)
		}
	}
}

func TestRejectsInvalidSchedulesBeforeAnyRequest(t *testing.T) {
	client, s := newServer(t, respond(http.StatusOK, envelope(scheduleJSON)))
	ctx := context.Background()
	create := func(input stormedo.CreateScheduleInput) error {
		if input.Name == "" {
			input.Name = "nightly"
		}
		if input.URL == "" {
			input.URL = "https://example.com/hook"
		}
		_, err := client.CreateSchedule(ctx, input, stormedo.CreateScheduleOptions{})
		return err
	}
	update := func(input stormedo.UpdateScheduleInput) error {
		_, err := client.UpdateSchedule(ctx, "sch_123", input)
		return err
	}
	cron := stormedo.CronTiming("0 0 * * *", "UTC")
	cases := map[string]error{
		"no timing":           create(stormedo.CreateScheduleInput{}),
		"blank name":          create(stormedo.CreateScheduleInput{Name: "   ", Timing: cron}),
		"name of 121 bytes":   create(stormedo.CreateScheduleInput{Name: strings.Repeat("é", 60) + "a", Timing: cron}),
		"four cron fields":    create(stormedo.CreateScheduleInput{Timing: stormedo.CronTiming("0 * * *", "UTC")}),
		"long cron":           create(stormedo.CreateScheduleInput{Timing: stormedo.CronTiming("0 0 * * "+strings.Repeat("1", 250), "UTC")}),
		"empty timezone":      create(stormedo.CreateScheduleInput{Timing: stormedo.CronTiming("0 0 * * *", " ")}),
		"long timezone":       create(stormedo.CreateScheduleInput{Timing: stormedo.CronTiming("0 0 * * *", strings.Repeat("a", 65))}),
		"zero interval":       create(stormedo.CreateScheduleInput{Timing: stormedo.IntervalTiming(0, time.Time{})}),
		"interval seconds":    create(stormedo.CreateScheduleInput{Timing: stormedo.IntervalTiming(90*time.Second, time.Time{})}),
		"interval over limit": create(stormedo.CreateScheduleInput{Timing: stormedo.IntervalTiming(43_201*time.Minute, time.Time{})}),
		"past start":          create(stormedo.CreateScheduleInput{Timing: stormedo.IntervalTiming(time.Hour, time.Now().Add(-time.Minute))}),
		"relative URL":        create(stormedo.CreateScheduleInput{Timing: cron, URL: "/hook"}),
		"ftp URL":             create(stormedo.CreateScheduleInput{Timing: cron, URL: "ftp://example.com/hook"}),
		"timeout 6 minutes":   create(stormedo.CreateScheduleInput{Timing: cron, Timeout: 6 * time.Minute}),
		"max wait 3599s":      create(stormedo.CreateScheduleInput{Timing: cron, MaxWait: 3599 * time.Second}),
		"max attempts 21":     create(stormedo.CreateScheduleInput{Timing: cron, MaxAttempts: 21}),
		"empty update":        update(stormedo.UpdateScheduleInput{}),
		"update blank name":   update(stormedo.UpdateScheduleInput{Name: " "}),
		"update bad timeout":  update(stormedo.UpdateScheduleInput{Request: &stormedo.ScheduleRequest{URL: "https://example.com/hook", Timeout: time.Millisecond}}),
		"empty schedule ID":   client.DeleteSchedule(ctx, ""),
	}
	for name, err := range cases {
		if !errors.Is(err, stormedo.ErrInvalidInput) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if s.count() != 0 {
		t.Fatalf("invalid input sent %d requests", s.count())
	}

	for name, err := range map[string]error{
		"interval at limit":    create(stormedo.CreateScheduleInput{Timing: stormedo.IntervalTiming(43_200*time.Minute, time.Time{})}),
		"name of 120 bytes":    create(stormedo.CreateScheduleInput{Name: strings.Repeat("é", 60), Timing: cron}),
		"past start on update": update(stormedo.UpdateScheduleInput{Timing: stormedo.IntervalTiming(time.Minute, time.Now().Add(-time.Hour))}),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
