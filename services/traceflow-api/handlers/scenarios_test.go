package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"traceflow/traceflow-api/models"
)

func TestScenarioPresets(t *testing.T) {
	wantConfigs := map[string]models.DemoConfig{
		"baseline": {
			Auth: models.AuthConfig{DelayMs: 100},
		},
		"slow-payment": {
			Auth:    models.AuthConfig{DelayMs: 100},
			Payment: models.PaymentConfig{DelayMs: 1500},
		},
		"payment-failure": {
			Auth:    models.AuthConfig{DelayMs: 100},
			Payment: models.PaymentConfig{Failure: true},
		},
		"slow-inventory": {
			Auth:      models.AuthConfig{DelayMs: 100},
			Inventory: models.InventoryConfig{DelayMs: 1500},
		},
		"both-slow": {
			Auth:      models.AuthConfig{DelayMs: 100},
			Payment:   models.PaymentConfig{DelayMs: 1500},
			Inventory: models.InventoryConfig{DelayMs: 1500},
		},
		"slow-auth": {
			Auth: models.AuthConfig{DelayMs: 1500},
		},
		"auth-failure": {
			Auth: models.AuthConfig{DelayMs: 100, Failure: true},
		},
	}

	if len(scenarioPresets) != len(wantConfigs) {
		t.Fatalf("len(scenarioPresets) = %d, want %d", len(scenarioPresets), len(wantConfigs))
	}
	seen := make(map[string]struct{}, len(scenarioPresets))
	for _, scenario := range scenarioPresets {
		want, exists := wantConfigs[scenario.ID]
		if !exists {
			t.Errorf("unexpected scenario %q", scenario.ID)
			continue
		}
		if _, duplicate := seen[scenario.ID]; duplicate {
			t.Errorf("scenario %q is defined more than once", scenario.ID)
		}
		seen[scenario.ID] = struct{}{}
		if scenario.Name == "" {
			t.Errorf("scenario %q has no name", scenario.ID)
		}
		if scenario.Description == "" {
			t.Errorf("scenario %q has no description", scenario.ID)
		}
		if scenario.Config != want {
			t.Errorf("scenario %q config = %+v, want %+v", scenario.ID, scenario.Config, want)
		}
		if found, ok := scenarioByID(scenario.ID); !ok || found.ID != scenario.ID {
			t.Errorf("scenarioByID(%q) = %+v/%t, want the preset", scenario.ID, found, ok)
		}
	}
	if _, exists := wantConfigs["baseline"]; exists {
		if baseline, _ := scenarioByID("baseline"); baseline.Config != baselineDemoConfig() {
			t.Errorf("baseline config = %+v, want %+v", baseline.Config, baselineDemoConfig())
		}
	}
	if _, exists := scenarioByID("missing"); exists {
		t.Errorf("scenarioByID accepted an unknown scenario")
	}
}

func TestDemoScenarioAndSeedRoutes(t *testing.T) {
	api := newTestAPI(t, &fakeTraceSource{}, fakeStatuses{})
	handler := api.Handler(nil)

	t.Run("list presets", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/demo/scenarios", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d (body %q)", recorder.Code, http.StatusOK, recorder.Body.String())
		}
		var scenarios []models.Scenario
		if err := json.Unmarshal(recorder.Body.Bytes(), &scenarios); err != nil {
			t.Fatalf("decode scenarios: %v", err)
		}
		if len(scenarios) != len(scenarioPresets) {
			t.Errorf("len(scenarios) = %d, want %d", len(scenarios), len(scenarioPresets))
		}
	})

	t.Run("unknown scenario", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/api/demo/scenarios/nope/run", nil)
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want %d (body %q)", recorder.Code, http.StatusNotFound, recorder.Body.String())
		}
	})

	t.Run("invalid seed counts", func(t *testing.T) {
		for _, count := range []string{"0", "11", "abc", "-1"} {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/api/demo/seed?count="+count, nil)
			handler.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusBadRequest {
				t.Errorf("count %q status = %d, want %d (body %q)", count, recorder.Code, http.StatusBadRequest, recorder.Body.String())
			}
		}
	})
}

