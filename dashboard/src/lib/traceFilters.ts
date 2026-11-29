import type { TraceSummary } from "../types/tracing";

export type TraceStatusFilter = "all" | "ok" | "error";

export interface TraceFilterState {
  search: string;
  scenario: string;
  minDurationMs: number;
  status: TraceStatusFilter;
}

export const MIN_DURATION_OPTIONS = [
  { value: "", label: "Any" },
  { value: "100", label: "≥ 100 ms" },
  { value: "500", label: "≥ 500 ms" },
  { value: "1000", label: "≥ 1 s" },
];

// Jaeger trace IDs are 16 or 32 hex characters. The server also accepts a
// trace ID from the search box, so this only gates the direct-open action.
const FULL_TRACE_ID = /^(?:[0-9a-f]{16}|[0-9a-f]{32})$/i;

export function normalizeTraceId(value: string): string {
  return value.trim().toLowerCase();
}

export function isFullTraceId(value: string): boolean {
  return FULL_TRACE_ID.test(value.trim());
}

export function scenarioOptions(traces: TraceSummary[]): string[] {
  const scenarios = new Set<string>();
  for (const trace of traces) {
    const scenario = trace.scenario?.trim();
    if (scenario && scenario !== "manual") scenarios.add(scenario);
  }
  return [...scenarios].sort((left, right) => left.localeCompare(right));
}

export function matchesBaseTraceFilters(
  trace: TraceSummary,
  filters: Pick<TraceFilterState, "search" | "scenario" | "minDurationMs">,
): boolean {
  const search = filters.search.trim().toLowerCase();
  if (search && !trace.traceId.toLowerCase().includes(search)) return false;
  if (filters.scenario && trace.scenario !== filters.scenario) return false;
  if (filters.minDurationMs > 0 && trace.durationMs < filters.minDurationMs) return false;
  return true;
}

export function matchesStatusFilter(trace: TraceSummary, status: TraceStatusFilter): boolean {
  if (status === "ok") return !trace.hasError;
  if (status === "error") return trace.hasError;
  return true;
}

export function matchesTraceFilters(trace: TraceSummary, filters: TraceFilterState): boolean {
  return matchesBaseTraceFilters(trace, filters) && matchesStatusFilter(trace, filters.status);
}
