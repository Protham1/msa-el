package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func resetConfig(t *testing.T, delay int, failure bool) {
	t.Helper()
	mu.Lock()
	delayMs = delay
	failureOn = failure
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		delayMs = defaultDelayMs
		failureOn = false
		mu.Unlock()
	})
}

func readConfig(t *testing.T) (int, bool) {
	t.Helper()
	recorder := httptest.NewRecorder()
	newMux().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/config", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /config status = %d, want %d", recorder.Code, http.StatusOK)
	}
	var config struct {
		DelayMs int  `json:"delayMs"`
		Failure bool `json:"failure"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &config); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	return config.DelayMs, config.Failure
}

func postConfig(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/config", strings.NewReader(body))
	newMux().ServeHTTP(recorder, request)
	return recorder
}

func TestConfigAppliesPartialUpdates(t *testing.T) {
	resetConfig(t, 100, false)

	if recorder := postConfig(t, `{"delayMs":500}`); recorder.Code != http.StatusOK {
		t.Fatalf("POST /config status = %d, want %d (body %q)", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if delay, failure := readConfig(t); delay != 500 || failure {
		t.Fatalf("config = %d/%t, want 500/false", delay, failure)
	}

	if recorder := postConfig(t, `{"failure":true}`); recorder.Code != http.StatusOK {
		t.Fatalf("POST /config status = %d, want %d (body %q)", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if delay, failure := readConfig(t); delay != 500 || !failure {
		t.Fatalf("config = %d/%t, want 500/true", delay, failure)
	}
}

func TestConfigRejectsOutOfRangeDelay(t *testing.T) {
	for _, body := range []string{`{"delayMs":-1}`, `{"delayMs":10001}`} {
		t.Run(body, func(t *testing.T) {
			resetConfig(t, 100, false)
			if recorder := postConfig(t, body); recorder.Code != http.StatusBadRequest {
				t.Fatalf("POST /config status = %d, want %d", recorder.Code, http.StatusBadRequest)
			}
			if delay, failure := readConfig(t); delay != 100 || failure {
				t.Errorf("config = %d/%t, want unchanged 100/false", delay, failure)
			}
		})
	}
}

func TestConfigAcceptsDelayBounds(t *testing.T) {
	for _, delay := range []int{0, maxDelayMs} {
		t.Run(fmt.Sprintf("delay %d", delay), func(t *testing.T) {
			resetConfig(t, 100, false)
			body, err := json.Marshal(map[string]int{"delayMs": delay})
			if err != nil {
				t.Fatalf("marshal config: %v", err)
			}
			if recorder := postConfig(t, string(body)); recorder.Code != http.StatusOK {
				t.Fatalf("POST /config status = %d, want %d", recorder.Code, http.StatusOK)
			}
			if got, _ := readConfig(t); got != delay {
				t.Errorf("delay = %d, want %d", got, delay)
			}
		})
	}
}

func TestValidateSuccessAndFailure(t *testing.T) {
	tests := []struct {
		name       string
		failure    bool
		wantStatus int
		wantBody   string
	}{
		{name: "success", wantStatus: http.StatusOK, wantBody: "valid"},
		{name: "simulated failure", failure: true, wantStatus: http.StatusUnauthorized, wantBody: "auth_failed"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			resetConfig(t, 0, test.failure)
			recorder := httptest.NewRecorder()
			newMux().ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/validate", nil))
			if recorder.Code != test.wantStatus {
				t.Fatalf("POST /validate status = %d, want %d", recorder.Code, test.wantStatus)
			}
			if !strings.Contains(recorder.Body.String(), test.wantBody) {
				t.Errorf("body = %q, want it to contain %q", recorder.Body.String(), test.wantBody)
			}
		})
	}
}

func TestMuxEnforcesMethods(t *testing.T) {
	tests := []struct {
		method string
		path   string
	}{
		{method: http.MethodGet, path: "/validate"},
		{method: http.MethodPost, path: "/health"},
		{method: http.MethodPut, path: "/config"},
	}
	for _, test := range tests {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			newMux().ServeHTTP(recorder, httptest.NewRequest(test.method, test.path, nil))
			if recorder.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s status = %d, want %d", test.method, test.path, recorder.Code, http.StatusMethodNotAllowed)
			}
		})
	}
}

func TestValidateDelayHonorsCanceledContext(t *testing.T) {
	resetConfig(t, 5000, false)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	request := httptest.NewRequest(http.MethodPost, "/validate", nil).WithContext(ctx)
	recorder := httptest.NewRecorder()

	start := time.Now()
	newMux().ServeHTTP(recorder, request)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("canceled validate took %v, want less than 1s", elapsed)
	}
	if recorder.Body.Len() != 0 {
		t.Errorf("body = %q, want no response for a canceled request", recorder.Body.String())
	}
}