func TestScenarioRunProducesIndependentTaggedTraces(t *testing.T) {
	recorder := installTestTracer(t)
	harness := newDemoConfigHarness(t, 1500, false, 500, false, 500)
	gateway, gatewayURL := newFakeCheckoutGateway(t, http.StatusOK)
	harness.api.urls.Gateway = gatewayURL
	handler := harness.api.Handler(nil)

	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/demo/scenarios/slow-payment/run", nil)
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", response.Code, http.StatusOK, response.Body.String())
	}

	var run models.ScenarioRun
	if err := json.Unmarshal(response.Body.Bytes(), &run); err != nil {
		t.Fatalf("decode scenario run: %v", err)
	}
	if run.Scenario.ID != "slow-payment" {
		t.Errorf("scenario = %q, want slow-payment", run.Scenario.ID)
	}
	if !run.Baseline.Success || !run.Fault.Success {
		t.Errorf("baseline/fault success = %t/%t, want both true", run.Baseline.Success, run.Fault.Success)
	}
	if run.Baseline.TraceID == "" || run.Fault.TraceID == "" {
		t.Fatalf("trace IDs = %q/%q, want two non-empty IDs", run.Baseline.TraceID, run.Fault.TraceID)
	}
	if run.Baseline.TraceID == run.Fault.TraceID {
		t.Errorf("baseline and fault share trace ID %q, want independent traces", run.Baseline.TraceID)
	}

	spans := recorder.Ended()
	if len(spans) != 2 {
		t.Fatalf("ended spans = %d, want 2 independent checkout spans", len(spans))
	}
	traceIDs := make(map[string]struct{}, len(spans))
	for i, phase := range []string{"baseline", "fault"} {
		span := spans[i]
		if span.Name() != "demo.checkout" {
			t.Errorf("span %d name = %q, want demo.checkout", i, span.Name())
		}
		if span.Parent().IsValid() {
			t.Errorf("span %d has parent %s, want a root span", i, span.Parent().SpanID())
		}
		if got := requireSpanAttribute(t, span, "demo.scenario").AsString(); got != "slow-payment" {
			t.Errorf("span %d scenario = %q, want slow-payment", i, got)
		}
		if got := requireSpanAttribute(t, span, "demo.phase").AsString(); got != phase {
			t.Errorf("span %d phase = %q, want %q", i, got, phase)
		}
		if !requireSpanAttribute(t, span, "demo.checkout.success").AsBool() {
			t.Errorf("span %d success attribute = false, want true", i)
		}
		if got := requireSpanAttribute(t, span, "demo.checkout.gateway_status").AsInt64(); got != http.StatusOK {
			t.Errorf("span %d gateway status = %d, want %d", i, got, http.StatusOK)
		}
		traceID := span.SpanContext().TraceID().String()
		if _, duplicate := traceIDs[traceID]; duplicate {
			t.Errorf("span %d reused trace ID %q", i, traceID)
		}
		traceIDs[traceID] = struct{}{}
	}
	if spans[0].SpanContext().TraceID().String() != run.Baseline.TraceID {
		t.Errorf("baseline result trace ID = %q, want %q", run.Baseline.TraceID, spans[0].SpanContext().TraceID())
	}
	if spans[1].SpanContext().TraceID().String() != run.Fault.TraceID {
		t.Errorf("fault result trace ID = %q, want %q", run.Fault.TraceID, spans[1].SpanContext().TraceID())
	}

	authDelay, authFailure, paymentDelay, paymentFailure, inventoryDelay := harness.snapshot()
	if authDelay != 100 || authFailure {
		t.Errorf("auth = %d/%t, want the baseline 100/false", authDelay, authFailure)
	}
	if paymentDelay != 1500 || paymentFailure {
		t.Errorf("payment = %d/%t, want the scenario 1500/false left active", paymentDelay, paymentFailure)
	}
	if inventoryDelay != 0 {
		t.Errorf("inventory = %d, want 0", inventoryDelay)
	}
	if calls := gateway.callCount(); calls != 2 {
		t.Errorf("gateway calls = %d, want 2", calls)
	}
}

