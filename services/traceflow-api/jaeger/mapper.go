package jaeger

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"traceflow/traceflow-api/models"
)

type traceEnvelope struct {
	Result traceData `json:"result"`
}

type traceData struct {
	ResourceSpans []resourceSpans `json:"resourceSpans"`
}

type resourceSpans struct {
	Resource struct {
		Attributes []keyValue `json:"attributes"`
	} `json:"resource"`
	ScopeSpans []scopeSpans `json:"scopeSpans"`
}

type scopeSpans struct {
	Scope struct {
		Name string `json:"name"`
	} `json:"scope"`
	Spans []otlpSpan `json:"spans"`
}

type keyValue struct {
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
}

type otlpSpan struct {
	TraceID           string      `json:"traceId"`
	SpanID            string      `json:"spanId"`
	ParentSpanID      string      `json:"parentSpanId"`
	Name              string      `json:"name"`
	Kind              int         `json:"kind"`
	StartTimeUnixNano string      `json:"startTimeUnixNano"`
	EndTimeUnixNano   string      `json:"endTimeUnixNano"`
	Attributes        []keyValue  `json:"attributes"`
	Events            []otlpEvent `json:"events"`
	Status            struct {
		Code    int32  `json:"code"`
		Message string `json:"message"`
	} `json:"status"`
}

type otlpEvent struct {
	Name         string     `json:"name"`
	TimeUnixNano string     `json:"timeUnixNano"`
	Attributes   []keyValue `json:"attributes"`
}

type mappedSpan struct {
	span      models.Span
	startNano int64
	endNano   int64
	hasError  bool
}

type ServiceTraceMetrics struct {
	RequestCount int
	ErrorCount   int
	ErrorRate    float64
}

func mapTraceData(data traceData) ([]models.TraceDetail, error) {
	groups := make(map[string][]mappedSpan)
	for _, resource := range data.ResourceSpans {
		resourceService := attributeString(resource.Resource.Attributes, "service.name")
		for _, scope := range resource.ScopeSpans {
			service := resourceService
			if service == "" {
				service = scope.Scope.Name
			}
			for _, rawSpan := range scope.Spans {
				span, err := mapSpan(rawSpan, service)
				if err != nil {
					return nil, err
				}
				groups[rawSpan.TraceID] = append(groups[rawSpan.TraceID], span)
			}
		}
	}

	traces := make([]models.TraceDetail, 0, len(groups))
	for traceID, spans := range groups {
		trace, err := makeTrace(traceID, spans)
		if err != nil {
			return nil, err
		}
		traces = append(traces, trace)
	}
	sort.Slice(traces, func(i, j int) bool {
		return traceStartedAfter(traces[i].StartTime, traces[j].StartTime)
	})
	return traces, nil
}

func traceStartedAfter(left, right string) bool {
	leftTime, leftErr := time.Parse(time.RFC3339Nano, left)
	rightTime, rightErr := time.Parse(time.RFC3339Nano, right)
	if leftErr == nil && rightErr == nil {
		return leftTime.After(rightTime)
	}
	return left > right
}

