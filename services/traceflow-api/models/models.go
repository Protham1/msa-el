package models

type SpanStatus string

const (
	SpanStatusOK    SpanStatus = "ok"
	SpanStatusError SpanStatus = "error"
	SpanStatusUnset SpanStatus = "unset"
)

type TraceSummary struct {
	TraceID       string   `json:"traceId"`
	RootOperation string   `json:"rootOperation"`
	RootService   string   `json:"rootService"`
	StartTime     string   `json:"startTime"`
	DurationMs    float64  `json:"durationMs"`
	SpanCount     int      `json:"spanCount"`
	ServiceNames  []string `json:"serviceNames"`
	HasError      bool     `json:"hasError"`
	Scenario      string   `json:"scenario,omitempty"`
	Phase         string   `json:"phase,omitempty"`
}

type Span struct {
	SpanID            string         `json:"spanId"`
	ParentSpanID      string         `json:"parentSpanId,omitempty"`
	ServiceName       string         `json:"serviceName"`
	OperationName     string         `json:"operationName"`
	Kind              string         `json:"kind,omitempty"`
	StartTimeUnixNano string         `json:"startTimeUnixNano"`
	DurationMs        float64        `json:"durationMs"`
	Status            SpanStatus     `json:"status"`
	Attributes        map[string]any `json:"attributes"`
	Events            []SpanEvent    `json:"events"`
}

type SpanEvent struct {
	Name         string         `json:"name"`
	TimeUnixNano string         `json:"timeUnixNano"`
	Attributes   map[string]any `json:"attributes"`
}

type TraceDetail struct {
	TraceID    string  `json:"traceId"`
	DurationMs float64 `json:"durationMs"`
	StartTime  string  `json:"startTime"`
	Spans      []Span  `json:"spans"`
}

type ServiceNode struct {
	ID                 string   `json:"id"`
	Name               string   `json:"name"`
	Status             string   `json:"status"`
	AverageLatencyMs   *float64 `json:"averageLatencyMs"`
	RequestCount       *int     `json:"requestCount"`
	RecentRequestCount *int     `json:"recentRequestCount"`
	RecentErrorCount   *int     `json:"recentErrorCount"`
	RecentErrorRate    *float64 `json:"recentErrorRate"`
}

type DependencyEdge struct {
	ID               string   `json:"id"`
	Source           string   `json:"source"`
	Target           string   `json:"target"`
	CallCount        *int     `json:"callCount"`
	AverageLatencyMs *float64 `json:"averageLatencyMs"`
}

type Dependencies struct {
	DataSource         string           `json:"dataSource"`
	Message            string           `json:"message,omitempty"`
	ErrorWindowSeconds int              `json:"errorWindowSeconds"`
	Nodes              []ServiceNode    `json:"nodes"`
	Edges              []DependencyEdge `json:"edges"`
}

type Overview struct {
	TotalTraces       *int           `json:"totalTraces"`
	AverageDurationMs *float64       `json:"averageDurationMs"`
	P50DurationMs     *float64       `json:"p50DurationMs"`
	P95DurationMs     *float64       `json:"p95DurationMs"`
	ErrorCount        *int           `json:"errorCount"`
	ErrorRate         *float64       `json:"errorRate"`
	ServiceCount      int            `json:"serviceCount"`
	RecentTraces      []TraceSummary `json:"recentTraces"`
	SampleCount       int            `json:"sampleCount"`
	MetricsPartial    bool           `json:"metricsPartial"`
}

type DemoConfig struct {
	Auth      AuthConfig      `json:"auth"`
	Payment   PaymentConfig   `json:"payment"`
	Inventory InventoryConfig `json:"inventory"`
}

type AuthConfig struct {
	DelayMs int  `json:"delayMs"`
	Failure bool `json:"failure"`
}

type PaymentConfig struct {
	DelayMs int  `json:"delayMs"`
	Failure bool `json:"failure"`
}

type InventoryConfig struct {
	DelayMs int `json:"delayMs"`
}

type CheckoutResult struct {
	Success           bool   `json:"success"`
	GatewayStatusCode int    `json:"gatewayStatusCode"`
	Message           string `json:"message,omitempty"`
	TraceID           string `json:"traceId,omitempty"`
	GatewayResponse   any    `json:"gatewayResponse,omitempty"`
	Error             string `json:"error,omitempty"`
}

// Scenario is one fault preset the demo can apply before running a checkout.
type Scenario struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Config      DemoConfig `json:"config"`
}

// ScenarioRun is the result of a baseline checkout followed by the same
// checkout with a fault scenario applied.
type ScenarioRun struct {
	Scenario Scenario       `json:"scenario"`
	Baseline CheckoutResult `json:"baseline"`
	Fault    CheckoutResult `json:"fault"`
}

// SeedResult is the result of warming Jaeger with independent checkouts.
type SeedResult struct {
	TraceIDs []string         `json:"traceIds"`
	Runs     []CheckoutResult `json:"runs"`
}

// TrafficStatus is the live checkout generator state shared with the
// dashboard. StartedAt and StopsAt are omitted until a run has been started;
// LastError is omitted while no checkout has failed.
type TrafficStatus struct {
	Running         bool    `json:"running"`
	RatePerSecond   float64 `json:"ratePerSecond"`
	DurationSeconds int     `json:"durationSeconds"`
	StartedAt       string  `json:"startedAt,omitempty"`
	StopsAt         string  `json:"stopsAt,omitempty"`
	Generated       int     `json:"generated"`
	Failed          int     `json:"failed"`
	LastError       string  `json:"lastError,omitempty"`
}
