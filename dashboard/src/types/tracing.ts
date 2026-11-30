export type SpanStatus = "ok" | "error" | "unset";

export interface TraceSummary {
  traceId: string;
  rootOperation: string;
  rootService: string;
  startTime: string;
  durationMs: number;
  spanCount: number;
  serviceNames: string[];
  hasError: boolean;
  scenario?: string;
  phase?: string;
}

export interface Span {
  spanId: string;
  parentSpanId?: string;
  serviceName: string;
  operationName: string;
  kind?: "internal" | "server" | "client" | "producer" | "consumer" | "unspecified";
  startTimeUnixNano: string;
  durationMs: number;
  status: SpanStatus;
  attributes: Record<string, unknown>;
  events: unknown[];
}

export interface TraceDetail {
  traceId: string;
  durationMs: number;
  startTime: string;
  spans: Span[];
}

export interface ServiceNode {
  id: string;
  name: string;
  status: "healthy" | "degraded" | "unknown";
  averageLatencyMs?: number | null;
  requestCount?: number | null;
  recentRequestCount?: number | null;
  recentErrorCount?: number | null;
  recentErrorRate?: number | null;
}

export interface DependencyEdge {
  id: string;
  source: string;
  target: string;
  callCount?: number | null;
  averageLatencyMs?: number | null;
}

export interface Overview {
  totalTraces?: number | null;
  averageDurationMs?: number | null;
  p50DurationMs?: number | null;
  p95DurationMs?: number | null;
  errorCount?: number | null;
  errorRate?: number | null;
  serviceCount?: number | null;
  recentTraces: TraceSummary[];
  sampleCount: number;
  metricsPartial: boolean;
}

export interface DemoConfig {
  auth: { delayMs: number; failure: boolean };
  payment: { delayMs: number; failure: boolean };
  inventory: { delayMs: number };
}

export interface CheckoutResult {
  status?: string;
  success?: boolean;
  message?: string;
  traceId?: string | null;
  gatewayStatusCode?: number;
  gatewayResponse?: unknown;
  error?: string;
  [key: string]: unknown;
}

export interface Scenario {
  id: string;
  name: string;
  description: string;
  config: DemoConfig;
}

export interface ScenarioRun {
  scenario: Scenario;
  baseline: CheckoutResult;
  fault: CheckoutResult;
}

export interface SeedResult {
  traceIds: string[];
  runs: CheckoutResult[];
}

export interface TrafficStatus {
  running: boolean;
  ratePerSecond: number;
  durationSeconds: number;
  startedAt?: string;
  stopsAt?: string;
  generated: number;
  failed: number;
  lastError?: string;
}