func Summarize(trace models.TraceDetail) models.TraceSummary {
	spanIDs := make(map[string]struct{}, len(trace.Spans))
	for _, span := range trace.Spans {
		spanIDs[span.SpanID] = struct{}{}
	}
	var roots []models.Span
	serviceSet := make(map[string]struct{})
	hasError := false
	for _, span := range trace.Spans {
		if span.ParentSpanID == "" {
			roots = append(roots, span)
		} else if _, exists := spanIDs[span.ParentSpanID]; !exists {
			roots = append(roots, span)
		}
		serviceSet[span.ServiceName] = struct{}{}
		hasError = hasError || span.Status == models.SpanStatusError
	}
	if len(roots) == 0 && len(trace.Spans) > 0 {
		roots = append(roots, trace.Spans[0])
	}
	sort.Slice(roots, func(i, j int) bool {
		left, _ := strconv.ParseInt(roots[i].StartTimeUnixNano, 10, 64)
		right, _ := strconv.ParseInt(roots[j].StartTimeUnixNano, 10, 64)
		return left < right
	})

	serviceNames := make([]string, 0, len(serviceSet))
	for name := range serviceSet {
		serviceNames = append(serviceNames, name)
	}
	sort.Strings(serviceNames)

	rootOperation, rootService := "", ""
	scenario, phase := "", ""
	if len(roots) > 0 {
		root := roots[0]
		rootOperation, rootService = root.OperationName, root.ServiceName
		scenario, _ = root.Attributes["demo.scenario"].(string)
		phase, _ = root.Attributes["demo.phase"].(string)
	}
	return models.TraceSummary{
		TraceID:       trace.TraceID,
		RootOperation: rootOperation,
		RootService:   rootService,
		StartTime:     trace.StartTime,
		DurationMs:    trace.DurationMs,
		SpanCount:     len(trace.Spans),
		ServiceNames:  serviceNames,
		HasError:      hasError,
		Scenario:      scenario,
		Phase:         phase,
	}
}

func DependenciesFromTraces(traces []models.TraceDetail) ([]models.ServiceNode, []models.DependencyEdge) {
	type edgeStats struct {
		callCount int
		duration  float64
	}
	type nodeStats struct {
		traces      int
		durationSum float64 // sum of each trace's earliest span for this service
	}

	serviceSet := make(map[string]struct{})
	nodeMetrics := make(map[string]*nodeStats)
	stats := make(map[string]*edgeStats)
	for _, trace := range traces {
		spansByID := make(map[string]models.Span, len(trace.Spans))
		seenService := make(map[string]struct{}, len(trace.Spans))
		for _, span := range trace.Spans {
			if span.ServiceName == "" || strings.EqualFold(span.ServiceName, "jaeger") {
				continue
			}
			spansByID[span.SpanID] = span
			serviceSet[span.ServiceName] = struct{}{}
			// Spans are sorted by start time (see makeTrace), so the first span
			// for a service in a trace is its inbound request span. Averaging
			// that span avoids mixing in faster outbound client spans.
			if _, recorded := seenService[span.ServiceName]; recorded {
				continue
			}
			seenService[span.ServiceName] = struct{}{}
			metrics := nodeMetrics[span.ServiceName]
			if metrics == nil {
				metrics = &nodeStats{}
				nodeMetrics[span.ServiceName] = metrics
			}
			metrics.traces++
			metrics.durationSum += span.DurationMs
		}
		for _, span := range trace.Spans {
			if span.ServiceName == "" || strings.EqualFold(span.ServiceName, "jaeger") {
				continue
			}
			parent, found := spansByID[span.ParentSpanID]
			if !found || parent.ServiceName == span.ServiceName {
				continue
			}
			key := parent.ServiceName + "\x00" + span.ServiceName
			if stats[key] == nil {
				stats[key] = &edgeStats{}
			}
			stats[key].callCount++
			stats[key].duration += span.DurationMs
		}
	}

	serviceNames := make([]string, 0, len(serviceSet))
	for name := range serviceSet {
		serviceNames = append(serviceNames, name)
	}
	sort.Strings(serviceNames)

	nodes := make([]models.ServiceNode, 0, len(serviceNames))
	for _, name := range serviceNames {
		node := models.ServiceNode{ID: name, Name: name, Status: "unknown"}
		if metrics := nodeMetrics[name]; metrics != nil && metrics.traces > 0 {
			average := metrics.durationSum / float64(metrics.traces)
			count := metrics.traces
			node.AverageLatencyMs = &average
			node.RequestCount = &count
		}
		nodes = append(nodes, node)
	}

	edges := make([]models.DependencyEdge, 0, len(stats))
	for key, value := range stats {
		parts := bytes.SplitN([]byte(key), []byte{0}, 2)
		count := value.callCount
		average := value.duration / float64(count)
		source, target := string(parts[0]), string(parts[1])
		edges = append(edges, models.DependencyEdge{
			ID:               source + "-" + target,
			Source:           source,
			Target:           target,
			CallCount:        &count,
			AverageLatencyMs: &average,
		})
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].Source == edges[j].Source {
			return edges[i].Target < edges[j].Target
		}
		return edges[i].Source < edges[j].Source
	})
	return nodes, edges
}

