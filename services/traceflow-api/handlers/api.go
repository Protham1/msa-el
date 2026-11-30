package handlers

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"traceflow/traceflow-api/jaeger"
	"traceflow/traceflow-api/models"
	"traceflow/traceflow-api/probe"
)

const (
	defaultTraceLimit  = 20
	overviewTraceLimit = 1000
	defaultSnapshotTTL = 2 * time.Second
	maxRequestBody     = 1 << 20
	recentErrorWindow  = 5 * time.Minute
)

// ServiceURLs holds the base URLs of the services the API talks to.
type ServiceURLs struct {
	Gateway   string
	Auth      string
	Order     string
	Payment   string
	Inventory string
}

// traceSource is the subset of the Jaeger client used by the handlers.
type traceSource interface {
	Services(ctx context.Context) ([]string, error)
	FindTraces(ctx context.Context, service, filter string, limit int) ([]models.TraceDetail, error)
	Trace(ctx context.Context, traceID string) (models.TraceDetail, error)
}

// statusReporter is implemented by probe.Prober. Tests inject fakes.
type statusReporter interface {
	Probe(ctx context.Context) map[string]string
}

// serviceTarget is one service known to the demo. Address is empty for the
// API itself, which is always considered reachable while it serves requests.
type serviceTarget struct {
	name    string
	address string
	self    bool
}

// demoSnapshot is the shared read-only view of the latest demo traffic,
// covering both checkout and refund traces. overview, services, dependencies,
// and unfiltered trace searches all read the same snapshot so their counts and
// latencies agree.
type demoSnapshot struct {
	serviceNames []string
	traces       []models.TraceDetail
	summaries    []models.TraceSummary
	statuses     map[string]string
	fetchedCount int
}

type API struct {
	jaeger     traceSource
	urls       ServiceURLs
	httpClient *http.Client

	targets  []serviceTarget
	statuses statusReporter

	snapshotMu  sync.Mutex
	snapshotTTL time.Duration
	snapshotAt  time.Time
	snapshot    *demoSnapshot

	trafficMu sync.Mutex
	traffic   *trafficController
}

func New(client *jaeger.Client, urls ServiceURLs, httpClient *http.Client) (*API, error) {
	targets, normalized, err := serviceTargets(urls)
	if err != nil {
		return nil, err
	}
	api := &API{
		jaeger:      client,
		urls:        normalized,
		httpClient:  httpClient,
		targets:     targets,
		statuses:    probe.New(probeTargets(targets), probe.DefaultTimeout, probe.DefaultCacheTTL),
		snapshotTTL: defaultSnapshotTTL,
	}
	api.traffic = newTrafficController(api.performCheckout)
	return api, nil
}

func serviceTargets(urls ServiceURLs) ([]serviceTarget, ServiceURLs, error) {
	normalized := ServiceURLs{
		Gateway:   strings.TrimRight(urls.Gateway, "/"),
		Auth:      strings.TrimRight(urls.Auth, "/"),
		Order:     strings.TrimRight(urls.Order, "/"),
		Payment:   strings.TrimRight(urls.Payment, "/"),
		Inventory: strings.TrimRight(urls.Inventory, "/"),
	}
	definitions := []struct {
		name string
		url  string
		self bool
	}{
		{name: "traceflow-api", self: true},
		{name: "gateway", url: normalized.Gateway},
		{name: "auth-service", url: normalized.Auth},
		{name: "order-service", url: normalized.Order},
		{name: "payment-service", url: normalized.Payment},
		{name: "inventory-service", url: normalized.Inventory},
	}
	targets := make([]serviceTarget, 0, len(definitions))
	for _, definition := range definitions {
		target := serviceTarget{name: definition.name, self: definition.self}
		if !definition.self {
			address, err := probe.AddressFromURL(definition.url)
			if err != nil {
				return nil, ServiceURLs{}, err
			}
			target.address = address
		}
		targets = append(targets, target)
	}
	return targets, normalized, nil
}

func probeTargets(targets []serviceTarget) []probe.Target {
	result := make([]probe.Target, 0, len(targets))
	for _, target := range targets {
		if target.self {
			continue
		}
		result = append(result, probe.Target{Name: target.name, Address: target.address})
	}
	return result
}