func TestScenarioRunBusinessFailureReturnsOK(t *testing.T) {
	recorder := installTestTracer(t)
	harness := newDemoConfigHarness(t, 100, false, 0, false, 0)
	_, gatewayURL := newFakeCheckoutGateway(t, http.StatusOK, http.StatusInternalServerError)
	harness.api.urls.Gateway = gatewayURL
	handler := harness.api.Handler(nil)

	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/demo/scenarios/payment-failure/run", nil)
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d for a business failure (body %q)", response.Code, http.StatusOK, response.Body.String())
	}

	var run models.ScenarioRun
	if err := json.Unmarshal(response.Body.Bytes(), &run); err != nil {
		t.Fatalf("decode scenario run: %v", err)
	}
	if !run.Baseline.Success {
		t.Errorf("baseline success = false, want true")
	}
	if run.Fault.Success {
		t.Errorf("fault success = true, want false from the Gateway 500")
	}
	if run.Fault.GatewayStatusCode != http.StatusInternalServerError {
		t.Errorf("fault gateway status = %d, want %d", run.Fault.GatewayStatusCode, http.StatusInternalServerError)
	}
	if run.Fault.Error != "checkout failed" {
		t.Errorf("fault error = %q, want checkout failed", run.Fault.Error)
	}
	if run.Fault.TraceID == "" {
		t.Errorf("fault trace ID is empty, want the failed checkout trace")
	}

	spans := recorder.Ended()
	if len(spans) != 2 {
		t.Fatalf("ended spans = %d, want 2", len(spans))
	}
	if spans[1].Status().Code != codes.Error {
		t.Errorf("fault span status = %v, want error", spans[1].Status().Code)
	}
	if requireSpanAttribute(t, spans[1], "demo.checkout.success").AsBool() {
		t.Errorf("fault span success attribute = true, want false")
	}

	_, _, paymentDelay, paymentFailure, _ := harness.snapshot()
	if paymentDelay != 0 || !paymentFailure {
		t.Errorf("payment = %d/%t, want the failure preset 0/true left active", paymentDelay, paymentFailure)
	}
}

func TestScenarioRunReturnsBadGatewayWhenConfigFails(t *testing.T) {
	harness := newDemoConfigHarness(t, 100, false, 0, false, 0)
	harness.inventory.failPost = true
	_, gatewayURL := newFakeCheckoutGateway(t, http.StatusOK)
	harness.api.urls.Gateway = gatewayURL
	handler := harness.api.Handler(nil)

	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/demo/scenarios/slow-payment/run", nil)
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d (body %q)", response.Code, http.StatusBadGateway, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "could not apply baseline configuration") {
		t.Errorf("body = %q, want the baseline configuration error", response.Body.String())
	}

	authDelay, authFailure, paymentDelay, paymentFailure, inventoryDelay := harness.snapshot()
	if authDelay != 100 || authFailure || paymentDelay != 0 || paymentFailure || inventoryDelay != 0 {
		t.Errorf("config = %d/%t, %d/%t, %d; want the original config restored",
			authDelay, authFailure, paymentDelay, paymentFailure, inventoryDelay)
	}
}

