package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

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

// countingTraceSource records upstream calls so tests can prove the snapshot
// cache refreshes once rather than once per handler.
type countingTraceSource struct {
	*fakeTraceSource

	mu            sync.Mutex
	servicesCalls int
	findCalls     int
	lastService   string
	lastFilter    string
	lastLimit     int
}

func (c *countingTraceSource) Services(ctx context.Context) ([]string, error) {
	c.mu.Lock()
	c.servicesCalls++
	c.mu.Unlock()
	return c.fakeTraceSource.Services(ctx)
}

func (c *countingTraceSource) FindTraces(ctx context.Context, service, filter string, limit int) ([]models.TraceDetail, error) {
	c.mu.Lock()
	c.findCalls++
	c.lastService = service
	c.lastFilter = filter
	c.lastLimit = limit
	c.mu.Unlock()
	return c.fakeTraceSource.FindTraces(ctx, service, filter, limit)
}

type fakeStatuses map[string]string

func (f fakeStatuses) Probe(context.Context) map[string]string {
	return f
}

func newTestAPI(t *testing.T, traces traceSource, statuses fakeStatuses) *API {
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

func TestSnapshotCacheBacksOverviewServicesAndDependencies(t *testing.T) {
	source := &countingTraceSource{fakeTraceSource: &fakeTraceSource{
		services: []string{"gateway", "payment-service"},
		traces: []models.TraceDetail{
			fakeTrace("1111111111111111", "gateway", "POST /checkout", 120, false),
		},
	}}
	api := newTestAPI(t, source, fakeStatuses{"gateway": probe.StatusHealthy})
	api.snapshotTTL = time.Minute

	for pass := 0; pass < 2; pass++ {
		for _, handler := range []http.HandlerFunc{api.overview, api.services, api.dependencies} {
			recorder := httptest.NewRecorder()
			handler(recorder, httptest.NewRequest(http.MethodGet, "/api", nil))
			if recorder.Code != http.StatusOK {
				t.Fatalf("pass %d status = %d, want %d (body %q)", pass, recorder.Code, http.StatusOK, recorder.Body.String())
			}
		}
	}

	if source.servicesCalls != 1 || source.findCalls != 1 {
		t.Errorf("upstream calls = %d services / %d traces, want one shared refresh", source.servicesCalls, source.findCalls)
	}
}

func TestLoadSnapshotIncludesCheckoutAndRefundTraces(t *testing.T) {
	api := newTestAPI(t, &fakeTraceSource{
		services: []string{"gateway", "payment-service"},
		traces: []models.TraceDetail{
			fakeTrace("1111111111111111", "gateway", "POST /checkout", 120, false),
			fakeTrace("2222222222222222", "gateway", "POST /refund", 40, false),
			fakeTrace("3333333333333333", "gateway", "GET /health", 10, false),
			fakeTrace("4444444444444444", "traceflow-api", "POST /api/demo/refund", 30, false),
		},
	}, fakeStatuses{})

	snapshot, err := api.loadSnapshot(context.Background())
	if err != nil {
		t.Fatalf("loadSnapshot() error = %v", err)
	}
	if len(snapshot.traces) != 3 || len(snapshot.summaries) != 3 {
		t.Fatalf("snapshot traces/summaries = %d/%d, want 3/3 checkout and refund traces",
			len(snapshot.traces), len(snapshot.summaries))
	}
	checkout, refund := 0, 0
	for _, summary := range snapshot.summaries {
		switch {
		case isCheckoutTrace(summary):
			checkout++
		case isRefundTrace(summary):
			refund++
		default:
			t.Errorf("non-demo snapshot trace: %+v", summary)
		}
	}
	if checkout != 1 || refund != 2 {
		t.Errorf("snapshot checkout/refund traces = %d/%d, want 1/2", checkout, refund)
	}
	if snapshot.fetchedCount != 4 {
		t.Errorf("fetchedCount = %d, want 4 upstream traces", snapshot.fetchedCount)
	}
}

func TestSnapshotDoesNotCacheErrors(t *testing.T) {
	source := &fakeTraceSource{
		services: []string{"gateway"},
		err:      errors.New("jaeger down"),
	}
	api := newTestAPI(t, source, fakeStatuses{})
	api.snapshotTTL = time.Minute

	recorder := httptest.NewRecorder()
	api.overview(recorder, httptest.NewRequest(http.MethodGet, "/api/overview", nil))
	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadGateway)
	}

	source.err = nil
	source.traces = []models.TraceDetail{
		fakeTrace("1111111111111111", "gateway", "POST /checkout", 120, false),
	}
	recorder = httptest.NewRecorder()
	api.overview(recorder, httptest.NewRequest(http.MethodGet, "/api/overview", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d after a failed refresh retries (body %q)", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	var overview models.Overview
	if err := json.Unmarshal(recorder.Body.Bytes(), &overview); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	if overview.SampleCount != 1 {
		t.Errorf("sampleCount = %d, want 1 after a successful retry", overview.SampleCount)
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

func assertObservedNode(t *testing.T, nodes []models.ServiceNode, id string, latency float64, count int) {
	t.Helper()
	node, exists := nodeByID(nodes, id)
	if !exists {
		t.Fatalf("node %q missing", id)
	}
	if node.AverageLatencyMs == nil || *node.AverageLatencyMs != latency {
		t.Errorf("node %q average latency = %v, want %v", id, node.AverageLatencyMs, latency)
	}
	if node.RequestCount == nil || *node.RequestCount != count {
		t.Errorf("node %q request count = %v, want %d", id, node.RequestCount, count)
	}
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

func TestServicesIncludesObservedCheckoutMetrics(t *testing.T) {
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
	api := newTestAPI(t, &fakeTraceSource{
		services: []string{"gateway", "auth-service", "order-service", "extra-service"},
		traces:   []models.TraceDetail{checkout},
	}, fakeStatuses{"gateway": probe.StatusHealthy})

	serviceRecorder := httptest.NewRecorder()
	api.services(serviceRecorder, httptest.NewRequest(http.MethodGet, "/api/services", nil))
	if serviceRecorder.Code != http.StatusOK {
		t.Fatalf("services status = %d, want %d", serviceRecorder.Code, http.StatusOK)
	}
	nodes := decodeNodes(t, serviceRecorder)
	if len(nodes) != 7 {
		t.Fatalf("len(nodes) = %d, want 7 (six canonical + extra Jaeger service)", len(nodes))
	}
	assertObservedNode(t, nodes, "gateway", 120, 1)
	assertObservedNode(t, nodes, "auth-service", 100, 1)
	assertObservedNode(t, nodes, "order-service", 5, 1)
	if payment, _ := nodeByID(nodes, "payment-service"); payment.AverageLatencyMs != nil || payment.RequestCount != nil {
		t.Errorf("payment-service metrics = %v/%v, want nil when absent from the sample", payment.AverageLatencyMs, payment.RequestCount)
	}
	if extra, exists := nodeByID(nodes, "extra-service"); !exists || extra.Status != "unknown" {
		t.Errorf("extra-service = %+v/%t, want the extra Jaeger name with unknown status", extra, exists)
	}

	dependencyRecorder := httptest.NewRecorder()
	api.dependencies(dependencyRecorder, httptest.NewRequest(http.MethodGet, "/api/dependencies", nil))
	if dependencyRecorder.Code != http.StatusOK {
		t.Fatalf("dependencies status = %d, want %d", dependencyRecorder.Code, http.StatusOK)
	}
	var dependencies models.Dependencies
	if err := json.Unmarshal(dependencyRecorder.Body.Bytes(), &dependencies); err != nil {
		t.Fatalf("decode dependencies: %v", err)
	}
	assertObservedNode(t, dependencies.Nodes, "gateway", 120, 1)
	assertObservedNode(t, dependencies.Nodes, "auth-service", 100, 1)
	assertObservedNode(t, dependencies.Nodes, "order-service", 5, 1)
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

func TestDependenciesReportsRecentErrorsSeparatelyFromProbeHealth(t *testing.T) {
	now := time.Now().UTC()
	makeCheckout := func(traceID string, startedAt time.Time, paymentStatus models.SpanStatus) models.TraceDetail {
		return models.TraceDetail{
			TraceID:   traceID,
			StartTime: startedAt.Format(time.RFC3339Nano),
			Spans: []models.Span{
				{SpanID: traceID + "-gateway", ServiceName: "gateway", OperationName: "POST /checkout", StartTimeUnixNano: "1000000000", DurationMs: 100, Status: models.SpanStatusOK},
				{SpanID: traceID + "-payment", ParentSpanID: traceID + "-gateway", ServiceName: "payment-service", OperationName: "payment.charge", StartTimeUnixNano: "1000000001", DurationMs: 20, Status: paymentStatus},
			},
		}
	}
	api := newTestAPI(t, &fakeTraceSource{traces: []models.TraceDetail{
		makeCheckout("failed", now, models.SpanStatusError),
		makeCheckout("successful", now.Add(-time.Minute), models.SpanStatusOK),
		makeCheckout("expired", now.Add(-6*time.Minute), models.SpanStatusError),
	}}, fakeStatuses{
		"payment-service": probe.StatusHealthy,
	})

	recorder := httptest.NewRecorder()
	api.dependencies(recorder, httptest.NewRequest(http.MethodGet, "/api/dependencies", nil))

	var dependencies models.Dependencies
	if err := json.Unmarshal(recorder.Body.Bytes(), &dependencies); err != nil {
		t.Fatalf("decode dependencies: %v", err)
	}
	if dependencies.ErrorWindowSeconds != int(recentErrorWindow.Seconds()) {
		t.Errorf("error window = %d seconds, want %d", dependencies.ErrorWindowSeconds, int(recentErrorWindow.Seconds()))
	}
	payment, exists := nodeByID(dependencies.Nodes, "payment-service")
	if !exists {
		t.Fatal("payment-service node missing")
	}
	if payment.Status != probe.StatusHealthy {
		t.Errorf("payment health = %q, want healthy while its port is reachable", payment.Status)
	}
	if payment.RecentRequestCount == nil || *payment.RecentRequestCount != 2 {
		t.Errorf("recent payment requests = %v, want 2", payment.RecentRequestCount)
	}
	if payment.RecentErrorCount == nil || *payment.RecentErrorCount != 1 {
		t.Errorf("recent payment errors = %v, want 1", payment.RecentErrorCount)
	}
	if payment.RecentErrorRate == nil || *payment.RecentErrorRate != 0.5 {
		t.Errorf("recent payment error rate = %v, want 0.5", payment.RecentErrorRate)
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
			fakeTrace("3333333333333333", "gateway", "POST /refund", 5000, true),
			fakeTrace("4444444444444444", "gateway", "GET /health", 900, false),
			fakeTrace("5555555555555555", "traceflow-api", "PUT /api/demo/config", 900, true),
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
	if len(overview.RecentTraces) != 3 {
		t.Fatalf("len(recentTraces) = %d, want 3 demo traces", len(overview.RecentTraces))
	}
	refundSeen := false
	for _, summary := range overview.RecentTraces {
		if !isDemoTrace(summary) {
			t.Errorf("non-demo trace returned: %+v", summary)
		}
		if isRefundTrace(summary) {
			refundSeen = true
		}
	}
	if !refundSeen {
		t.Errorf("recentTraces = %+v, want the refund trace included", overview.RecentTraces)
	}
}

func TestOverviewComputesNearestRankPercentiles(t *testing.T) {
	api := newTestAPI(t, &fakeTraceSource{
		services: []string{"gateway"},
		traces: []models.TraceDetail{
			fakeTrace("1111111111111111", "gateway", "POST /checkout", 100, false),
			fakeTrace("2222222222222222", "gateway", "POST /checkout", 200, false),
			fakeTrace("3333333333333333", "gateway", "POST /checkout", 300, false),
			fakeTrace("4444444444444444", "gateway", "POST /checkout", 400, false),
			fakeTrace("5555555555555555", "gateway", "GET /health", 900, false),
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

	if overview.SampleCount != 4 {
		t.Fatalf("sampleCount = %d, want 4 checkout traces", overview.SampleCount)
	}
	if overview.AverageDurationMs == nil || *overview.AverageDurationMs != 250 {
		t.Errorf("averageDurationMs = %v, want 250", overview.AverageDurationMs)
	}
	// nearest rank: p50 -> ceil(0.50*4)-1 = 1, p95 -> ceil(0.95*4)-1 = 3.
	if overview.P50DurationMs == nil || *overview.P50DurationMs != 200 {
		t.Errorf("p50DurationMs = %v, want 200", overview.P50DurationMs)
	}
	if overview.P95DurationMs == nil || *overview.P95DurationMs != 400 {
		t.Errorf("p95DurationMs = %v, want 400", overview.P95DurationMs)
	}
}

func TestTracesReturnsOnlyDemoTraces(t *testing.T) {
	api := newTestAPI(t, &fakeTraceSource{
		traces: []models.TraceDetail{
			fakeTrace("1111111111111111", "traceflow-api", "POST /api/demo/checkout", 120, false),
			fakeTrace("2222222222222222", "gateway", "POST /checkout", 80, false),
			fakeTrace("3333333333333333", "gateway", "GET /health", 10, false),
			fakeTrace("4444444444444444", "traceflow-api", "PUT /api/demo/config", 10, false),
			fakeTrace("5555555555555555", "payment-service", "POST /charge", 10, false),
			fakeTrace("6666666666666666", "traceflow-api", "POST /api/demo/refund", 40, false),
			fakeTrace("7777777777777777", "gateway", "POST /refund", 30, false),
			fakeTrace("8888888888888888", "traceflow-api", "demo.refund", 20, false),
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
	if len(summaries) != 5 {
		t.Fatalf("len(traces) = %d, want 5 demo traces: %+v", len(summaries), summaries)
	}
	checkout, refund := 0, 0
	for _, summary := range summaries {
		switch {
		case isCheckoutTrace(summary):
			checkout++
		case isRefundTrace(summary):
			refund++
		default:
			t.Errorf("non-demo trace returned: %+v", summary)
		}
	}
	if checkout != 2 || refund != 3 {
		t.Errorf("checkout/refund traces = %d/%d, want 2/3", checkout, refund)
	}
}

func TestTracesFiltersByFlow(t *testing.T) {
	api := newTestAPI(t, &fakeTraceSource{
		traces: []models.TraceDetail{
			fakeTrace("1111111111111111", "traceflow-api", "POST /api/demo/checkout", 120, false),
			fakeTrace("2222222222222222", "gateway", "POST /checkout", 80, false),
			fakeTrace("3333333333333333", "traceflow-api", "POST /api/demo/refund", 40, false),
			fakeTrace("4444444444444444", "gateway", "POST /refund", 30, false),
			fakeTrace("5555555555555555", "gateway", "GET /health", 10, false),
		},
	}, fakeStatuses{})

	tests := []struct {
		name string
		flow string
		want int
	}{
		{name: "default all", flow: "", want: 4},
		{name: "explicit all", flow: "all", want: 4},
		{name: "checkout", flow: "checkout", want: 2},
		{name: "refund", flow: "refund", want: 2},
		{name: "case insensitive", flow: "REFUND", want: 2},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			target := "/api/traces"
			if test.flow != "" {
				target += "?flow=" + url.QueryEscape(test.flow)
			}
			recorder := httptest.NewRecorder()
			api.traces(recorder, httptest.NewRequest(http.MethodGet, target, nil))
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d (body %q)", recorder.Code, http.StatusOK, recorder.Body.String())
			}
			var summaries []models.TraceSummary
			if err := json.Unmarshal(recorder.Body.Bytes(), &summaries); err != nil {
				t.Fatalf("decode traces: %v", err)
			}
			if len(summaries) != test.want {
				t.Fatalf("len(traces) = %d, want %d: %+v", len(summaries), test.want, summaries)
			}
			for _, summary := range summaries {
				if !matchesFlow(summary, strings.ToLower(test.flow)) {
					t.Errorf("summary %+v does not match flow %q", summary, test.flow)
				}
			}
		})
	}

	recorder := httptest.NewRecorder()
	api.traces(recorder, httptest.NewRequest(http.MethodGet, "/api/traces?flow=payment", nil))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("invalid flow status = %d, want %d (body %q)", recorder.Code, http.StatusBadRequest, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "flow must be checkout, refund, or all") {
		t.Errorf("invalid flow body = %q, want a flow validation error", recorder.Body.String())
	}
}

func TestTracesWithTagsUsesDirectJaegerQuery(t *testing.T) {
	source := &countingTraceSource{fakeTraceSource: &fakeTraceSource{
		traces: []models.TraceDetail{
			fakeTrace("1111111111111111", "gateway", "POST /checkout", 120, false),
			fakeTrace("2222222222222222", "gateway", "GET /health", 10, false),
		},
	}}
	api := newTestAPI(t, source, fakeStatuses{})
	filter := `{"query.service_name":"gateway"}`

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/traces?limit=5&tags="+url.QueryEscape(filter), nil)
	api.traces(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	var summaries []models.TraceSummary
	if err := json.Unmarshal(recorder.Body.Bytes(), &summaries); err != nil {
		t.Fatalf("decode traces: %v", err)
	}
	if len(summaries) != 1 || summaries[0].TraceID != "1111111111111111" {
		t.Fatalf("summaries = %+v, want only the checkout trace", summaries)
	}
	if source.servicesCalls != 0 {
		t.Errorf("servicesCalls = %d, want 0: tags searches must not refresh the snapshot", source.servicesCalls)
	}
	if source.findCalls != 1 || source.lastFilter != filter || source.lastLimit != 5 || source.lastService != "" {
		t.Errorf("upstream query = calls %d, service %q, filter %q, limit %d; want the direct tags query",
			source.findCalls, source.lastService, source.lastFilter, source.lastLimit)
	}
}

func TestTracesWithTagsAppliesFlowFilter(t *testing.T) {
	api := newTestAPI(t, &fakeTraceSource{
		traces: []models.TraceDetail{
			fakeTrace("1111111111111111", "gateway", "POST /checkout", 120, false),
			fakeTrace("2222222222222222", "gateway", "POST /refund", 40, false),
			fakeTrace("3333333333333333", "gateway", "GET /health", 10, false),
		},
	}, fakeStatuses{})
	filter := `{"query.service_name":"gateway"}`

	for flow, wantTraceID := range map[string]string{"refund": "2222222222222222", "checkout": "1111111111111111"} {
		recorder := httptest.NewRecorder()
		target := "/api/traces?flow=" + flow + "&tags=" + url.QueryEscape(filter)
		api.traces(recorder, httptest.NewRequest(http.MethodGet, target, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("flow %q status = %d, want %d (body %q)", flow, recorder.Code, http.StatusOK, recorder.Body.String())
		}
		var summaries []models.TraceSummary
		if err := json.Unmarshal(recorder.Body.Bytes(), &summaries); err != nil {
			t.Fatalf("decode %s traces: %v", flow, err)
		}
		if len(summaries) != 1 || summaries[0].TraceID != wantTraceID {
			t.Fatalf("flow %q traces = %+v, want only %s", flow, summaries, wantTraceID)
		}
	}
}

func TestTracesFiltersSnapshotByServiceAndLimit(t *testing.T) {
	paymentCheckout := models.TraceDetail{
		TraceID:    "aaaaaaaaaaaaaaaa",
		DurationMs: 120,
		StartTime:  "2026-11-29T12:00:00Z",
		Spans: []models.Span{
			{SpanID: "1", ServiceName: "gateway", OperationName: "POST /checkout", StartTimeUnixNano: "1000000000", DurationMs: 120, Status: models.SpanStatusOK},
			{SpanID: "2", ParentSpanID: "1", ServiceName: "payment-service", OperationName: "POST /charge", StartTimeUnixNano: "1000000001", DurationMs: 50, Status: models.SpanStatusOK},
		},
	}
	api := newTestAPI(t, &fakeTraceSource{
		services: []string{"gateway", "payment-service"},
		traces: []models.TraceDetail{
			paymentCheckout,
			fakeTrace("bbbbbbbbbbbbbbbb", "gateway", "POST /checkout", 80, false),
			fakeTrace("cccccccccccccccc", "gateway", "GET /health", 10, false),
		},
	}, fakeStatuses{})

	recorder := httptest.NewRecorder()
	api.traces(recorder, httptest.NewRequest(http.MethodGet, "/api/traces?service=payment-service", nil))
	var filtered []models.TraceSummary
	if err := json.Unmarshal(recorder.Body.Bytes(), &filtered); err != nil {
		t.Fatalf("decode filtered traces: %v", err)
	}
	if len(filtered) != 1 || filtered[0].TraceID != paymentCheckout.TraceID {
		t.Fatalf("filtered traces = %+v, want only the payment checkout", filtered)
	}

	recorder = httptest.NewRecorder()
	api.traces(recorder, httptest.NewRequest(http.MethodGet, "/api/traces?limit=1", nil))
	var limited []models.TraceSummary
	if err := json.Unmarshal(recorder.Body.Bytes(), &limited); err != nil {
		t.Fatalf("decode limited traces: %v", err)
	}
	if len(limited) != 1 {
		t.Errorf("len(limited) = %d, want the snapshot truncated to limit=1", len(limited))
	}

	recorder = httptest.NewRecorder()
	api.traces(recorder, httptest.NewRequest(http.MethodGet, "/api/traces?service=inventory-service", nil))
	var unmatched []models.TraceSummary
	if err := json.Unmarshal(recorder.Body.Bytes(), &unmatched); err != nil {
		t.Fatalf("decode unmatched traces: %v", err)
	}
	if len(unmatched) != 0 {
		t.Errorf("unmatched traces = %+v, want an empty result", unmatched)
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
			name:    "scenario or seed checkout root span",
			summary: models.TraceSummary{RootService: "traceflow-api", RootOperation: "demo.checkout"},
			want:    true,
		},
		{
			name:    "simulator configuration request",
			summary: models.TraceSummary{RootService: "traceflow-api", RootOperation: "PUT /api/demo/config"},
			want:    false,
		},
		{
			name:    "scenario run request",
			summary: models.TraceSummary{RootService: "traceflow-api", RootOperation: "POST /api/demo/scenarios/slow-payment/run"},
			want:    false,
		},
		{
			name:    "seed request",
			summary: models.TraceSummary{RootService: "traceflow-api", RootOperation: "POST /api/demo/seed"},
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

func TestIsRefundTraceMatchesRefundRoots(t *testing.T) {
	tests := []struct {
		name    string
		summary models.TraceSummary
		want    bool
	}{
		{
			name:    "direct Gateway refund",
			summary: models.TraceSummary{RootService: "gateway", RootOperation: "POST /refund"},
			want:    true,
		},
		{
			name:    "API-triggered refund",
			summary: models.TraceSummary{RootService: "traceflow-api", RootOperation: "POST /api/demo/refund"},
			want:    true,
		},
		{
			name:    "refund root span",
			summary: models.TraceSummary{RootService: "traceflow-api", RootOperation: "demo.refund"},
			want:    true,
		},
		{
			name:    "direct Gateway checkout",
			summary: models.TraceSummary{RootService: "gateway", RootOperation: "POST /checkout"},
			want:    false,
		},
		{
			name:    "API-triggered checkout",
			summary: models.TraceSummary{RootService: "traceflow-api", RootOperation: "POST /api/demo/checkout"},
			want:    false,
		},
		{
			name:    "order refund service span is not a root",
			summary: models.TraceSummary{RootService: "order-service", RootOperation: "POST /refund"},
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
			if got := isRefundTrace(test.summary); got != test.want {
				t.Errorf("isRefundTrace() = %t, want %t", got, test.want)
			}
			if got := isDemoTrace(test.summary); got != (test.want || isCheckoutTrace(test.summary)) {
				t.Errorf("isDemoTrace() = %t, does not agree with the flow classifiers", got)
			}
		})
	}
}

type fakeConfigService struct {
	mu       sync.Mutex
	delayMs  int
	failure  bool
	failPost bool
}

func newFakeConfigService(t *testing.T, delayMs int, failure bool) (*fakeConfigService, string) {
	t.Helper()
	service := &fakeConfigService{delayMs: delayMs, failure: failure}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			service.mu.Lock()
			response := map[string]any{"delayMs": service.delayMs, "failure": service.failure}
			service.mu.Unlock()
			json.NewEncoder(w).Encode(response)
		case http.MethodPost:
			var update struct {
				DelayMs *int  `json:"delayMs"`
				Failure *bool `json:"failure"`
			}
			if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "invalid config"})
				return
			}
			service.mu.Lock()
			defer service.mu.Unlock()
			if service.failPost {
				w.WriteHeader(http.StatusInternalServerError)
				json.NewEncoder(w).Encode(map[string]string{"error": "simulated update failure"})
				return
			}
			if update.DelayMs != nil {
				service.delayMs = *update.DelayMs
			}
			if update.Failure != nil {
				service.failure = *update.Failure
			}
			json.NewEncoder(w).Encode(map[string]string{"status": "updated"})
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(server.Close)
	return service, server.URL
}

type demoConfigHarness struct {
	api       *API
	auth      *fakeConfigService
	payment   *fakeConfigService
	inventory *fakeConfigService
}

func newDemoConfigHarness(t *testing.T, authDelay int, authFailure bool, paymentDelay int, paymentFailure bool, inventoryDelay int) *demoConfigHarness {
	t.Helper()
	auth, authURL := newFakeConfigService(t, authDelay, authFailure)
	payment, paymentURL := newFakeConfigService(t, paymentDelay, paymentFailure)
	inventory, inventoryURL := newFakeConfigService(t, inventoryDelay, false)
	return &demoConfigHarness{
		api: &API{
			urls: ServiceURLs{
				Auth:      authURL,
				Payment:   paymentURL,
				Inventory: inventoryURL,
			},
			httpClient: &http.Client{Timeout: 2 * time.Second},
		},
		auth:      auth,
		payment:   payment,
		inventory: inventory,
	}
}

func (h *demoConfigHarness) snapshot() (int, bool, int, bool, int) {
	h.auth.mu.Lock()
	defer h.auth.mu.Unlock()
	h.payment.mu.Lock()
	defer h.payment.mu.Unlock()
	h.inventory.mu.Lock()
	defer h.inventory.mu.Unlock()
	return h.auth.delayMs, h.auth.failure, h.payment.delayMs, h.payment.failure, h.inventory.delayMs
}

func putDemoConfig(t *testing.T, api *API, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPut, "/api/demo/config", strings.NewReader(body))
	api.putDemoConfig(recorder, request)
	return recorder
}

func TestGetDemoConfigReadsAllSimulators(t *testing.T) {
	harness := newDemoConfigHarness(t, 500, true, 1500, false, 1000)

	recorder := httptest.NewRecorder()
	harness.api.getDemoConfig(recorder, httptest.NewRequest(http.MethodGet, "/api/demo/config", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	var config models.DemoConfig
	if err := json.Unmarshal(recorder.Body.Bytes(), &config); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	want := models.DemoConfig{
		Auth:      models.AuthConfig{DelayMs: 500, Failure: true},
		Payment:   models.PaymentConfig{DelayMs: 1500, Failure: false},
		Inventory: models.InventoryConfig{DelayMs: 1000},
	}
	if config != want {
		t.Errorf("config = %+v, want %+v", config, want)
	}
}

func TestPutDemoConfigUpdatesAllSimulators(t *testing.T) {
	harness := newDemoConfigHarness(t, 100, false, 0, false, 0)

	recorder := putDemoConfig(t, harness.api, `{
		"auth": {"delayMs": 1500, "failure": true},
		"payment": {"delayMs": 500, "failure": true},
		"inventory": {"delayMs": 1500}
	}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", recorder.Code, http.StatusOK, recorder.Body.String())
	}

	authDelay, authFailure, paymentDelay, paymentFailure, inventoryDelay := harness.snapshot()
	if authDelay != 1500 || !authFailure {
		t.Errorf("auth = %d/%t, want 1500/true", authDelay, authFailure)
	}
	if paymentDelay != 500 || !paymentFailure {
		t.Errorf("payment = %d/%t, want 500/true", paymentDelay, paymentFailure)
	}
	if inventoryDelay != 1500 {
		t.Errorf("inventory = %d, want 1500", inventoryDelay)
	}
}

func TestPutDemoConfigAcceptsThreeSecondAuthDelay(t *testing.T) {
	harness := newDemoConfigHarness(t, 100, false, 0, false, 0)

	recorder := putDemoConfig(t, harness.api, `{
		"auth": {"delayMs": 3000, "failure": false},
		"payment": {"delayMs": 0, "failure": false},
		"inventory": {"delayMs": 0}
	}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if authDelay, authFailure, _, _, _ := harness.snapshot(); authDelay != 3000 || authFailure {
		t.Errorf("auth = %d/%t, want 3000/false", authDelay, authFailure)
	}
}

func TestPutDemoConfigRejectsInvalidAuthDelay(t *testing.T) {
	harness := newDemoConfigHarness(t, 100, false, 0, false, 0)

	recorder := putDemoConfig(t, harness.api, `{
		"auth": {"delayMs": 250, "failure": false},
		"payment": {"delayMs": 0, "failure": false},
		"inventory": {"delayMs": 0}
	}`)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadRequest)
	}
	if !strings.Contains(recorder.Body.String(), "auth delay") {
		t.Errorf("body = %q, want an auth delay validation error", recorder.Body.String())
	}
	if authDelay, authFailure, _, _, _ := harness.snapshot(); authDelay != 100 || authFailure {
		t.Errorf("auth = %d/%t, want unchanged 100/false", authDelay, authFailure)
	}
}

func TestPutDemoConfigRollsBackAllAppliedUpdates(t *testing.T) {
	harness := newDemoConfigHarness(t, 500, true, 1500, true, 500)
	harness.inventory.failPost = true

	recorder := putDemoConfig(t, harness.api, `{
		"auth": {"delayMs": 0, "failure": false},
		"payment": {"delayMs": 0, "failure": false},
		"inventory": {"delayMs": 1500}
	}`)
	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d (body %q)", recorder.Code, http.StatusBadGateway, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "Inventory update failed") {
		t.Errorf("body = %q, want the failed Inventory update", recorder.Body.String())
	}

	authDelay, authFailure, paymentDelay, paymentFailure, inventoryDelay := harness.snapshot()
	if authDelay != 500 || !authFailure {
		t.Errorf("auth = %d/%t, want restored 500/true", authDelay, authFailure)
	}
	if paymentDelay != 1500 || !paymentFailure {
		t.Errorf("payment = %d/%t, want restored 1500/true", paymentDelay, paymentFailure)
	}
	if inventoryDelay != 500 {
		t.Errorf("inventory = %d, want unchanged 500", inventoryDelay)
	}
}
