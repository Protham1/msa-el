package handlers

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

	"traceflow/traceflow-api/models"
)

// fakeTrafficCheckout records generator calls and returns a fixed outcome so
// traffic tests never touch the network.
type fakeTrafficCheckout struct {
	mu sync.Mutex

	calls              int
	scenarios          []string
	phases             []string
	result             models.CheckoutResult
	err                error
	delay              time.Duration
	blockUntilCanceled bool
	active             int
	maxActive          int
}

func (f *fakeTrafficCheckout) do(ctx context.Context, scenario, phase string) (models.CheckoutResult, error) {
	f.mu.Lock()
	f.calls++
	f.scenarios = append(f.scenarios, scenario)
	f.phases = append(f.phases, phase)
	result, err, block, delay := f.result, f.err, f.blockUntilCanceled, f.delay
	f.active++
	if f.active > f.maxActive {
		f.maxActive = f.active
	}
	f.mu.Unlock()

	defer func() {
		f.mu.Lock()
		f.active--
		f.mu.Unlock()
	}()

	if block {
		<-ctx.Done()
		return models.CheckoutResult{}, ctx.Err()
	}
	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return models.CheckoutResult{}, ctx.Err()
		}
	}
	return result, err
}

func (f *fakeTrafficCheckout) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeTrafficCheckout) labels() ([]string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.scenarios...), append([]string(nil), f.phases...)
}

func (f *fakeTrafficCheckout) maxConcurrency() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.maxActive
}

func newTrafficHarness(t *testing.T, checkout *fakeTrafficCheckout) (*API, http.Handler) {
	t.Helper()
	api := newTestAPI(t, &fakeTraceSource{}, fakeStatuses{})
	controller := api.trafficController()
	controller.checkout = checkout.do
	// Keep tests fast: the controller still runs one checkout per tick, but a
	// tick is 1 ms instead of 200 ms–5 s.
	controller.tickInterval = func(float64) time.Duration { return time.Millisecond }
	t.Cleanup(api.Close)
	return api, api.Handler(nil)
}

func serveTraffic(t *testing.T, handler http.Handler, method, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(method, "/api/demo/traffic", reader)
	handler.ServeHTTP(recorder, request)
	return recorder
}

func decodeTrafficStatus(t *testing.T, recorder *httptest.ResponseRecorder) models.TrafficStatus {
	t.Helper()
	var status models.TrafficStatus
	if err := json.Unmarshal(recorder.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode traffic status: %v (body %q)", err, recorder.Body.String())
	}
	return status
}

