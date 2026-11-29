package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"traceflow/traceflow-api/models"
	"traceflow/traceflow-api/probe"
)

type fakeTraceSource struct {
	services []string
	traces   []models.TraceDetail
	err      error
}

func (f *fakeTraceSource) Services(context.Context) ([]string, error) {
	return f.services, f.err
}

func (f *fakeTraceSource) FindTraces(context.Context, string, string, int) ([]models.TraceDetail, error) {
	return f.traces, f.err
}

func (f *fakeTraceSource) Trace(context.Context, string) (models.TraceDetail, error) {
	return models.TraceDetail{}, f.err
}

type fakeStatuses map[string]string

func (f fakeStatuses) Probe(context.Context) map[string]string {
	return f
}

func newTestAPI(t *testing.T, traces *fakeTraceSource, statuses fakeStatuses) *API {
	t.Helper()
	targets, urls, err := serviceTargets(ServiceURLs{
		Gateway:   "http://gateway:8080",
		Auth:      "http://auth-service:8081",
		Order:     "http://order-service:8082",
		Payment:   "http://payment-service:8083",
		Inventory: "http://inventory-service:8084",
	})
	if err != nil {
		t.Fatalf("serviceTargets() error = %v", err)
	}
	return &API{
		jaeger:   traces,
		urls:     urls,
		targets:  targets,
		statuses: statuses,
	}
}

func fakeTrace(traceID, service, operation string, durationMs float64, failed bool) models.TraceDetail {
	status := models.SpanStatusOK
	if failed {
		status = models.SpanStatusError
	}
	return models.TraceDetail{
		TraceID:    traceID,
		DurationMs: durationMs,
		StartTime:  "2026-11-29T12:00:00Z",
		Spans: []models.Span{{
			SpanID:            "1",
			ServiceName:       service,
			OperationName:     operation,
			StartTimeUnixNano: "1000000000",
			DurationMs:        durationMs,
			Status:            status,
		}},
	}
}

func decodeNodes(t *testing.T, recorder *httptest.ResponseRecorder) []models.ServiceNode {
	t.Helper()
	var nodes []models.ServiceNode
	if err := json.Unmarshal(recorder.Body.Bytes(), &nodes); err != nil {
		t.Fatalf("decode nodes: %v (body %q)", err, recorder.Body.String())
	}
	return nodes
}

func nodeByID(nodes []models.ServiceNode, id string) (models.ServiceNode, bool) {
	for _, node := range nodes {
		if node.ID == id {
			return node, true
		}
	}
	return models.ServiceNode{}, false
}

func TestServicesReturnsCanonicalNodesWithProbeStatuses(t *testing.T) {
	api := newTestAPI(t, &fakeTraceSource{
		services: []string{"gateway", "jaeger", "extra-service"},
	}, fakeStatuses{
		"gateway":         probe.StatusHealthy,
		"payment-service": probe.StatusDegraded,
	})

	recorder := httptest.NewRecorder()
	api.services(recorder, httptest.NewRequest(http.MethodGet, "/api/services", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	nodes := decodeNodes(t, recorder)
	if len(nodes) != 7 {
		t.Fatalf("len(nodes) = %d, want 7 (six canonical + extra)", len(nodes))
	}

	for _, test := range []struct {
		id   string
		want string
	}{
		{id: "traceflow-api", want: probe.StatusHealthy},
		{id: "gateway", want: probe.StatusHealthy},
		{id: "auth-service", want: "unknown"},
		{id: "payment-service", want: probe.StatusDegraded},
		{id: "extra-service", want: "unknown"},
	} {
		node, exists := nodeByID(nodes, test.id)
		if !exists {
			t.Fatalf("node %q missing", test.id)
		}
		if node.Status != test.want {
			t.Errorf("node %q status = %q, want %q", test.id, node.Status, test.want)
		}
	}

	if _, exists := nodeByID(nodes, "jaeger"); exists {
		t.Errorf("jaeger must not be returned as a service node")
	}
}

func TestServicesReturnsBadGatewayWhenJaegerFails(t *testing.T) {
	api := newTestAPI(t, &fakeTraceSource{err: errors.New("jaeger down")}, fakeStatuses{})

	recorder := httptest.NewRecorder()
	api.services(recorder, httptest.NewRequest(http.MethodGet, "/api/services", nil))

	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadGateway)
	}
}