func TestSeedCreatesIndependentTraces(t *testing.T) {
	recorder := installTestTracer(t)
	harness := newDemoConfigHarness(t, 500, true, 1500, true, 1500)
	gateway, gatewayURL := newFakeCheckoutGateway(t, http.StatusOK)
	harness.api.urls.Gateway = gatewayURL
	handler := harness.api.Handler(nil)

	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/demo/seed?count=3", nil)
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", response.Code, http.StatusOK, response.Body.String())
	}

	var seed models.SeedResult
	if err := json.Unmarshal(response.Body.Bytes(), &seed); err != nil {
		t.Fatalf("decode seed result: %v", err)
	}
	if len(seed.TraceIDs) != 3 || len(seed.Runs) != 3 {
		t.Fatalf("trace IDs/runs = %d/%d, want 3/3", len(seed.TraceIDs), len(seed.Runs))
	}
	seen := make(map[string]struct{}, len(seed.TraceIDs))
	for i, run := range seed.Runs {
		if !run.Success {
			t.Errorf("run %d success = false, want true", i)
		}
		if run.TraceID == "" || seed.TraceIDs[i] != run.TraceID {
			t.Errorf("run %d trace ID = %q, list has %q", i, run.TraceID, seed.TraceIDs[i])
		}
		if _, duplicate := seen[run.TraceID]; duplicate {
			t.Errorf("run %d reused trace ID %q", i, run.TraceID)
		}
		seen[run.TraceID] = struct{}{}
	}

	spans := recorder.Ended()
	if len(spans) != 3 {
		t.Fatalf("ended spans = %d, want 3 independent checkout spans", len(spans))
	}
	recorded := make(map[string]struct{}, len(spans))
	for i, span := range spans {
		if span.Name() != "demo.checkout" {
			t.Errorf("span %d name = %q, want demo.checkout", i, span.Name())
		}
		if span.Parent().IsValid() {
			t.Errorf("span %d has a parent, want a root span", i)
		}
		if got := requireSpanAttribute(t, span, "demo.scenario").AsString(); got != "seed" {
			t.Errorf("span %d scenario = %q, want seed", i, got)
		}
		if got := requireSpanAttribute(t, span, "demo.phase").AsString(); got != "warmup" {
			t.Errorf("span %d phase = %q, want warmup", i, got)
		}
		recorded[span.SpanContext().TraceID().String()] = struct{}{}
	}
	for _, traceID := range seed.TraceIDs {
		if _, exists := recorded[traceID]; !exists {
			t.Errorf("seed trace ID %q has no recorded demo.checkout span", traceID)
		}
	}

	authDelay, authFailure, paymentDelay, paymentFailure, inventoryDelay := harness.snapshot()
	if authDelay != 100 || authFailure {
		t.Errorf("auth = %d/%t, want the baseline 100/false", authDelay, authFailure)
	}
	if paymentDelay != 0 || paymentFailure {
		t.Errorf("payment = %d/%t, want the baseline 0/false", paymentDelay, paymentFailure)
	}
	if inventoryDelay != 0 {
		t.Errorf("inventory = %d, want the baseline 0", inventoryDelay)
	}
	if calls := gateway.callCount(); calls != 3 {
		t.Errorf("gateway calls = %d, want 3", calls)
	}
}

func TestPerformCheckoutStartsTaggedRootSpan(t *testing.T) {
	recorder := installTestTracer(t)
	_, gatewayURL := newFakeCheckoutGateway(t, http.StatusOK)
	api := newTestAPI(t, &fakeTraceSource{}, fakeStatuses{})
	api.urls.Gateway = gatewayURL
	api.httpClient = &http.Client{Timeout: 2 * time.Second}

	result, err := api.performCheckout(context.Background(), "slow-payment", "baseline")
	if err != nil {
		t.Fatalf("performCheckout() error = %v", err)
	}
	if !result.Success || result.GatewayStatusCode != http.StatusOK {
		t.Errorf("result = %+v, want a successful 200 checkout", result)
	}
	if result.TraceID == "" {
		t.Fatalf("result trace ID is empty, want the new root span's trace ID")
	}

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(spans))
	}
	span := spans[0]
	if span.Name() != "demo.checkout" {
		t.Errorf("span name = %q, want demo.checkout", span.Name())
	}
	if span.Parent().IsValid() {
		t.Errorf("span has parent %s, want a root span", span.Parent().SpanID())
	}
	if span.SpanContext().TraceID().String() != result.TraceID {
		t.Errorf("trace ID = %q, want the active span's %q", result.TraceID, span.SpanContext().TraceID())
	}
	if got := requireSpanAttribute(t, span, "demo.scenario").AsString(); got != "slow-payment" {
		t.Errorf("scenario attribute = %q, want slow-payment", got)
	}
	if got := requireSpanAttribute(t, span, "demo.phase").AsString(); got != "baseline" {
		t.Errorf("phase attribute = %q, want baseline", got)
	}
	if !requireSpanAttribute(t, span, "demo.checkout.success").AsBool() {
		t.Errorf("success attribute = false, want true")
	}
	if got := requireSpanAttribute(t, span, "demo.checkout.gateway_status").AsInt64(); got != http.StatusOK {
		t.Errorf("gateway status attribute = %d, want %d", got, http.StatusOK)
	}
}

