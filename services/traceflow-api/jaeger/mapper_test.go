package jaeger

import (
	"encoding/json"
	"testing"

	"traceflow/traceflow-api/models"
)

func TestMapTraceDataGroupsResourcesAndDerivesRootAndErrors(t *testing.T) {
	payload := `{
	  "result": {
	    "resourceSpans": [
	      {
	        "resource": {"attributes":[{"key":"service.name","value":{"stringValue":"payment-service"}}]},
	        "scopeSpans": [{"spans":[{
	          "traceId":"0123456789abcdef0123456789abcdef",
	          "spanId":"2222222222222222",
	          "parentSpanId":"1111111111111111",
	          "name":"payment.charge",
	          "startTimeUnixNano":"2000000",
	          "endTimeUnixNano":"6000000",
	          "status":{"code":2,"message":"payment failed"},
	          "attributes":[{"key":"http.response.status_code","value":{"intValue":"500"}}],
	          "events":[{"name":"exception","timeUnixNano":"3000000","attributes":[
	            {"key":"exception.message","value":{"stringValue":"declined"}}
	          ]}]
	        }]}]
	      },
	      {
	        "resource": {"attributes":[{"key":"service.name","value":{"stringValue":"gateway"}}]},
	        "scopeSpans": [{"spans":[{
	          "traceId":"0123456789abcdef0123456789abcdef",
	          "spanId":"1111111111111111",
	          "name":"POST /checkout",
	          "startTimeUnixNano":"1000000",
	          "endTimeUnixNano":"6000000",
	          "status":{"code":1}
	        }]}]
	      }
	    ]
	  }
	}`

	var response traceEnvelope
	if err := json.Unmarshal([]byte(payload), &response); err != nil {
		t.Fatal(err)
	}
	traces, err := mapTraceData(response.Result)
	if err != nil {
		t.Fatal(err)
	}
	if len(traces) != 1 {
		t.Fatalf("got %d traces, want 1", len(traces))
	}

	trace := traces[0]
	if trace.DurationMs != 5 {
		t.Errorf("duration = %v ms, want 5", trace.DurationMs)
	}
	if len(trace.Spans) != 2 {
		t.Fatalf("got %d spans, want 2", len(trace.Spans))
	}
	summary := Summarize(trace)
	if summary.RootOperation != "POST /checkout" || summary.RootService != "gateway" {
		t.Errorf("root = %s/%s, want POST /checkout/gateway", summary.RootOperation, summary.RootService)
	}
	if !summary.HasError {
		t.Error("summary did not identify the failed Payment span")
	}
	if summary.SpanCount != 2 || len(summary.ServiceNames) != 2 {
		t.Errorf("summary counts = %d spans, %d services", summary.SpanCount, len(summary.ServiceNames))
	}

	var payment models.Span
	for _, span := range trace.Spans {
		if span.ServiceName == "payment-service" {
			payment = span
		}
	}
	if payment.Status != models.SpanStatusError {
		t.Errorf("Payment status = %q, want error", payment.Status)
	}
	if payment.Attributes["http.response.status_code"] != json.Number("500") {
		t.Errorf("Payment HTTP status attribute = %#v", payment.Attributes["http.response.status_code"])
	}
	if len(payment.Events) != 1 || payment.Events[0].Name != "exception" {
		t.Errorf("Payment events = %#v", payment.Events)
	}
}

func TestMapTraceDataUsesAttributesForErrorStatus(t *testing.T) {
	payload := `{
	  "resourceSpans":[{
	    "resource":{"attributes":[{"key":"service.name","value":{"stringValue":"gateway"}}]},
	    "scopeSpans":[{"spans":[{
	      "traceId":"0123456789abcdef",
	      "spanId":"1111111111111111",
	      "name":"request",
	      "startTimeUnixNano":"100",
	      "endTimeUnixNano":"200",
	      "attributes":[{"key":"http.response.status_code","value":{"intValue":"503"}}]
	    }]}]
	  }]
	}`
	var data traceData
	if err := json.Unmarshal([]byte(payload), &data); err != nil {
		t.Fatal(err)
	}
	traces, err := mapTraceData(data)
	if err != nil {
		t.Fatal(err)
	}
	if got := Summarize(traces[0]).HasError; !got {
		t.Error("trace with HTTP 503 was not marked as an error")
	}
}

