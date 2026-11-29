package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"

	"traceflow/traceflow-api/models"
)

// fakeRefundGateway records the paths it is called with and replies with a
// fixed status and body.
type fakeRefundGateway struct {
	mu     sync.Mutex
	paths  []string
	status int
	body   any
}

func newFakeRefundGateway(t *testing.T, status int, body any) (*fakeRefundGateway, string) {
	t.Helper()
	gateway := &fakeRefundGateway{status: status, body: body}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gateway.mu.Lock()
		gateway.paths = append(gateway.paths, r.URL.Path)
		status, responseBody := gateway.status, gateway.body
		gateway.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(responseBody); err != nil {
			t.Errorf("encode fake refund response: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	return gateway, server.URL
}

func (g *fakeRefundGateway) calledPaths() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.paths...)
}

func TestPerformRefundStartsTaggedRootSpan(t *testing.T) {
	recorder := installTestTracer(t)
	gateway, gatewayURL := newFakeRefundGateway(t, http.StatusOK, map[string]string{"status": "refunded"})
	api := newTestAPI(t, &fakeTraceSource{}, fakeStatuses{})
	api.urls.Gateway = gatewayURL
	api.httpClient = &http.Client{Timeout: 2 * time.Second}

	result, err := api.performRefund(context.Background(), "refund", "manual")
	if err != nil {
		t.Fatalf("performRefund() error = %v", err)
	}
	if !result.Success || result.GatewayStatusCode != http.StatusOK {
		t.Errorf("result = %+v, want a successful 200 refund", result)
	}
	if result.Message != "refund completed" {
		t.Errorf("message = %q, want refund completed", result.Message)
	}
	if result.TraceID == "" {
		t.Fatalf("result trace ID is empty, want the new root span's trace ID")
	}
	if paths := gateway.calledPaths(); len(paths) != 1 || paths[0] != "/refund" {
		t.Errorf("gateway paths = %v, want one POST /refund", paths)
	}

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(spans))
	}
	span := spans[0]
	if span.Name() != "demo.refund" {
		t.Errorf("span name = %q, want demo.refund", span.Name())
	}
	if span.Parent().IsValid() {
		t.Errorf("span has parent %s, want a root span", span.Parent().SpanID())
	}
	if span.SpanContext().TraceID().String() != result.TraceID {
		t.Errorf("trace ID = %q, want the active span's %q", result.TraceID, span.SpanContext().TraceID())
	}
	if got := requireSpanAttribute(t, span, "demo.scenario").AsString(); got != "refund" {
		t.Errorf("scenario attribute = %q, want refund", got)
	}
	if got := requireSpanAttribute(t, span, "demo.phase").AsString(); got != "manual" {
		t.Errorf("phase attribute = %q, want manual", got)
	}
	if !requireSpanAttribute(t, span, "demo.refund.success").AsBool() {
		t.Errorf("success attribute = false, want true")
	}
	if got := requireSpanAttribute(t, span, "demo.refund.gateway_status").AsInt64(); got != http.StatusOK {
		t.Errorf("gateway status attribute = %d, want %d", got, http.StatusOK)
	}
}

func TestPerformRefundReusesIncomingSpanWithoutAddingOne(t *testing.T) {
	recorder := installTestTracer(t)
	_, gatewayURL := newFakeRefundGateway(t, http.StatusOK, map[string]string{"status": "refunded"})
	api := &API{
		urls:       ServiceURLs{Gateway: gatewayURL},
		httpClient: &http.Client{Timeout: 2 * time.Second},
	}

	ctx, span := otel.Tracer("traceflow-api-test").Start(context.Background(), "manual refund")
	result, err := api.performRefund(ctx, "refund", "")
	if err != nil {
		t.Fatalf("performRefund() error = %v", err)
	}
	if result.TraceID != span.SpanContext().TraceID().String() {
		t.Errorf("trace ID = %q, want the incoming span's %q", result.TraceID, span.SpanContext().TraceID())
	}
	if spans := recorder.Ended(); len(spans) != 0 {
		t.Fatalf("performRefund ended %d spans, want 0 before the caller ends its span", len(spans))
	}

	span.End()
	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans = %d, want only the incoming span", len(spans))
	}
	if spans[0].Name() != "manual refund" {
		t.Errorf("span name = %q, want the incoming manual refund span", spans[0].Name())
	}
	if got := requireSpanAttribute(t, spans[0], "demo.scenario").AsString(); got != "refund" {
		t.Errorf("scenario attribute = %q, want refund on the reused span", got)
	}
	if !requireSpanAttribute(t, spans[0], "demo.refund.success").AsBool() {
		t.Errorf("success attribute = false, want true on the reused span")
	}
	if got := requireSpanAttribute(t, spans[0], "demo.refund.gateway_status").AsInt64(); got != http.StatusOK {
		t.Errorf("gateway status attribute = %d, want %d", got, http.StatusOK)
	}
	if _, exists := findSpanAttribute(spans[0], "demo.phase"); exists {
		t.Errorf("manual refund gained a demo.phase attribute")
	}
}