func (a *API) Handler(allowedOrigins []string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", a.health)
	mux.HandleFunc("GET /api/overview", a.overview)
	mux.HandleFunc("GET /api/services", a.services)
	mux.HandleFunc("GET /api/traces", a.traces)
	mux.HandleFunc("GET /api/traces/{traceID}", a.trace)
	mux.HandleFunc("GET /api/dependencies", a.dependencies)
	mux.HandleFunc("POST /api/demo/checkout", a.checkout)
	mux.HandleFunc("POST /api/demo/refund", a.refund)
	mux.HandleFunc("GET /api/demo/config", a.getDemoConfig)
	mux.HandleFunc("PUT /api/demo/config", a.putDemoConfig)
	mux.HandleFunc("GET /api/demo/scenarios", a.scenarios)
	mux.HandleFunc("POST /api/demo/scenarios/{scenarioID}/run", a.runScenario)
	mux.HandleFunc("POST /api/demo/seed", a.seed)
	mux.HandleFunc("POST /api/demo/traffic", a.startTraffic)
	mux.HandleFunc("GET /api/demo/traffic", a.getTraffic)
	mux.HandleFunc("DELETE /api/demo/traffic", a.stopTraffic)

	return cors(mux, allowedOrigins)
}

func (a *API) health(w http.ResponseWriter, r *http.Request) {
	_, err := a.jaeger.Services(r.Context())
	if err != nil {
		log.Printf("health check: Jaeger unavailable: %v", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status":          "degraded",
			"service":         "traceflow-api",
			"jaegerReachable": false,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":          "ok",
		"service":         "traceflow-api",
		"jaegerReachable": true,
	})
}