func waitForTraffic(t *testing.T, controller *trafficController, condition func(models.TrafficStatus) bool) models.TrafficStatus {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		status := controller.Snapshot()
		if condition(status) {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for traffic status: %+v", status)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestDefaultTrafficTickInterval(t *testing.T) {
	tests := []struct {
		rate float64
		want time.Duration
	}{
		{rate: 0.2, want: 5 * time.Second},
		{rate: 1, want: time.Second},
		{rate: 2.5, want: 400 * time.Millisecond},
		{rate: 5, want: 200 * time.Millisecond},
	}
	for _, test := range tests {
		if got := defaultTrafficTickInterval(test.rate); got != test.want {
			t.Errorf("defaultTrafficTickInterval(%g) = %s, want %s", test.rate, got, test.want)
		}
	}
}

func TestTrafficStatusDefaultsAndLifecycle(t *testing.T) {
	api, handler := newTrafficHarness(t, &fakeTrafficCheckout{
		result: models.CheckoutResult{Success: true},
	})

	recorder := serveTraffic(t, handler, http.MethodGet, "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("initial status = %d, want %d (body %q)", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	var raw map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode initial status: %v", err)
	}
	if raw["running"] != false {
		t.Errorf("initial running = %v, want false", raw["running"])
	}
	if raw["ratePerSecond"] != float64(defaultTrafficRate) {
		t.Errorf("initial ratePerSecond = %v, want %v", raw["ratePerSecond"], defaultTrafficRate)
	}
	if raw["durationSeconds"] != float64(defaultTrafficDuration) {
		t.Errorf("initial durationSeconds = %v, want %d", raw["durationSeconds"], defaultTrafficDuration)
	}
	for _, key := range []string{"startedAt", "stopsAt", "lastError"} {
		if _, exists := raw[key]; exists {
			t.Errorf("initial status includes %q, want it omitted", key)
		}
	}

	// An empty body uses both defaults.
	recorder = serveTraffic(t, handler, http.MethodPost, "")
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("start status = %d, want %d (body %q)", recorder.Code, http.StatusAccepted, recorder.Body.String())
	}
	started := decodeTrafficStatus(t, recorder)
	if !started.Running {
		t.Error("start snapshot running = false, want true")
	}
	if started.RatePerSecond != defaultTrafficRate || started.DurationSeconds != defaultTrafficDuration {
		t.Errorf("start snapshot = %g/s for %ds, want defaults %g/s for %ds",
			started.RatePerSecond, started.DurationSeconds, defaultTrafficRate, defaultTrafficDuration)
	}
	startedAt, err := time.Parse(time.RFC3339, started.StartedAt)
	if err != nil {
		t.Fatalf("startedAt %q is not RFC3339: %v", started.StartedAt, err)
	}
	stopsAt, err := time.Parse(time.RFC3339, started.StopsAt)
	if err != nil {
		t.Fatalf("stopsAt %q is not RFC3339: %v", started.StopsAt, err)
	}
	if got := stopsAt.Sub(startedAt); got != defaultTrafficDuration*time.Second {
		t.Errorf("run window = %s, want %s", got, defaultTrafficDuration*time.Second)
	}

	recorder = serveTraffic(t, handler, http.MethodGet, "")
	if status := decodeTrafficStatus(t, recorder); !status.Running {
		t.Errorf("running status = %+v, want running true", status)
	}

	waitForTraffic(t, api.trafficController(), func(status models.TrafficStatus) bool {
		return status.Generated >= 1
	})

	recorder = serveTraffic(t, handler, http.MethodDelete, "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("stop status = %d, want %d (body %q)", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	stopped := decodeTrafficStatus(t, recorder)
	if stopped.Running {
		t.Errorf("stop snapshot running = true, want false")
	}
	if stopped.Generated < 1 {
		t.Errorf("generated = %d after waiting for one checkout, want at least 1", stopped.Generated)
	}
	if stopped.Failed != 0 {
		t.Errorf("failed = %d, want 0", stopped.Failed)
	}
	if stopped.LastError != "" {
		t.Errorf("lastError = %q, want empty", stopped.LastError)
	}

	// A second stop is a successful no-op with the same counters.
	recorder = serveTraffic(t, handler, http.MethodDelete, "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("second stop status = %d, want %d", recorder.Code, http.StatusOK)
	}
	if second := decodeTrafficStatus(t, recorder); second.Running || second.Generated != stopped.Generated {
		t.Errorf("second stop = %+v, want a stopped snapshot with generated %d", second, stopped.Generated)
	}

	// A finished run can be started again.
	recorder = serveTraffic(t, handler, http.MethodPost, `{"ratePerSecond":2.5,"durationSeconds":30}`)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("restart status = %d, want %d (body %q)", recorder.Code, http.StatusAccepted, recorder.Body.String())
	}
	restarted := decodeTrafficStatus(t, recorder)
	if !restarted.Running || restarted.RatePerSecond != 2.5 || restarted.DurationSeconds != 30 {
		t.Errorf("restart snapshot = %+v, want the new 2.5/s for 30s run", restarted)
	}
	if restarted.Generated != 0 || restarted.Failed != 0 || restarted.LastError != "" {
		t.Errorf("restart snapshot = %+v, want reset counters", restarted)
	}
	serveTraffic(t, handler, http.MethodDelete, "")
}