func TestDemoRefundRouteReturnsTraceAndResult(t *testing.T) {
	recorder := installTestTracer(t)
	gateway, gatewayURL := newFakeRefundGateway(t, http.StatusOK, map[string]any{
		"status":  "refunded",
		"orderId": "ORD-1",
	})
	api := newTestAPI(t, &fakeTraceSource{}, fakeStatuses{})
	api.urls.Gateway = gatewayURL
	api.httpClient = &http.Client{Timeout: 2 * time.Second}
	handler := api.Handler(nil)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/demo/refund", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", response.Code, http.StatusOK, response.Body.String())
	}

	var result models.CheckoutResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode refund result: %v", err)
	}
	if !result.Success || result.GatewayStatusCode != http.StatusOK {
		t.Errorf("result = %+v, want a successful 200 refund", result)
	}
	if result.Message != "refund completed" {
		t.Errorf("message = %q, want refund completed", result.Message)
	}
	if result.TraceID == "" {
		t.Fatalf("trace ID is empty, want the demo.refund trace")
	}
	gatewayResponse, ok := result.GatewayResponse.(map[string]any)
	if !ok || gatewayResponse["status"] != "refunded" {
		t.Errorf("gatewayResponse = %#v, want the decoded refund body", result.GatewayResponse)
	}
	if paths := gateway.calledPaths(); len(paths) != 1 || paths[0] != "/refund" {
		t.Errorf("gateway paths = %v, want one POST /refund", paths)
	}

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(spans))
	}
	if spans[0].Name() != "demo.refund" {
		t.Errorf("span name = %q, want demo.refund", spans[0].Name())
	}
	if spans[0].SpanContext().TraceID().String() != result.TraceID {
		t.Errorf("span trace ID = %q, want the returned %q", spans[0].SpanContext().TraceID(), result.TraceID)
	}
	if got := requireSpanAttribute(t, spans[0], "demo.scenario").AsString(); got != "refund" {
		t.Errorf("scenario attribute = %q, want refund for the manual endpoint", got)
	}
}

func TestDemoRefundRouteMapsGatewayFailure(t *testing.T) {
	recorder := installTestTracer(t)
	_, gatewayURL := newFakeRefundGateway(t, http.StatusInternalServerError, map[string]string{
		"error": "payment service unavailable",
	})
	api := newTestAPI(t, &fakeTraceSource{}, fakeStatuses{})
	api.urls.Gateway = gatewayURL
	api.httpClient = &http.Client{Timeout: 2 * time.Second}
	handler := api.Handler(nil)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/demo/refund", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d for a business failure (body %q)", response.Code, http.StatusOK, response.Body.String())
	}

	var result models.CheckoutResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode refund result: %v", err)
	}
	if result.Success {
		t.Errorf("success = true, want false from the Gateway 500")
	}
	if result.GatewayStatusCode != http.StatusInternalServerError {
		t.Errorf("gateway status = %d, want %d", result.GatewayStatusCode, http.StatusInternalServerError)
	}
	if result.Error != "refund failed" {
		t.Errorf("error = %q, want refund failed", result.Error)
	}
	if result.TraceID == "" {
		t.Errorf("trace ID is empty, want the failed refund trace")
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
	if requireSpanAttribute(t, spans[0], "demo.refund.success").AsBool() {
		t.Errorf("success attribute = true, want false")
	}
}

func TestDemoRefundRouteReturnsBadGatewayWhenGatewayUnavailable(t *testing.T) {
	recorder := installTestTracer(t)
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	gatewayURL := server.URL
	server.Close()

	api := newTestAPI(t, &fakeTraceSource{}, fakeStatuses{})
	api.urls.Gateway = gatewayURL
	api.httpClient = &http.Client{Timeout: 2 * time.Second}
	handler := api.Handler(nil)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/demo/refund", nil))
	if response.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d (body %q)", response.Code, http.StatusBadGateway, response.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode refund error: %v", err)
	}
	if body["error"] != "Gateway service unavailable" {
		t.Errorf("error = %q, want Gateway service unavailable", body["error"])
	}

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(spans))
	}
	if spans[0].Status().Code != codes.Error {
		t.Errorf("span status = %v, want error", spans[0].Status().Code)
	}
	if requireSpanAttribute(t, spans[0], "demo.refund.success").AsBool() {
		t.Errorf("success attribute = true, want false")
	}
}