func (a *API) services(w http.ResponseWriter, r *http.Request) {
	snapshot, err := a.loadSnapshot(r.Context())
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	nodes := a.canonicalNodes(snapshot.statuses)
	observed, _ := jaeger.DependenciesFromTraces(snapshot.traces)
	nodes = mergeObservedNodes(nodes, observed, snapshot.statuses)
	known := make(map[string]struct{}, len(nodes))
	for _, node := range nodes {
		known[node.ID] = struct{}{}
	}
	for _, name := range snapshot.serviceNames {
		if name == "" || strings.EqualFold(name, "jaeger") {
			continue
		}
		if _, exists := known[name]; exists {
			continue
		}
		nodes = append(nodes, models.ServiceNode{
			ID:     name,
			Name:   name,
			Status: statusFor(snapshot.statuses, name),
		})
		known[name] = struct{}{}
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	writeJSON(w, http.StatusOK, nodes)
}

func (a *API) serviceStatuses(ctx context.Context) map[string]string {
	statuses := make(map[string]string, len(a.targets))
	if a.statuses != nil {
		for name, status := range a.statuses.Probe(ctx) {
			statuses[name] = status
		}
	}
	for _, target := range a.targets {
		if target.self {
			statuses[target.name] = probe.StatusHealthy
		}
	}
	return statuses
}

func (a *API) canonicalNodes(statuses map[string]string) []models.ServiceNode {
	nodes := make([]models.ServiceNode, 0, len(a.targets))
	for _, target := range a.targets {
		nodes = append(nodes, models.ServiceNode{
			ID:     target.name,
			Name:   target.name,
			Status: statusFor(statuses, target.name),
		})
	}
	return nodes
}

func statusFor(statuses map[string]string, name string) string {
	if status := statuses[name]; status != "" {
		return status
	}
	return "unknown"
}

// loadSnapshot returns the shared demo snapshot of checkout and refund traces,
// refreshing it at most once per TTL. Refreshes are serialized so concurrent
// requests share one upstream fan-out, and errors are never cached so the next
// request retries. A zero TTL (used by tests that construct API directly)
// disables caching.
func (a *API) loadSnapshot(ctx context.Context) (*demoSnapshot, error) {
	a.snapshotMu.Lock()
	defer a.snapshotMu.Unlock()

	if a.snapshot != nil && a.snapshotTTL > 0 && time.Since(a.snapshotAt) < a.snapshotTTL {
		return a.snapshot, nil
	}

	names, err := a.jaeger.Services(ctx)
	if err != nil {
		return nil, err
	}
	found, err := a.jaeger.FindTraces(ctx, "", "", overviewTraceLimit)
	if err != nil {
		return nil, err
	}

	snapshot := &demoSnapshot{
		serviceNames: applicationServiceNames(names),
		traces:       make([]models.TraceDetail, 0, len(found)),
		summaries:    make([]models.TraceSummary, 0, len(found)),
		statuses:     a.serviceStatuses(ctx),
		fetchedCount: len(found),
	}
	for _, item := range found {
		summary := jaeger.Summarize(item)
		if !isDemoTrace(summary) {
			continue
		}
		snapshot.traces = append(snapshot.traces, item)
		snapshot.summaries = append(snapshot.summaries, summary)
	}

	a.snapshot = snapshot
	a.snapshotAt = time.Now()
	return snapshot, nil
}

func (a *API) traces(w http.ResponseWriter, r *http.Request) {
	limit := defaultTraceLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > jaeger.MaxSearchDepth() {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be between 1 and 1000"})
			return
		}
		limit = parsed
	}

	filter := r.URL.Query().Get("tags")
	if filter != "" && !json.Valid([]byte(filter)) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "tags must be a Jaeger v3 structured filter encoded as JSON"})
		return
	}
	flow := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("flow")))
	if flow == "" {
		flow = "all"
	}
	if flow != "all" && flow != "checkout" && flow != "refund" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "flow must be checkout, refund, or all"})
		return
	}
	service := r.URL.Query().Get("service")
	if strings.EqualFold(service, "jaeger") {
		writeJSON(w, http.StatusOK, []models.TraceSummary{})
		return
	}

	// Structured filters are expressions Jaeger evaluates upstream, so they
	// keep the direct query path and the documented tags semantics.
	if filter != "" {
		found, err := a.jaeger.FindTraces(r.Context(), service, filter, limit)
		if err != nil {
			writeUpstreamError(w, err)
			return
		}
		summaries := make([]models.TraceSummary, 0, len(found))
		for _, item := range found {
			summary := jaeger.Summarize(item)
			if !matchesFlow(summary, flow) {
				continue
			}
			summaries = append(summaries, summary)
		}
		writeJSON(w, http.StatusOK, summaries)
		return
	}

	snapshot, err := a.loadSnapshot(r.Context())
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	summaries := make([]models.TraceSummary, 0, limit)
	for _, summary := range snapshot.summaries {
		if !matchesFlow(summary, flow) || !summaryMatchesService(summary, service) {
			continue
		}
		summaries = append(summaries, summary)
		if len(summaries) == limit {
			break
		}
	}
	writeJSON(w, http.StatusOK, summaries)
}

// matchesFlow applies the trace search flow filter to a summary. "all" keeps
// every demo trace, while the named values keep one demo flow.
func matchesFlow(summary models.TraceSummary, flow string) bool {
	switch flow {
	case "checkout":
		return isCheckoutTrace(summary)
	case "refund":
		return isRefundTrace(summary)
	default:
		return isDemoTrace(summary)
	}
}

// summaryMatchesService applies the trace search service filter to a snapshot
// summary. The filter matches root or member services by equality or substring.
func summaryMatchesService(summary models.TraceSummary, service string) bool {
	if service == "" {
		return true
	}
	filter := strings.ToLower(service)
	if strings.Contains(strings.ToLower(summary.RootService), filter) {
		return true
	}
	for _, name := range summary.ServiceNames {
		if strings.Contains(strings.ToLower(name), filter) {
			return true
		}
	}
	return false
}