func TestTrafficRequestValidation(t *testing.T) {
	tests := []struct {
		name         string
		body         string
		wantStatus   int
		wantError    string
		wantRate     float64
		wantDuration int
	}{
		{name: "empty object", body: `{}`, wantStatus: http.StatusAccepted, wantRate: 1, wantDuration: 60},
		{name: "minimum rate", body: `{"ratePerSecond":0.2}`, wantStatus: http.StatusAccepted, wantRate: 0.2, wantDuration: 60},
		{name: "maximum rate", body: `{"ratePerSecond":5}`, wantStatus: http.StatusAccepted, wantRate: 5, wantDuration: 60},
		{name: "fractional rate", body: `{"ratePerSecond":2.5,"durationSeconds":45}`, wantStatus: http.StatusAccepted, wantRate: 2.5, wantDuration: 45},
		{name: "minimum duration", body: `{"durationSeconds":10}`, wantStatus: http.StatusAccepted, wantRate: 1, wantDuration: 10},
		{name: "maximum duration", body: `{"durationSeconds":900}`, wantStatus: http.StatusAccepted, wantRate: 1, wantDuration: 900},
		{name: "rate below minimum", body: `{"ratePerSecond":0.19}`, wantStatus: http.StatusBadRequest, wantError: "ratePerSecond must be between"},
		{name: "rate above maximum", body: `{"ratePerSecond":5.01}`, wantStatus: http.StatusBadRequest, wantError: "ratePerSecond must be between"},
		{name: "zero rate", body: `{"ratePerSecond":0}`, wantStatus: http.StatusBadRequest, wantError: "ratePerSecond must be between"},
		{name: "duration below minimum", body: `{"durationSeconds":9}`, wantStatus: http.StatusBadRequest, wantError: "durationSeconds must be between"},
		{name: "duration above maximum", body: `{"durationSeconds":901}`, wantStatus: http.StatusBadRequest, wantError: "durationSeconds must be between"},
		{name: "fractional duration", body: `{"durationSeconds":10.5}`, wantStatus: http.StatusBadRequest, wantError: "invalid traffic request"},
		{name: "unknown field", body: `{"rate":1}`, wantStatus: http.StatusBadRequest, wantError: "unknown field"},
		{name: "trailing JSON", body: `{"ratePerSecond":1}{"ratePerSecond":2}`, wantStatus: http.StatusBadRequest, wantError: "one JSON object"},
		{name: "malformed JSON", body: `{`, wantStatus: http.StatusBadRequest, wantError: "invalid traffic request"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			api, handler := newTrafficHarness(t, &fakeTrafficCheckout{
				result: models.CheckoutResult{Success: true},
			})

			recorder := serveTraffic(t, handler, http.MethodPost, test.body)
			if recorder.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d (body %q)", recorder.Code, test.wantStatus, recorder.Body.String())
			}
			if test.wantError != "" && !strings.Contains(recorder.Body.String(), test.wantError) {
				t.Errorf("body = %q, want it to mention %q", recorder.Body.String(), test.wantError)
			}

			if test.wantStatus != http.StatusAccepted {
				if api.trafficController().Snapshot().Running {
					t.Errorf("invalid request left the generator running")
				}
				return
			}

			started := decodeTrafficStatus(t, recorder)
			if started.RatePerSecond != test.wantRate || started.DurationSeconds != test.wantDuration {
				t.Errorf("start snapshot = %g/s for %ds, want %g/s for %ds",
					started.RatePerSecond, started.DurationSeconds, test.wantRate, test.wantDuration)
			}
			serveTraffic(t, handler, http.MethodDelete, "")
		})
	}
}