func ServiceTraceMetricsFromTraces(traces []models.TraceDetail) map[string]ServiceTraceMetrics {
	type serviceCounts struct {
		requests int
		errors   int
	}

	counts := make(map[string]*serviceCounts)
	for _, trace := range traces {
		seenServices := make(map[string]struct{})
		failedServices := make(map[string]struct{})
		for _, span := range trace.Spans {
			if span.ServiceName == "" || strings.EqualFold(span.ServiceName, "jaeger") {
				continue
			}
			seenServices[span.ServiceName] = struct{}{}
			if span.Status == models.SpanStatusError {
				failedServices[span.ServiceName] = struct{}{}
			}
		}
		for serviceName := range seenServices {
			if counts[serviceName] == nil {
				counts[serviceName] = &serviceCounts{}
			}
			counts[serviceName].requests++
			if _, failed := failedServices[serviceName]; failed {
				counts[serviceName].errors++
			}
		}
	}

	metrics := make(map[string]ServiceTraceMetrics, len(counts))
	for serviceName, count := range counts {
		metrics[serviceName] = ServiceTraceMetrics{
			RequestCount: count.requests,
			ErrorCount:   count.errors,
			ErrorRate:    float64(count.errors) / float64(count.requests),
		}
	}
	return metrics
}

func mapSpan(raw otlpSpan, service string) (mappedSpan, error) {
	if raw.TraceID == "" || raw.SpanID == "" {
		return mappedSpan{}, fmt.Errorf("Jaeger returned a span without a trace or span ID")
	}
	start, err := strconv.ParseInt(raw.StartTimeUnixNano, 10, 64)
	if err != nil {
		return mappedSpan{}, fmt.Errorf("invalid startTimeUnixNano on span %s: %w", raw.SpanID, err)
	}
	end, err := strconv.ParseInt(raw.EndTimeUnixNano, 10, 64)
	if err != nil || end < start {
		return mappedSpan{}, fmt.Errorf("invalid endTimeUnixNano on span %s", raw.SpanID)
	}

	attributes, err := mapAttributes(raw.Attributes)
	if err != nil {
		return mappedSpan{}, fmt.Errorf("map attributes on span %s: %w", raw.SpanID, err)
	}
	events := make([]models.SpanEvent, 0, len(raw.Events))
	for _, event := range raw.Events {
		eventAttributes, err := mapAttributes(event.Attributes)
		if err != nil {
			return mappedSpan{}, fmt.Errorf("map event attributes on span %s: %w", raw.SpanID, err)
		}
		events = append(events, models.SpanEvent{
			Name:         event.Name,
			TimeUnixNano: event.TimeUnixNano,
			Attributes:   eventAttributes,
		})
	}

	status := models.SpanStatusUnset
	if raw.Status.Code == 1 {
		status = models.SpanStatusOK
	} else if raw.Status.Code == 2 {
		status = models.SpanStatusError
	}
	if attributesIndicateError(attributes) {
		status = models.SpanStatusError
	}

	return mappedSpan{
		span: models.Span{
			SpanID:            raw.SpanID,
			ParentSpanID:      raw.ParentSpanID,
			ServiceName:       service,
			OperationName:     raw.Name,
			Kind:              spanKindName(raw.Kind),
			StartTimeUnixNano: raw.StartTimeUnixNano,
			DurationMs:        float64(end-start) / float64(time.Millisecond),
			Status:            status,
			Attributes:        attributes,
			Events:            events,
		},
		startNano: start,
		endNano:   end,
		hasError:  status == models.SpanStatusError,
	}, nil
}