func (a *API) trace(w http.ResponseWriter, r *http.Request) {
	traceID := r.PathValue("traceID")
	if !validTraceID(traceID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "trace ID must be 16 or 32 hexadecimal characters"})
		return
	}
	item, err := a.jaeger.Trace(r.Context(), traceID)
	if err != nil {
		if errors.Is(err, jaeger.ErrTraceNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "trace not found"})
			return
		}
		writeUpstreamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (a *API) overview(w http.ResponseWriter, r *http.Request) {
	snapshot, err := a.loadSnapshot(r.Context())
	if err != nil {
		writeUpstreamError(w, err)
		return
	}

	// Checkout metrics stay comparable to the ledger's checkout story. Refund
	// traces remain in RecentTraces below so the new flow appears immediately,
	// but they do not change the checkout sample or its percentiles.
	durations := make([]float64, 0, len(snapshot.summaries))
	var durationTotal float64
	errorCount := 0
	for _, summary := range snapshot.summaries {
		if !isCheckoutTrace(summary) {
			continue
		}
		durations = append(durations, summary.DurationMs)
		durationTotal += summary.DurationMs
		if summary.HasError {
			errorCount++
		}
	}
	sort.Float64s(durations)
	sampleCount := len(durations)
	// The upstream query is capped, so a full page may hide additional
	// checkout traces even when few of the returned traces were checkout.
	partial := snapshot.fetchedCount >= overviewTraceLimit

	result := models.Overview{
		ServiceCount:   len(snapshot.serviceNames),
		RecentTraces:   snapshot.summaries,
		SampleCount:    sampleCount,
		MetricsPartial: partial,
	}
	result.ErrorCount = &errorCount
	if !partial {
		total := sampleCount
		result.TotalTraces = &total
	}
	if sampleCount > 0 {
		average := durationTotal / float64(sampleCount)
		rate := float64(errorCount) / float64(sampleCount)
		p50 := nearestRankDuration(durations, 50)
		p95 := nearestRankDuration(durations, 95)
		result.AverageDurationMs = &average
		result.ErrorRate = &rate
		result.P50DurationMs = &p50
		result.P95DurationMs = &p95
	}
	if len(result.RecentTraces) > defaultTraceLimit {
		result.RecentTraces = result.RecentTraces[:defaultTraceLimit]
	}
	writeJSON(w, http.StatusOK, result)
}

// nearestRankDuration returns the nearest-rank percentile of ascending
// durations: index = ceil(p/100*n)-1, clamped to the slice bounds.
func nearestRankDuration(durations []float64, percentile float64) float64 {
	if len(durations) == 0 {
		return 0
	}
	index := int(math.Ceil(percentile/100*float64(len(durations)))) - 1
	if index < 0 {
		index = 0
	}
	if index >= len(durations) {
		index = len(durations) - 1
	}
	return durations[index]
}

func (a *API) dependencies(w http.ResponseWriter, r *http.Request) {
	snapshot, err := a.loadSnapshot(r.Context())
	if err != nil {
		writeUpstreamError(w, err)
		return
	}

	statuses := a.serviceStatuses(r.Context())
	nodes := a.canonicalNodes(statuses)
	if len(checkoutTraces) > 0 {
		observedNodes, edges := jaeger.DependenciesFromTraces(checkoutTraces)
		nodes = mergeObservedNodes(nodes, observedNodes, statuses)
		recentTraces := tracesStartedSince(checkoutTraces, time.Now().UTC())
		nodes = mergeRecentServiceMetrics(nodes, jaeger.ServiceTraceMetricsFromTraces(recentTraces))
		writeJSON(w, http.StatusOK, models.Dependencies{
			DataSource:         "telemetry",
			ErrorWindowSeconds: int(recentErrorWindow.Seconds()),
			Nodes:              nodes,
			Edges:              edges,
		})
		return
	}

	writeJSON(w, http.StatusOK, models.Dependencies{
		DataSource:         "static",
		Message:            "Awaiting checkout trace data",
		ErrorWindowSeconds: int(recentErrorWindow.Seconds()),
		Nodes:              nodes,
		Edges:              staticDependencyEdges(),
	})
}

func tracesStartedSince(traces []models.TraceDetail, now time.Time) []models.TraceDetail {
	recent := make([]models.TraceDetail, 0, len(traces))
	now = now.UTC()
	since := now.Add(-recentErrorWindow)
	for _, trace := range traces {
		startedAt, err := time.Parse(time.RFC3339Nano, trace.StartTime)
		if err != nil || startedAt.Before(since) || startedAt.After(now) {
			continue
		}
		recent = append(recent, trace)
	}
	return recent
}

