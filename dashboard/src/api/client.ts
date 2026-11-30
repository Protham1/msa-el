import type {
  CheckoutResult,
  DemoConfig,
  DependencyEdge,
  Overview,
  Scenario,
  ScenarioRun,
  SeedResult,
  ServiceNode,
  TraceDetail,
  TraceSummary,
  TrafficStatus,
} from "../types/tracing";

// Production is served by nginx, which proxies /api/ to traceflow-api on the
// same origin (empty prefix). Only the Vite dev server calls the API directly.
const configuredBase = (import.meta.env.VITE_API_BASE_URL as string | undefined)?.replace(/\/$/, "");
const API_BASE = configuredBase || (import.meta.env.DEV ? "http://localhost:8090" : "");

export class ApiError extends Error {
  status: number;

  constructor(message: string, status: number) {
    super(message);
    this.name = "ApiError";
    this.status = status;
  }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const response = await fetch(`${API_BASE}${path}`, {
    ...init,
    headers: { "Content-Type": "application/json", ...init?.headers },
  });

  if (!response.ok) {
    let message = `Request failed (${response.status})`;
    try {
      const body = await response.json() as { message?: string; error?: string };
      message = body.message || body.error || message;
    } catch {
      // Keep the status-based message.
    }
    throw new ApiError(message, response.status);
  }

  if (response.status === 204) return undefined as T;
  return response.json() as Promise<T>;
}

export const api = {
  health: () => request<{ status: string; jaegerReachable: boolean; service?: string }>("/api/health"),
  overview: () => request<Overview>("/api/overview"),
  services: () => request<ServiceNode[]>("/api/services"),
  traces: (params: URLSearchParams) => request<TraceSummary[]>(`/api/traces${params.toString() ? `?${params}` : ""}`),
  trace: (traceId: string) => request<TraceDetail>(`/api/traces/${encodeURIComponent(traceId)}`),
  dependencies: () => request<{
    dataSource: "static" | "telemetry";
    message?: string;
    errorWindowSeconds?: number;
    nodes: ServiceNode[];
    edges: DependencyEdge[];
  }>("/api/dependencies"),
  checkout: () => request<CheckoutResult>("/api/demo/checkout", { method: "POST" }),
  scenarios: () => request<Scenario[]>("/api/demo/scenarios"),
  runScenario: (id: string) => request<ScenarioRun>(`/api/demo/scenarios/${encodeURIComponent(id)}/run`, {
    method: "POST",
  }),
  seed: (count = 5) => request<SeedResult>(`/api/demo/seed?count=${encodeURIComponent(String(count))}`, {
    method: "POST",
  }),
  refund: () => request<CheckoutResult>("/api/demo/refund", { method: "POST" }),
  traffic: () => request<TrafficStatus>("/api/demo/traffic"),
  startTraffic: (ratePerSecond: number, durationSeconds: number) =>
    request<TrafficStatus>("/api/demo/traffic", {
      method: "POST",
      body: JSON.stringify({ ratePerSecond, durationSeconds }),
    }),
  stopTraffic: () => request<TrafficStatus>("/api/demo/traffic", { method: "DELETE" }),
  getConfig: () => request<DemoConfig>("/api/demo/config"),
  updateConfig: (config: DemoConfig) => request<DemoConfig>("/api/demo/config", {
    method: "PUT",
    body: JSON.stringify(config),
  }),
};