func TestTrafficDuplicateStartReturnsConflict(t *testing.T) {
	_, handler := newTrafficHarness(t, &fakeTrafficCheckout{
		result: models.CheckoutResult{Success: true},
	})

	first := serveTraffic(t, handler, http.MethodPost, `{"ratePerSecond":1,"durationSeconds":60}`)
	if first.Code != http.StatusAccepted {
		t.Fatalf("first start = %d, want %d (body %q)", first.Code, http.StatusAccepted, first.Body.String())
	}

	duplicate := serveTraffic(t, handler, http.MethodPost, `{"ratePerSecond":2,"durationSeconds":30}`)
	if duplicate.Code != http.StatusConflict {
		t.Fatalf("duplicate start = %d, want %d (body %q)", duplicate.Code, http.StatusConflict, duplicate.Body.String())
	}
	if !strings.Contains(duplicate.Body.String(), "already running") {
		t.Errorf("duplicate body = %q, want an already running error", duplicate.Body.String())
	}

	serveTraffic(t, handler, http.MethodDelete, "")

	restart := serveTraffic(t, handler, http.MethodPost, `{"ratePerSecond":2,"durationSeconds":30}`)
	if restart.Code != http.StatusAccepted {
		t.Fatalf("restart after stop = %d, want %d (body %q)", restart.Code, http.StatusAccepted, restart.Body.String())
	}
	serveTraffic(t, handler, http.MethodDelete, "")
}

func TestTrafficGeneratesLabeledSequentialCheckouts(t *testing.T) {
	checkout := &fakeTrafficCheckout{
		result: models.CheckoutResult{Success: true},
		delay:  2 * time.Millisecond,
	}
	api, handler := newTrafficHarness(t, checkout)

	recorder := serveTraffic(t, handler, http.MethodPost, `{"ratePerSecond":5,"durationSeconds":60}`)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("start status = %d, want %d (body %q)", recorder.Code, http.StatusAccepted, recorder.Body.String())
	}

	waitForTraffic(t, api.trafficController(), func(status models.TrafficStatus) bool {
		return status.Generated >= 3
	})

	recorder = serveTraffic(t, handler, http.MethodDelete, "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("stop status = %d, want %d", recorder.Code, http.StatusOK)
	}
	stopped := decodeTrafficStatus(t, recorder)
	if stopped.Running {
		t.Error("running = true after stop, want false")
	}
	if stopped.Generated < 3 {
		t.Errorf("generated = %d, want at least 3", stopped.Generated)
	}
	if stopped.Failed != 0 {
		t.Errorf("failed = %d, want 0", stopped.Failed)
	}
	if calls := checkout.callCount(); calls < stopped.Generated {
		t.Errorf("checkout calls = %d, generated = %d, want at least the recorded attempts", calls, stopped.Generated)
	}

	scenarios, phases := checkout.labels()
	for i := range scenarios {
		if scenarios[i] != "live" {
			t.Errorf("call %d scenario = %q, want live", i, scenarios[i])
		}
		if phases[i] != "traffic" {
			t.Errorf("call %d phase = %q, want traffic", i, phases[i])
		}
	}
	if max := checkout.maxConcurrency(); max != 1 {
		t.Errorf("max concurrent checkouts = %d, want 1 (the loop must not overlap)", max)
	}

	// Stop waits for the loop, so the counter must not move afterwards.
	time.Sleep(5 * time.Millisecond)
	if after := api.trafficController().Snapshot(); after.Generated != stopped.Generated {
		t.Errorf("generated moved from %d to %d after stop", stopped.Generated, after.Generated)
	}
}