func mergeRecentServiceMetrics(nodes []models.ServiceNode, metrics map[string]jaeger.ServiceTraceMetrics) []models.ServiceNode {
	for i := range nodes {
		metric, exists := metrics[nodes[i].ID]
		if !exists {
			continue
		}
		requestCount := metric.RequestCount
		errorCount := metric.ErrorCount
		errorRate := metric.ErrorRate
		nodes[i].RecentRequestCount = &requestCount
		nodes[i].RecentErrorCount = &errorCount
		nodes[i].RecentErrorRate = &errorRate
	}
	return nodes
}

// mergeObservedNodes keeps the canonical service set stable and layers the
// metrics observed in telemetry onto it. Services that appear in traces but
// not in the canonical set are appended with their probe status.
func mergeObservedNodes(canonical, observed []models.ServiceNode, statuses map[string]string) []models.ServiceNode {
	index := make(map[string]int, len(canonical))
	for i, node := range canonical {
		index[node.ID] = i
	}
	for _, node := range observed {
		if i, exists := index[node.ID]; exists {
			canonical[i].AverageLatencyMs = node.AverageLatencyMs
			canonical[i].RequestCount = node.RequestCount
			continue
		}
		node.Status = statusFor(statuses, node.ID)
		canonical = append(canonical, node)
		index[node.ID] = len(canonical) - 1
	}
	sort.Slice(canonical, func(i, j int) bool { return canonical[i].ID < canonical[j].ID })
	return canonical
}

func staticDependencyEdges() []models.DependencyEdge {
	return []models.DependencyEdge{
		{ID: "traceflow-api-gateway", Source: "traceflow-api", Target: "gateway"},
		{ID: "gateway-auth-service", Source: "gateway", Target: "auth-service"},
		{ID: "gateway-order-service", Source: "gateway", Target: "order-service"},
		{ID: "order-service-payment-service", Source: "order-service", Target: "payment-service"},
		{ID: "order-service-inventory-service", Source: "order-service", Target: "inventory-service"},
	}
}

func isCheckoutTrace(summary models.TraceSummary) bool {
	operation := strings.ToLower(summary.RootOperation)
	switch summary.RootService {
	case "gateway":
		return strings.Contains(operation, "checkout")
	case "traceflow-api":
		return strings.Contains(operation, "demo/checkout") || strings.Contains(operation, "demo.checkout")
	default:
		return false
	}
}

func isRefundTrace(summary models.TraceSummary) bool {
	operation := strings.ToLower(summary.RootOperation)
	switch summary.RootService {
	case "gateway":
		return strings.Contains(operation, "refund")
	case "traceflow-api":
		return strings.Contains(operation, "demo/refund") || strings.Contains(operation, "demo.refund")
	default:
		return false
	}
}

// isDemoTrace reports whether a trace belongs to one of the traced demo flows
// the explorer and snapshot keep.
func isDemoTrace(summary models.TraceSummary) bool {
	return isCheckoutTrace(summary) || isRefundTrace(summary)
}

func (a *API) checkout(w http.ResponseWriter, r *http.Request) {
	result, err := a.performCheckout(r.Context(), "", "")
	if err != nil {
		log.Printf("demo checkout: %v", err)
		message := result.Error
		if message == "" {
			message = "checkout failed"
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": message})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// performCheckout calls the Gateway and maps its response into a
// CheckoutResult. A manual checkout already runs inside a server span, so that
// span is reused and tagged. Scenario and seed runs have no incoming span, so
// they get their own root demo.checkout trace that the UI can compare.
func (a *API) performCheckout(ctx context.Context, scenario, phase string) (models.CheckoutResult, error) {
	span := trace.SpanFromContext(ctx)
	if !span.SpanContext().IsValid() {
		ctx, span = otel.Tracer("traceflow-api").Start(ctx, "demo.checkout")
		defer span.End()
	}

	attributes := []attribute.KeyValue{attribute.String("demo.scenario", scenario)}
	if phase != "" {
		attributes = append(attributes, attribute.String("demo.phase", phase))
	}
	span.SetAttributes(attributes...)

	fail := func(result models.CheckoutResult, err error) (models.CheckoutResult, error) {
		span.SetAttributes(
			attribute.Bool("demo.checkout.success", false),
			attribute.Int("demo.checkout.gateway_status", result.GatewayStatusCode),
		)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return result, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.urls.Gateway+"/checkout", nil)
	if err != nil {
		return fail(models.CheckoutResult{Error: "could not create Gateway request"}, err)
	}
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return fail(models.CheckoutResult{Error: "Gateway service unavailable"}, err)
	}
	defer resp.Body.Close()

	result := models.CheckoutResult{
		Success:           resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices,
		GatewayStatusCode: resp.StatusCode,
		TraceID:           traceIDFromContext(ctx),
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRequestBody))
	if err != nil {
		return fail(models.CheckoutResult{
			GatewayStatusCode: resp.StatusCode,
			TraceID:           traceIDFromContext(ctx),
			Error:             "could not read Gateway response",
		}, err)
	}
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &result.GatewayResponse); err != nil {
			result.GatewayResponse = string(body)
		}
	}

	span.SetAttributes(
		attribute.Bool("demo.checkout.success", result.Success),
		attribute.Int("demo.checkout.gateway_status", resp.StatusCode),
	)
	if result.Success {
		result.Message = "checkout completed"
		return result, nil
	}

	result.Error = "checkout failed"
	err = fmt.Errorf("checkout failed with Gateway status %d", resp.StatusCode)
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
	return result, nil
}