// spanKindName converts the OTLP span kind enum into the string exposed by the
// API. Unknown values fall back to "unspecified" so the dashboard always has a
// stable value to render.
func spanKindName(kind int) string {
	switch kind {
	case 1:
		return "internal"
	case 2:
		return "server"
	case 3:
		return "client"
	case 4:
		return "producer"
	case 5:
		return "consumer"
	default:
		return "unspecified"
	}
}

func makeTrace(traceID string, spans []mappedSpan) (models.TraceDetail, error) {
	if traceID == "" || len(spans) == 0 {
		return models.TraceDetail{}, fmt.Errorf("Jaeger returned an empty trace")
	}
	start, end := spans[0].startNano, spans[0].endNano
	for _, span := range spans {
		if span.startNano < start {
			start = span.startNano
		}
		if span.endNano > end {
			end = span.endNano
		}
	}

	mappedSpans := make([]models.Span, 0, len(spans))
	for _, span := range spans {
		mappedSpans = append(mappedSpans, span.span)
	}
	sort.Slice(mappedSpans, func(i, j int) bool {
		left, _ := strconv.ParseInt(mappedSpans[i].StartTimeUnixNano, 10, 64)
		right, _ := strconv.ParseInt(mappedSpans[j].StartTimeUnixNano, 10, 64)
		return left < right
	})

	return models.TraceDetail{
		TraceID:    traceID,
		DurationMs: float64(end-start) / float64(time.Millisecond),
		StartTime:  time.Unix(0, start).UTC().Format(time.RFC3339Nano),
		Spans:      mappedSpans,
	}, nil
}

func mapAttributes(attributes []keyValue) (map[string]any, error) {
	result := make(map[string]any, len(attributes))
	for _, attribute := range attributes {
		value, err := decodeAnyValue(attribute.Value)
		if err != nil {
			return nil, fmt.Errorf("decode %q: %w", attribute.Key, err)
		}
		result[attribute.Key] = value
	}
	return result, nil
}

func decodeAnyValue(raw json.RawMessage) (any, error) {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, err
	}
	for _, key := range []string{"stringValue", "boolValue", "intValue", "doubleValue", "bytesValue"} {
		value, exists := values[key]
		if !exists {
			continue
		}
		if key == "intValue" {
			var encoded string
			if err := json.Unmarshal(value, &encoded); err == nil {
				return json.Number(encoded), nil
			}
		}
		var decoded any
		decoder := json.NewDecoder(bytes.NewReader(value))
		decoder.UseNumber()
		if err := decoder.Decode(&decoded); err != nil {
			return nil, err
		}
		return decoded, nil
	}
	if array, exists := values["arrayValue"]; exists {
		var container struct {
			Values []json.RawMessage `json:"values"`
		}
		if err := json.Unmarshal(array, &container); err != nil {
			return nil, err
		}
		result := make([]any, 0, len(container.Values))
		for _, item := range container.Values {
			decoded, err := decodeAnyValue(item)
			if err != nil {
				return nil, err
			}
			result = append(result, decoded)
		}
		return result, nil
	}
	if list, exists := values["kvlistValue"]; exists {
		var container struct {
			Values []keyValue `json:"values"`
		}
		if err := json.Unmarshal(list, &container); err != nil {
			return nil, err
		}
		return mapAttributes(container.Values)
	}
	return nil, nil
}

func attributeString(attributes []keyValue, name string) string {
	for _, attribute := range attributes {
		if attribute.Key != name {
			continue
		}
		value, err := decodeAnyValue(attribute.Value)
		if err != nil {
			return ""
		}
		text, _ := value.(string)
		return text
	}
	return ""
}

func attributesIndicateError(attributes map[string]any) bool {
	if value, ok := attributes["error"].(bool); ok && value {
		return true
	}
	status, ok := attributes["http.response.status_code"]
	if !ok {
		return false
	}
	switch value := status.(type) {
	case json.Number:
		code, err := value.Int64()
		return err == nil && code >= 500
	case float64:
		return value >= 500 && !math.IsNaN(value)
	case string:
		code, err := strconv.Atoi(value)
		return err == nil && code >= 500
	}
	return false
}
