import { describe, expect, it } from "vitest";
import { humanizeScenario, traceMeta } from "./traceMeta";
import type { Span, TraceDetail } from "../types/tracing";

const BASE_NANOS = 1_730_000_000_000_000_000n;
const NANOS_PER_MS = 1_000_000;

interface SpanInit {
  id: string;
  parentId?: string;
  startMs?: number;
  durationMs?: number;
  attributes?: Record<string, unknown>;
}

function makeSpan({
  id,
  parentId,
  startMs = 0,
  durationMs = 100,
  attributes = {},
}: SpanInit): Span {
  return {
    spanId: id,
    parentSpanId: parentId,
    serviceName: "traceflow-api",
    operationName: id,
    startTimeUnixNano: (BASE_NANOS + BigInt(Math.round(startMs * NANOS_PER_MS))).toString(),
    durationMs,
    status: "ok",
    attributes,
    events: [],
  };
}

function makeTrace(spans: Span[]): TraceDetail {
  return {
    traceId: "trace-meta",
    durationMs: 100,
    startTime: "2026-11-30T00:00:00Z",
    spans,
  };
}

describe("traceMeta", () => {
  it("reads demo attributes from the root span, not from child spans", () => {
    const trace = makeTrace([
      makeSpan({
        id: "root",
        attributes: { "demo.scenario": "slow-payment", "demo.phase": "fault" },
      }),
      makeSpan({
        id: "child",
        parentId: "root",
        startMs: 10,
        attributes: { "demo.scenario": "ignored", "demo.phase": "ignored" },
      }),
    ]);

    expect(traceMeta(trace)).toEqual({ scenario: "slow-payment", phase: "fault" });
  });

  it("ignores scenario attributes that only exist on non-root spans", () => {
    const trace = makeTrace([
      makeSpan({ id: "root" }),
      makeSpan({
        id: "child",
        parentId: "root",
        startMs: 10,
        attributes: { "demo.scenario": "slow-payment", "demo.phase": "fault" },
      }),
    ]);

    expect(traceMeta(trace)).toEqual({ scenario: "", phase: "" });
  });

  it("treats missing and non-string attributes as empty", () => {
    const trace = makeTrace([
      makeSpan({ id: "root", attributes: { "demo.scenario": 42, "demo.phase": null } }),
    ]);

    expect(traceMeta(trace)).toEqual({ scenario: "", phase: "" });
  });

  it("picks the earliest root when a trace has more than one", () => {
    const trace = makeTrace([
      makeSpan({ id: "later", startMs: 30, attributes: { "demo.scenario": "late" } }),
      makeSpan({
        id: "earlier",
        startMs: 0,
        attributes: { "demo.scenario": "early", "demo.phase": "baseline" },
      }),
    ]);

    expect(traceMeta(trace)).toEqual({ scenario: "early", phase: "baseline" });
  });
});

describe("humanizeScenario", () => {
  it("turns scenario ids into readable labels", () => {
    expect(humanizeScenario("slow-payment")).toBe("Slow payment");
    expect(humanizeScenario("payment_failure")).toBe("Payment failure");
    expect(humanizeScenario("baseline")).toBe("Baseline");
    expect(humanizeScenario("")).toBe("");
  });
});