func (a *API) refund(w http.ResponseWriter, r *http.Request) {
	result, err := a.performRefund(r.Context(), "refund", "")
	if err != nil {
		log.Printf("demo refund: %v", err)
		message := result.Error
		if message == "" {
			message = "refund failed"
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": message})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// performRefund calls the Gateway refund endpoint and maps its response into a
// CheckoutResult. A manual refund already runs inside a server span, so that
// span is reused and tagged. Calls without an incoming span get their own root
// demo.refund trace that the UI can compare.
func (a *API) performRefund(ctx context.Context, scenario, phase string) (models.CheckoutResult, error) {
	span := trace.SpanFromContext(ctx)
	if !span.SpanContext().IsValid() {
		ctx, span = otel.Tracer("traceflow-api").Start(ctx, "demo.refund")
		defer span.End()
	}

	attributes := []attribute.KeyValue{attribute.String("demo.scenario", scenario)}
	if phase != "" {
		attributes = append(attributes, attribute.String("demo.phase", phase))
	}
	span.SetAttributes(attributes...)

	fail := func(result models.CheckoutResult, err error) (models.CheckoutResult, error) {
		span.SetAttributes(
			attribute.Bool("demo.refund.success", false),
			attribute.Int("demo.refund.gateway_status", result.GatewayStatusCode),
		)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return result, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.urls.Gateway+"/refund", nil)
	if err != nil {
		return fail(models.CheckoutResult{Error: "could not create Gateway request"}, err)
	}
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return fail(models.CheckoutResult{Error: "Gateway service unavailable"}, err)
	}
	defer resp.Body.Close()

	result := models.CheckoutResult{
		Success:           resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices,
		GatewayStatusCode: resp.StatusCode,
		TraceID:           traceIDFromContext(ctx),
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRequestBody))
	if err != nil {
		return fail(models.CheckoutResult{
			GatewayStatusCode: resp.StatusCode,
			TraceID:           traceIDFromContext(ctx),
			Error:             "could not read Gateway response",
		}, err)
	}
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &result.GatewayResponse); err != nil {
			result.GatewayResponse = string(body)
		}
	}

	span.SetAttributes(
		attribute.Bool("demo.refund.success", result.Success),
		attribute.Int("demo.refund.gateway_status", resp.StatusCode),
	)
	if result.Success {
		result.Message = "refund completed"
		return result, nil
	}

	result.Error = "refund failed"
	err = fmt.Errorf("refund failed with Gateway status %d", resp.StatusCode)
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
	return result, nil
}

// demoConfigUpdate is one service configuration change in a multi-service
// update. restore builds the payload that puts the service back to the
// configuration captured before the update started.
type demoConfigUpdate struct {
	service  string
	endpoint string
	payload  any
	restore  func(models.DemoConfig) any
}