func TestDependenciesStaticFallbackKeepsCanonicalNodesAndStatuses(t *testing.T) {
	api := newTestAPI(t, &fakeTraceSource{}, fakeStatuses{
		"gateway": probe.StatusDegraded,
	})

	recorder := httptest.NewRecorder()
	api.dependencies(recorder, httptest.NewRequest(http.MethodGet, "/api/dependencies", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	var dependencies models.Dependencies
	if err := json.Unmarshal(recorder.Body.Bytes(), &dependencies); err != nil {
		t.Fatalf("decode dependencies: %v", err)
	}

	if dependencies.DataSource != "static" {
		t.Errorf("dataSource = %q, want static", dependencies.DataSource)
	}
	if dependencies.Message == "" {
		t.Errorf("expected a static fallback message")
	}
	if len(dependencies.Nodes) != 6 {
		t.Fatalf("len(nodes) = %d, want 6", len(dependencies.Nodes))
	}
	if len(dependencies.Edges) != 5 {
		t.Fatalf("len(edges) = %d, want 5", len(dependencies.Edges))
	}

	apiNode, _ := nodeByID(dependencies.Nodes, "traceflow-api")
	if apiNode.Status != probe.StatusHealthy {
		t.Errorf("traceflow-api status = %q, want healthy", apiNode.Status)
	}
	gateway, _ := nodeByID(dependencies.Nodes, "gateway")
	if gateway.Status != probe.StatusDegraded {
		t.Errorf("gateway status = %q, want degraded", gateway.Status)
	}
	inventory, _ := nodeByID(dependencies.Nodes, "inventory-service")
	if inventory.Status != "unknown" {
		t.Errorf("inventory-service status = %q, want unknown", inventory.Status)
	}

	canonical := make(map[string]struct{}, len(dependencies.Nodes))
	for _, node := range dependencies.Nodes {
		canonical[node.ID] = struct{}{}
	}
	for _, edge := range dependencies.Edges {
		if _, exists := canonical[edge.Source]; !exists {
			t.Errorf("edge %q source %q is not a node", edge.ID, edge.Source)
		}
		if _, exists := canonical[edge.Target]; !exists {
			t.Errorf("edge %q target %q is not a node", edge.ID, edge.Target)
		}
	}
}

func TestDependenciesUsesTelemetryAndKeepsCanonicalNodes(t *testing.T) {
	checkout := models.TraceDetail{
		TraceID:    "0123456789abcdef0123456789abcdef",
		DurationMs: 120,
		StartTime:  "2026-11-29T12:00:00Z",
		Spans: []models.Span{
			{SpanID: "1", ServiceName: "gateway", OperationName: "POST /checkout", StartTimeUnixNano: "1000000000", DurationMs: 120, Status: models.SpanStatusOK},
			{SpanID: "2", ParentSpanID: "1", ServiceName: "auth-service", OperationName: "POST /validate", StartTimeUnixNano: "1000000001", DurationMs: 100, Status: models.SpanStatusOK},
			{SpanID: "3", ParentSpanID: "1", ServiceName: "order-service", OperationName: "POST /orders", StartTimeUnixNano: "1000000002", DurationMs: 5, Status: models.SpanStatusOK},
		},
	}
	api := newTestAPI(t, &fakeTraceSource{traces: []models.TraceDetail{checkout}}, fakeStatuses{
		"gateway": probe.StatusHealthy,
	})

	recorder := httptest.NewRecorder()
	api.dependencies(recorder, httptest.NewRequest(http.MethodGet, "/api/dependencies", nil))

	var dependencies models.Dependencies
	if err := json.Unmarshal(recorder.Body.Bytes(), &dependencies); err != nil {
		t.Fatalf("decode dependencies: %v", err)
	}
	if dependencies.DataSource != "telemetry" {
		t.Errorf("dataSource = %q, want telemetry", dependencies.DataSource)
	}
	if len(dependencies.Nodes) != 6 {
		t.Fatalf("len(nodes) = %d, want 6 canonical nodes", len(dependencies.Nodes))
	}
	if len(dependencies.Edges) != 2 {
		t.Fatalf("len(edges) = %d, want 2 derived edges", len(dependencies.Edges))
	}
	gateway, _ := nodeByID(dependencies.Nodes, "gateway")
	if gateway.Status != probe.StatusHealthy {
		t.Errorf("gateway status = %q, want healthy", gateway.Status)
	}
	if gateway.AverageLatencyMs == nil || *gateway.AverageLatencyMs != 120 {
		t.Errorf("gateway average latency = %v, want 120", gateway.AverageLatencyMs)
	}
	if gateway.RequestCount == nil || *gateway.RequestCount != 1 {
		t.Errorf("gateway request count = %v, want 1", gateway.RequestCount)
	}
	auth, _ := nodeByID(dependencies.Nodes, "auth-service")
	if auth.AverageLatencyMs == nil || *auth.AverageLatencyMs != 100 {
		t.Errorf("auth-service average latency = %v, want 100", auth.AverageLatencyMs)
	}
	payment, _ := nodeByID(dependencies.Nodes, "payment-service")
	if payment.AverageLatencyMs != nil || payment.RequestCount != nil {
		t.Errorf("payment-service metrics = %v/%v, want nil when absent from the sample", payment.AverageLatencyMs, payment.RequestCount)
	}
}

func TestMergeObservedNodesAppendsUnknownServices(t *testing.T) {
	canonical := []models.ServiceNode{{ID: "gateway", Name: "gateway", Status: probe.StatusHealthy}}
	observed := []models.ServiceNode{{ID: "extra-service", Name: "extra-service", Status: "unknown"}}

	merged := mergeObservedNodes(canonical, observed, map[string]string{"extra-service": probe.StatusDegraded})

	if len(merged) != 2 {
		t.Fatalf("len(merged) = %d, want 2", len(merged))
	}
	extra, exists := nodeByID(merged, "extra-service")
	if !exists {
		t.Fatalf("extra-service missing")
	}
	if extra.Status != probe.StatusDegraded {
		t.Errorf("extra-service status = %q, want degraded", extra.Status)
	}
}

func TestServiceTargetsNormalizesURLsAndRequiresPorts(t *testing.T) {
	targets, urls, err := serviceTargets(ServiceURLs{
		Gateway:   "http://gateway:8080/",
		Auth:      "http://auth-service:8081",
		Order:     "http://order-service:8082",
		Payment:   "http://payment-service:8083",
		Inventory: "http://inventory-service:8084",
	})
	if err != nil {
		t.Fatalf("serviceTargets() error = %v", err)
	}
	if urls.Gateway != "http://gateway:8080" {
		t.Errorf("normalized gateway URL = %q, want no trailing slash", urls.Gateway)
	}

	byName := make(map[string]serviceTarget, len(targets))
	for _, target := range targets {
		byName[target.name] = target
	}
	self, exists := byName["traceflow-api"]
	if !exists || !self.self || self.address != "" {
		t.Errorf("traceflow-api target = %+v, want self target without address", self)
	}
	gateway, exists := byName["gateway"]
	if !exists || gateway.address != "gateway:8080" {
		t.Errorf("gateway target = %+v, want address gateway:8080", gateway)
	}

	if _, _, err := serviceTargets(ServiceURLs{Gateway: "http://gateway"}); err == nil {
		t.Errorf("serviceTargets() accepted a URL without a port")
	}
	if _, _, err := serviceTargets(ServiceURLs{}); err == nil {
		t.Errorf("serviceTargets() accepted empty URLs")
	}
}

func TestOverviewComputesMetricsFromCheckoutTracesOnly(t *testing.T) {
	api := newTestAPI(t, &fakeTraceSource{
		services: []string{"gateway", "jaeger"},
		traces: []models.TraceDetail{
			fakeTrace("1111111111111111", "gateway", "POST /checkout", 100, false),
			fakeTrace("2222222222222222", "gateway", "POST /checkout", 200, true),
			fakeTrace("3333333333333333", "gateway", "GET /health", 900, false),
			fakeTrace("4444444444444444", "traceflow-api", "PUT /api/demo/config", 900, true),
		},
	}, fakeStatuses{})

	recorder := httptest.NewRecorder()
	api.overview(recorder, httptest.NewRequest(http.MethodGet, "/api/overview", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	var overview models.Overview
	if err := json.Unmarshal(recorder.Body.Bytes(), &overview); err != nil {
		t.Fatalf("decode overview: %v", err)
	}

	if overview.SampleCount != 2 {
		t.Errorf("sampleCount = %d, want 2 checkout traces", overview.SampleCount)
	}
	if overview.TotalTraces == nil || *overview.TotalTraces != 2 {
		t.Errorf("totalTraces = %v, want 2", overview.TotalTraces)
	}
	if overview.AverageDurationMs == nil || *overview.AverageDurationMs != 150 {
		t.Errorf("averageDurationMs = %v, want 150", overview.AverageDurationMs)
	}
	if overview.ErrorCount == nil || *overview.ErrorCount != 1 {
		t.Errorf("errorCount = %v, want 1", overview.ErrorCount)
	}
	if overview.ErrorRate == nil || *overview.ErrorRate != 0.5 {
		t.Errorf("errorRate = %v, want 0.5", overview.ErrorRate)
	}
	if overview.MetricsPartial {
		t.Errorf("metricsPartial = true, want false")
	}
	if len(overview.RecentTraces) != 2 {
		t.Fatalf("len(recentTraces) = %d, want 2", len(overview.RecentTraces))
	}
	for _, summary := range overview.RecentTraces {
		if !isCheckoutTrace(summary) {
			t.Errorf("non-checkout trace returned: %+v", summary)
		}
	}
}

func TestTracesReturnsOnlyCheckoutTraces(t *testing.T) {
	api := newTestAPI(t, &fakeTraceSource{
		traces: []models.TraceDetail{
			fakeTrace("1111111111111111", "traceflow-api", "POST /api/demo/checkout", 120, false),
			fakeTrace("2222222222222222", "gateway", "POST /checkout", 80, false),
			fakeTrace("3333333333333333", "gateway", "GET /health", 10, false),
			fakeTrace("4444444444444444", "traceflow-api", "PUT /api/demo/config", 10, false),
			fakeTrace("5555555555555555", "payment-service", "POST /charge", 10, false),
		},
	}, fakeStatuses{})

	recorder := httptest.NewRecorder()
	api.traces(recorder, httptest.NewRequest(http.MethodGet, "/api/traces", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	var summaries []models.TraceSummary
	if err := json.Unmarshal(recorder.Body.Bytes(), &summaries); err != nil {
		t.Fatalf("decode traces: %v", err)
	}
	if len(summaries) != 2 {
		t.Fatalf("len(traces) = %d, want 2 checkout traces: %+v", len(summaries), summaries)
	}
	for _, summary := range summaries {
		if !isCheckoutTrace(summary) {
			t.Errorf("non-checkout trace returned: %+v", summary)
		}
	}
}

func TestIsCheckoutTraceFiltersDemoControlRequests(t *testing.T) {
	tests := []struct {
		name    string
		summary models.TraceSummary
		want    bool
	}{
		{
			name:    "direct Gateway checkout",
			summary: models.TraceSummary{RootService: "gateway", RootOperation: "POST /checkout"},
			want:    true,
		},
		{
			name:    "API-triggered checkout",
			summary: models.TraceSummary{RootService: "traceflow-api", RootOperation: "POST /api/demo/checkout"},
			want:    true,
		},
		{
			name:    "simulator configuration request",
			summary: models.TraceSummary{RootService: "traceflow-api", RootOperation: "PUT /api/demo/config"},
			want:    false,
		},
		{
			name:    "health request",
			summary: models.TraceSummary{RootService: "gateway", RootOperation: "GET /health"},
			want:    false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isCheckoutTrace(test.summary); got != test.want {
				t.Errorf("isCheckoutTrace() = %t, want %t", got, test.want)
			}
		})
	}
}
