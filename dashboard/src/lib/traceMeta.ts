import type { Span, TraceDetail } from "../types/tracing";

export interface TraceMeta {
  scenario: string;
  phase: string;
}

// The BFF tags the root span of a demo trace with demo.scenario and demo.phase.
// Child spans can carry unrelated attributes, so only the earliest root counts.
export function traceMeta(trace: TraceDetail | null | undefined): TraceMeta {
  const root = trace ? rootSpan(trace.spans) : undefined;
  return {
    scenario: readStringAttribute(root, "demo.scenario"),
    phase: readStringAttribute(root, "demo.phase"),
  };
}

export function humanizeScenario(value: string): string {
  const words = value.replace(/[-_]+/g, " ").trim();
  if (!words) return "";
  return words.charAt(0).toUpperCase() + words.slice(1);
}

function rootSpan(spans: Span[]): Span | undefined {
  let earliest: Span | undefined;
  for (const span of spans) {
    if (span.parentSpanId) continue;
    if (!earliest || startNano(span) < startNano(earliest)) earliest = span;
  }
  return earliest;
}

function startNano(span: Span): number {
  const value = Number(span.startTimeUnixNano);
  return Number.isFinite(value) ? value : Number.MAX_SAFE_INTEGER;
}

function readStringAttribute(span: Span | undefined, key: string): string {
  const value = span?.attributes[key];
  return typeof value === "string" ? value.trim() : "";
}