func TestPerformCheckoutReusesIncomingSpanWithoutAddingOne(t *testing.T) {
	recorder := installTestTracer(t)
	_, gatewayURL := newFakeCheckoutGateway(t, http.StatusOK)
	api := &API{
		urls:       ServiceURLs{Gateway: gatewayURL},
		httpClient: &http.Client{Timeout: 2 * time.Second},
	}

	ctx, span := otel.Tracer("traceflow-api-test").Start(context.Background(), "manual checkout")
	result, err := api.performCheckout(ctx, "", "")
	if err != nil {
		t.Fatalf("performCheckout() error = %v", err)
	}
	if result.TraceID != span.SpanContext().TraceID().String() {
		t.Errorf("trace ID = %q, want the incoming span's %q", result.TraceID, span.SpanContext().TraceID())
	}
	if spans := recorder.Ended(); len(spans) != 0 {
		t.Fatalf("performCheckout ended %d spans, want 0 before the caller ends its span", len(spans))
	}

	span.End()
	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans = %d, want only the incoming span", len(spans))
	}
	if spans[0].Name() != "manual checkout" {
		t.Errorf("span name = %q, want the incoming manual checkout span", spans[0].Name())
	}
	if !requireSpanAttribute(t, spans[0], "demo.checkout.success").AsBool() {
		t.Errorf("success attribute = false, want true on the reused span")
	}
	if got := requireSpanAttribute(t, spans[0], "demo.checkout.gateway_status").AsInt64(); got != http.StatusOK {
		t.Errorf("gateway status attribute = %d, want %d", got, http.StatusOK)
	}
	if _, exists := findSpanAttribute(spans[0], "demo.phase"); exists {
		t.Errorf("manual checkout gained a demo.phase attribute")
	}
}

func TestPerformCheckoutBusinessFailureKeepsResultAndMarksSpan(t *testing.T) {
	recorder := installTestTracer(t)
	_, gatewayURL := newFakeCheckoutGateway(t, http.StatusInternalServerError)
	api := &API{
		urls:       ServiceURLs{Gateway: gatewayURL},
		httpClient: &http.Client{Timeout: 2 * time.Second},
	}

	result, err := api.performCheckout(context.Background(), "payment-failure", "fault")
	if err != nil {
		t.Fatalf("performCheckout() error = %v, want a business result without a transport error", err)
	}
	if result.Success {
		t.Errorf("result success = true, want false")
	}
	if result.GatewayStatusCode != http.StatusInternalServerError {
		t.Errorf("gateway status = %d, want %d", result.GatewayStatusCode, http.StatusInternalServerError)
	}
	if result.Error != "checkout failed" {
		t.Errorf("result error = %q, want checkout failed", result.Error)
	}
	if result.TraceID == "" {
		t.Errorf("trace ID is empty, want the failed checkout trace")
	}

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(spans))
	}
	if spans[0].Status().Code != codes.Error {
		t.Errorf("span status = %v, want error", spans[0].Status().Code)
	}
	if len(spans[0].Events()) == 0 {
		t.Errorf("span has no recorded error event")
	}
	if requireSpanAttribute(t, spans[0], "demo.checkout.success").AsBool() {
		t.Errorf("success attribute = true, want false")
	}
}

func installTestTracer(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown tracer provider: %v", err)
		}
	})
	return recorder
}

func requireSpanAttribute(t *testing.T, span sdktrace.ReadOnlySpan, key string) attribute.Value {
	t.Helper()
	value, exists := findSpanAttribute(span, key)
	if !exists {
		t.Fatalf("span %q is missing attribute %q", span.Name(), key)
	}
	return value
}

func findSpanAttribute(span sdktrace.ReadOnlySpan, key string) (attribute.Value, bool) {
	for _, item := range span.Attributes() {
		if string(item.Key) == key {
			return item.Value, true
		}
	}
	return attribute.Value{}, false
}

// fakeCheckoutGateway replies with a fixed sequence of statuses, repeating the
// last one, so a scenario run can fail only its fault checkout.
type fakeCheckoutGateway struct {
	mu       sync.Mutex
	calls    int
	statuses []int
}

func newFakeCheckoutGateway(t *testing.T, statuses ...int) (*fakeCheckoutGateway, string) {
	t.Helper()
	gateway := &fakeCheckoutGateway{statuses: statuses}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gateway.mu.Lock()
		gateway.calls++
		index := gateway.calls - 1
		if index >= len(gateway.statuses) {
			index = len(gateway.statuses) - 1
		}
		status := http.StatusOK
		if len(gateway.statuses) > 0 {
			status = gateway.statuses[index]
		}
		gateway.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{
			"status": status,
			"path":   r.URL.Path,
		})
	}))
	t.Cleanup(server.Close)
	return gateway, server.URL
}

func (g *fakeCheckoutGateway) callCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}