func (a *API) getDemoConfig(w http.ResponseWriter, r *http.Request) {
	config, err := a.readDemoConfig(r.Context())
	if err != nil {
		log.Printf("read demo config: %v", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, config)
}

func (a *API) putDemoConfig(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Auth *struct {
			DelayMs *int  `json:"delayMs"`
			Failure *bool `json:"failure"`
		} `json:"auth"`
		Payment *struct {
			DelayMs *int  `json:"delayMs"`
			Failure *bool `json:"failure"`
		} `json:"payment"`
		Inventory *struct {
			DelayMs *int `json:"delayMs"`
		} `json:"inventory"`
	}
	decoder := json.NewDecoder(io.LimitReader(r.Body, maxRequestBody))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid simulator configuration"})
		return
	}
	if err := ensureJSONEOF(decoder); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "request must contain one JSON object"})
		return
	}
	if input.Auth == nil || input.Auth.DelayMs == nil || input.Auth.Failure == nil ||
		input.Payment == nil || input.Payment.DelayMs == nil || input.Payment.Failure == nil ||
		input.Inventory == nil || input.Inventory.DelayMs == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "auth.delayMs, auth.failure, payment.delayMs, payment.failure, and inventory.delayMs are required",
		})
		return
	}
	if !oneOf(*input.Auth.DelayMs, 0, 100, 500, 1500, 3000) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "auth delay must be 0, 100, 500, 1500, or 3000 ms"})
		return
	}
	if !oneOf(*input.Payment.DelayMs, 0, 500, 1500, 3000) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "payment delay must be 0, 500, 1500, or 3000 ms"})
		return
	}
	if !oneOf(*input.Inventory.DelayMs, 0, 500, 1500) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "inventory delay must be 0, 500, or 1500 ms"})
		return
	}

	previous, err := a.readDemoConfig(r.Context())
	if err != nil {
		log.Printf("read demo config before update: %v", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}

	config := models.DemoConfig{
		Auth:      models.AuthConfig{DelayMs: *input.Auth.DelayMs, Failure: *input.Auth.Failure},
		Payment:   models.PaymentConfig{DelayMs: *input.Payment.DelayMs, Failure: *input.Payment.Failure},
		Inventory: models.InventoryConfig{DelayMs: *input.Inventory.DelayMs},
	}
	if err := a.applyDemoConfig(r.Context(), config, previous); err != nil {
		log.Printf("update demo config: %v", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"error": fmt.Sprintf("could not update simulator configuration: %v", err),
		})
		return
	}
	writeJSON(w, http.StatusOK, config)
}

// applyDemoConfig applies a full simulator configuration, restoring the
// previous config if any service update fails.
func (a *API) applyDemoConfig(ctx context.Context, config, previous models.DemoConfig) error {
	return a.applyDemoConfigUpdates(ctx, a.demoConfigUpdates(config), previous)
}

// demoConfigUpdates builds one update per simulator so scenario presets and
// manual configuration changes share the same apply and rollback path.
func (a *API) demoConfigUpdates(config models.DemoConfig) []demoConfigUpdate {
	return []demoConfigUpdate{
		{
			service:  "Auth",
			endpoint: a.urls.Auth + "/config",
			payload:  map[string]any{"delayMs": config.Auth.DelayMs, "failure": config.Auth.Failure},
			restore: func(previous models.DemoConfig) any {
				return map[string]any{"delayMs": previous.Auth.DelayMs, "failure": previous.Auth.Failure}
			},
		},
		{
			service:  "Payment",
			endpoint: a.urls.Payment + "/config",
			payload:  map[string]any{"delayMs": config.Payment.DelayMs, "failure": config.Payment.Failure},
			restore: func(previous models.DemoConfig) any {
				return map[string]any{"delayMs": previous.Payment.DelayMs, "failure": previous.Payment.Failure}
			},
		},
		{
			service:  "Inventory",
			endpoint: a.urls.Inventory + "/config",
			payload:  map[string]any{"delayMs": config.Inventory.DelayMs},
			restore: func(previous models.DemoConfig) any {
				return map[string]any{"delayMs": previous.Inventory.DelayMs}
			},
		},
	}
}

// applyDemoConfigUpdates applies each update in order. If one fails, every
// update that already succeeded is restored to the matching previous config.
func (a *API) applyDemoConfigUpdates(ctx context.Context, updates []demoConfigUpdate, previous models.DemoConfig) error {
	applied := make([]demoConfigUpdate, 0, len(updates))
	for _, update := range updates {
		if err := a.postServiceJSON(ctx, update.endpoint, update.payload); err != nil {
			if rollbackErr := a.restoreDemoConfig(ctx, applied, previous); rollbackErr != nil {
				return fmt.Errorf("%s update failed (%v); restoring previous configuration also failed (%v)", update.service, err, rollbackErr)
			}
			return fmt.Errorf("%s update failed: %w", update.service, err)
		}
		applied = append(applied, update)
	}
	return nil
}