func TestTrafficFailuresAreCountedAndLastErrorIsBounded(t *testing.T) {
	tests := []struct {
		name      string
		result    models.CheckoutResult
		err       error
		wantError string
		wantFull  bool
	}{
		{
			name:      "business failure",
			result:    models.CheckoutResult{Success: false, Error: "checkout failed"},
			wantError: "checkout failed",
		},
		{
			name:      "transport failure",
			err:       errors.New("gateway unavailable"),
			wantError: "gateway unavailable",
		},
		{
			name:      "long failure is truncated",
			result:    models.CheckoutResult{Success: false, Error: strings.Repeat("x", maxTrafficErrorLength+50)},
			wantError: strings.Repeat("x", maxTrafficErrorLength),
			wantFull:  true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			api, handler := newTrafficHarness(t, &fakeTrafficCheckout{
				result: test.result,
				err:    test.err,
			})

			recorder := serveTraffic(t, handler, http.MethodPost, `{"ratePerSecond":5,"durationSeconds":60}`)
			if recorder.Code != http.StatusAccepted {
				t.Fatalf("start status = %d, want %d (body %q)", recorder.Code, http.StatusAccepted, recorder.Body.String())
			}

			failed := waitForTraffic(t, api.trafficController(), func(status models.TrafficStatus) bool {
				return status.Failed >= 1
			})
			if !failed.Running {
				t.Errorf("running = false, want true while failing checkouts continue")
			}
			if failed.Generated < failed.Failed {
				t.Errorf("generated = %d, failed = %d, want generated to include every attempt", failed.Generated, failed.Failed)
			}
			if test.wantFull {
				if failed.LastError != test.wantError {
					t.Errorf("lastError = %q, want it truncated to %d characters", failed.LastError, maxTrafficErrorLength)
				}
			} else if failed.LastError != test.wantError {
				t.Errorf("lastError = %q, want %q", failed.LastError, test.wantError)
			}

			stopped := decodeTrafficStatus(t, serveTraffic(t, handler, http.MethodDelete, ""))
			if stopped.Failed < 1 {
				t.Errorf("failed = %d after stop, want at least 1", stopped.Failed)
			}
		})
	}
}

func TestTrafficStopsAtDuration(t *testing.T) {
	api, _ := newTrafficHarness(t, &fakeTrafficCheckout{
		result: models.CheckoutResult{Success: true},
	})
	controller := api.trafficController()

	status, err := controller.start(5, 10, 40*time.Millisecond)
	if err != nil {
		t.Fatalf("start() error = %v", err)
	}
	if !status.Running {
		t.Fatalf("start status = %+v, want running", status)
	}

	stopped := waitForTraffic(t, controller, func(status models.TrafficStatus) bool {
		return !status.Running
	})
	if stopped.Generated < 1 {
		t.Errorf("generated = %d, want at least 1 checkout before the duration elapsed", stopped.Generated)
	}
	if stopped.DurationSeconds != 10 {
		t.Errorf("durationSeconds = %d, want the reported 10", stopped.DurationSeconds)
	}
	if stopped.StartedAt == "" || stopped.StopsAt == "" {
		t.Errorf("stopped status = %+v, want startedAt and stopsAt retained", stopped)
	}
}

func TestTrafficStopCancelsInFlightCheckout(t *testing.T) {
	checkout := &fakeTrafficCheckout{blockUntilCanceled: true}
	api, handler := newTrafficHarness(t, checkout)

	recorder := serveTraffic(t, handler, http.MethodPost, `{"ratePerSecond":5,"durationSeconds":60}`)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("start status = %d, want %d", recorder.Code, http.StatusAccepted)
	}
	waitForTraffic(t, api.trafficController(), func(models.TrafficStatus) bool {
		return checkout.callCount() >= 1
	})

	stopped := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		stopped <- serveTraffic(t, handler, http.MethodDelete, "")
	}()
	select {
	case recorder = <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("stop did not cancel the in-flight checkout")
	}

	status := decodeTrafficStatus(t, recorder)
	if status.Running {
		t.Errorf("running = true after stop, want false")
	}
	if status.Generated != 0 || status.Failed != 0 {
		t.Errorf("status = %+v, want the canceled checkout not counted", status)
	}
}

func TestAPICloseStopsTraffic(t *testing.T) {
	api, handler := newTrafficHarness(t, &fakeTrafficCheckout{
		result: models.CheckoutResult{Success: true},
	})

	recorder := serveTraffic(t, handler, http.MethodPost, `{"ratePerSecond":5,"durationSeconds":60}`)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("start status = %d, want %d", recorder.Code, http.StatusAccepted)
	}
	waitForTraffic(t, api.trafficController(), func(status models.TrafficStatus) bool {
		return status.Generated >= 1
	})

	api.Close()

	if status := api.trafficController().Snapshot(); status.Running {
		t.Errorf("status after Close = %+v, want running false", status)
	}
}