func TestMapTraceDataMapsSpanKind(t *testing.T) {
	payload := `{
	  "resourceSpans":[{
	    "resource":{"attributes":[{"key":"service.name","value":{"stringValue":"gateway"}}]},
	    "scopeSpans":[{"spans":[
	      {
	        "traceId":"0123456789abcdef0123456789abcdef",
	        "spanId":"1111111111111111",
	        "name":"server span",
	        "kind":2,
	        "startTimeUnixNano":"100",
	        "endTimeUnixNano":"200"
	      },
	      {
	        "traceId":"0123456789abcdef0123456789abcdef",
	        "spanId":"2222222222222222",
	        "name":"client span",
	        "kind":3,
	        "startTimeUnixNano":"300",
	        "endTimeUnixNano":"400"
	      },
	      {
	        "traceId":"0123456789abcdef0123456789abcdef",
	        "spanId":"3333333333333333",
	        "name":"internal span",
	        "kind":1,
	        "startTimeUnixNano":"500",
	        "endTimeUnixNano":"600"
	      },
	      {
	        "traceId":"0123456789abcdef0123456789abcdef",
	        "spanId":"4444444444444444",
	        "name":"unspecified span",
	        "startTimeUnixNano":"700",
	        "endTimeUnixNano":"800"
	      }
	    ]}]
	  }]
	}`

	var data traceData
	if err := json.Unmarshal([]byte(payload), &data); err != nil {
		t.Fatal(err)
	}
	traces, err := mapTraceData(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(traces) != 1 {
		t.Fatalf("got %d traces, want 1", len(traces))
	}

	want := map[string]string{
		"server span":      "server",
		"client span":      "client",
		"internal span":    "internal",
		"unspecified span": "unspecified",
	}
	got := make(map[string]string, len(traces[0].Spans))
	for _, span := range traces[0].Spans {
		got[span.OperationName] = span.Kind
	}
	for operation, kind := range want {
		if got[operation] != kind {
			t.Errorf("%s kind = %q, want %q", operation, got[operation], kind)
		}
	}
}

func TestSummarizeReadsScenarioTagsFromRootSpan(t *testing.T) {
	trace := models.TraceDetail{
		TraceID:    "0123456789abcdef",
		DurationMs: 25,
		StartTime:  "2026-11-30T12:00:00Z",
		Spans: []models.Span{
			{
				SpanID:            "root",
				ServiceName:       "traceflow-api",
				OperationName:     "demo.checkout",
				StartTimeUnixNano: "1000000",
				DurationMs:        25,
				Status:            models.SpanStatusOK,
				Attributes: map[string]any{
					"demo.scenario": "slow-payment",
					"demo.phase":    "fault",
				},
			},
			{
				SpanID:            "child",
				ParentSpanID:      "root",
				ServiceName:       "gateway",
				OperationName:     "POST /checkout",
				StartTimeUnixNano: "1000001",
				DurationMs:        20,
				Status:            models.SpanStatusOK,
				Attributes: map[string]any{
					"demo.scenario": "ignored",
					"demo.phase":    "ignored",
				},
			},
		},
	}

	summary := Summarize(trace)
	if summary.RootService != "traceflow-api" || summary.RootOperation != "demo.checkout" {
		t.Errorf("root = %s/%s, want demo.checkout/traceflow-api", summary.RootOperation, summary.RootService)
	}
	if summary.Scenario != "slow-payment" {
		t.Errorf("scenario = %q, want slow-payment from the root span", summary.Scenario)
	}
	if summary.Phase != "fault" {
		t.Errorf("phase = %q, want fault from the root span", summary.Phase)
	}
}

func TestSummarizeLeavesScenarioTagsEmptyWithoutRootAttributes(t *testing.T) {
	trace := models.TraceDetail{
		TraceID: "0123456789abcdef",
		Spans: []models.Span{{
			SpanID:            "root",
			ServiceName:       "gateway",
			OperationName:     "POST /checkout",
			StartTimeUnixNano: "1000000",
			DurationMs:        10,
			Status:            models.SpanStatusOK,
		}},
	}

	summary := Summarize(trace)
	if summary.Scenario != "" || summary.Phase != "" {
		t.Errorf("scenario/phase = %q/%q, want empty without demo tags", summary.Scenario, summary.Phase)
	}
}

func TestDependenciesFromTracesUsesCrossServiceParentChildSpans(t *testing.T) {
	traces := []models.TraceDetail{
		{Spans: []models.Span{
			{SpanID: "gateway-root", ServiceName: "gateway", DurationMs: 100},
			{SpanID: "gateway-client", ParentSpanID: "gateway-root", ServiceName: "gateway", DurationMs: 40},
			{SpanID: "auth-server", ParentSpanID: "gateway-client", ServiceName: "auth-service", DurationMs: 30},
			{SpanID: "order-server", ParentSpanID: "auth-server", ServiceName: "order-service", DurationMs: 25},
			{SpanID: "jaeger-internal", ParentSpanID: "gateway-root", ServiceName: "jaeger", DurationMs: 2},
		}},
		{Spans: []models.Span{
			{SpanID: "gateway-root-2", ServiceName: "gateway", DurationMs: 120},
			{SpanID: "gateway-client-2", ParentSpanID: "gateway-root-2", ServiceName: "gateway", DurationMs: 50},
			{SpanID: "auth-server-2", ParentSpanID: "gateway-client-2", ServiceName: "auth-service", DurationMs: 35},
		}},
	}

	nodes, edges := DependenciesFromTraces(traces)
	if len(nodes) != 3 {
		t.Fatalf("got %d service nodes, want 3", len(nodes))
	}
	if len(edges) != 2 {
		t.Fatalf("got %d dependency edges, want 2", len(edges))
	}
	if edges[0].Source != "auth-service" || edges[0].Target != "order-service" {
		t.Errorf("first edge = %s -> %s", edges[0].Source, edges[0].Target)
	}
	if edges[1].Source != "gateway" || edges[1].Target != "auth-service" {
		t.Errorf("second edge = %s -> %s", edges[1].Source, edges[1].Target)
	}
	if edges[1].CallCount == nil || *edges[1].CallCount != 2 {
		t.Errorf("gateway -> auth call count = %v, want 2", edges[1].CallCount)
	}
	if edges[1].AverageLatencyMs == nil || *edges[1].AverageLatencyMs != 32.5 {
		t.Errorf("gateway -> auth avg latency = %v, want 32.5 ms", edges[1].AverageLatencyMs)
	}

	nodesByID := make(map[string]models.ServiceNode, len(nodes))
	for _, node := range nodes {
		nodesByID[node.ID] = node
	}
	for _, test := range []struct {
		id      string
		count   int
		average float64
	}{
		{id: "gateway", count: 2, average: 110}, // (100 + 120) / 2, earliest span per trace
		{id: "auth-service", count: 2, average: 32.5},
		{id: "order-service", count: 1, average: 25},
	} {
		node, exists := nodesByID[test.id]
		if !exists {
			t.Fatalf("node %q missing", test.id)
		}
		count, average := -1, -1.0
		if node.RequestCount != nil {
			count = *node.RequestCount
		}
		if node.AverageLatencyMs != nil {
			average = *node.AverageLatencyMs
		}
		if count != test.count {
			t.Errorf("%s request count = %d, want %d", test.id, count, test.count)
		}
		if average != test.average {
			t.Errorf("%s average latency = %v, want %v", test.id, average, test.average)
		}
	}
	if _, exists := nodesByID["jaeger"]; exists {
		t.Errorf("jaeger must not be returned as a service node")
	}
}

func TestDependenciesFromTracesUsesEarliestSpanPerService(t *testing.T) {
	traces := []models.TraceDetail{
		{Spans: []models.Span{
			{SpanID: "root", ServiceName: "gateway", OperationName: "POST /checkout", DurationMs: 100},
			{SpanID: "client", ParentSpanID: "root", ServiceName: "gateway", OperationName: "HTTP POST", DurationMs: 90},
		}},
	}

	nodes, edges := DependenciesFromTraces(traces)
	if len(nodes) != 1 {
		t.Fatalf("got %d nodes, want 1", len(nodes))
	}
	if len(edges) != 0 {
		t.Fatalf("got %d edges, want 0 (same-service parent/child)", len(edges))
	}

	node := nodes[0]
	average, count := -1.0, -1
	if node.AverageLatencyMs != nil {
		average = *node.AverageLatencyMs
	}
	if node.RequestCount != nil {
		count = *node.RequestCount
	}
	if average != 100 {
		t.Errorf("average latency = %v, want the earliest 100 ms span, not the client span", average)
	}
	if count != 1 {
		t.Errorf("request count = %d, want 1 trace", count)
	}
}

func TestServiceTraceMetricsFromTracesCountsFailedTracesOncePerService(t *testing.T) {
	traces := []models.TraceDetail{
		{TraceID: "failed", Spans: []models.Span{
			{ServiceName: "gateway", Status: models.SpanStatusOK},
			{ServiceName: "payment-service", Status: models.SpanStatusError},
			{ServiceName: "payment-service", Status: models.SpanStatusError},
		}},
		{TraceID: "successful", Spans: []models.Span{
			{ServiceName: "gateway", Status: models.SpanStatusOK},
			{ServiceName: "payment-service", Status: models.SpanStatusOK},
		}},
		{TraceID: "jaeger", Spans: []models.Span{
			{ServiceName: "jaeger", Status: models.SpanStatusError},
		}},
	}

	metrics := ServiceTraceMetricsFromTraces(traces)
	payment := metrics["payment-service"]
	if payment.RequestCount != 2 || payment.ErrorCount != 1 || payment.ErrorRate != 0.5 {
		t.Errorf("payment metrics = %+v, want 2 requests, 1 failed trace, 50%% error rate", payment)
	}
	gateway := metrics["gateway"]
	if gateway.RequestCount != 2 || gateway.ErrorCount != 0 || gateway.ErrorRate != 0 {
		t.Errorf("gateway metrics = %+v, want 2 successful requests", gateway)
	}
	if _, exists := metrics["jaeger"]; exists {
		t.Error("Jaeger internals must not be included in service metrics")
	}
}