// restoreDemoConfig rolls back applied updates in reverse order and reports
// every service that could not be restored.
func (a *API) restoreDemoConfig(ctx context.Context, applied []demoConfigUpdate, previous models.DemoConfig) error {
	var failures []string
	for i := len(applied) - 1; i >= 0; i-- {
		update := applied[i]
		if err := a.postServiceJSON(ctx, update.endpoint, update.restore(previous)); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", update.service, err))
		}
	}
	if len(failures) > 0 {
		return errors.New(strings.Join(failures, "; "))
	}
	return nil
}

func (a *API) readDemoConfig(ctx context.Context) (models.DemoConfig, error) {
	var config models.DemoConfig
	if err := a.getServiceJSON(ctx, a.urls.Auth+"/config", &config.Auth); err != nil {
		return config, fmt.Errorf("read Auth configuration: %w", err)
	}
	if err := a.getServiceJSON(ctx, a.urls.Payment+"/config", &config.Payment); err != nil {
		return config, fmt.Errorf("read Payment configuration: %w", err)
	}
	if err := a.getServiceJSON(ctx, a.urls.Inventory+"/config", &config.Inventory); err != nil {
		return config, fmt.Errorf("read Inventory configuration: %w", err)
	}
	return config, nil
}

func (a *API) getServiceJSON(ctx context.Context, endpoint string, target any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	return a.doServiceJSON(req, target)
}

func (a *API) postServiceJSON(ctx context.Context, endpoint string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return a.doServiceJSON(req, nil)
}

func (a *API) doServiceJSON(req *http.Request, target any) error {
	req.Header.Set("Accept", "application/json")
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("service request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRequestBody))
	if err != nil {
		return fmt.Errorf("read service response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("service returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if target == nil {
		return nil
	}
	if err := json.Unmarshal(body, target); err != nil {
		return fmt.Errorf("decode service response: %w", err)
	}
	return nil
}

func writeUpstreamError(w http.ResponseWriter, err error) {
	log.Printf("Jaeger query failed: %v", err)
	status := http.StatusBadGateway
	var upstream *jaeger.UpstreamError
	if errors.As(err, &upstream) && upstream.StatusCode == http.StatusServiceUnavailable {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("write JSON response failed: %v", err)
	}
}

func validTraceID(value string) bool {
	if len(value) != 16 && len(value) != 32 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func traceIDFromContext(ctx context.Context) string {
	spanContext := trace.SpanFromContext(ctx).SpanContext()
	if !spanContext.IsValid() {
		return ""
	}
	return spanContext.TraceID().String()
}

func oneOf(value int, allowed ...int) bool {
	for _, candidate := range allowed {
		if value == candidate {
			return true
		}
	}
	return false
}

func ensureJSONEOF(decoder *json.Decoder) error {
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing data")
	}
	return nil
}

func cors(next http.Handler, allowedOrigins []string) http.Handler {
	allowed := make(map[string]struct{}, len(allowedOrigins))
	for _, origin := range allowedOrigins {
		allowed[strings.TrimSpace(origin)] = struct{}{}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if _, ok := allowed[origin]; ok && origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func ParseAllowedOrigins(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return []string{"http://localhost:5173", "http://127.0.0.1:5173"}
	}
	parts := strings.Split(raw, ",")
	origins := make([]string, 0, len(parts))
	for _, origin := range parts {
		if trimmed := strings.TrimSpace(origin); trimmed != "" {
			origins = append(origins, trimmed)
		}
	}
	return origins
}

func applicationServiceNames(names []string) []string {
	filtered := make([]string, 0, len(names))
	for _, name := range names {
		if name != "" && !strings.EqualFold(name, "jaeger") {
			filtered = append(filtered, name)
		}
	}
	return filtered
}

func ValidateServiceURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return fmt.Errorf("invalid service URL %q", raw)
	}
	return nil
}
