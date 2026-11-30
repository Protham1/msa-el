import { describe, expect, it } from "vitest";
import { computeBottleneck } from "./bottleneck";
import type { Span } from "../types/tracing";

const BASE_NANOS = 1_730_000_000_000_000_000n;
const NANOS_PER_MS = 1_000_000;

interface SpanInit {
  id: string;
  parentId?: string;
  startMs?: number;
  durationMs: number;
  service?: string;
  operation?: string;
}

function makeSpan({
  id,
  parentId,
  startMs = 0,
  durationMs,
  service = "gateway",
  operation,
}: SpanInit): Span {
  return {
    spanId: id,
    parentSpanId: parentId,
    serviceName: service,
    operationName: operation ?? id,
    startTimeUnixNano: (BASE_NANOS + BigInt(Math.round(startMs * NANOS_PER_MS))).toString(),
    durationMs,
    status: "ok",
    attributes: {},
    events: [],
  };
}

describe("computeBottleneck", () => {
  it("subtracts a single child's duration from its parent", () => {
    const root = makeSpan({ id: "root", durationMs: 100 });
    const child = makeSpan({ id: "child", parentId: "root", startMs: 20, durationMs: 30 });

    const bottleneck = computeBottleneck([root, child], 100);

    expect(bottleneck).not.toBeNull();
    expect(bottleneck?.span.spanId).toBe("root");
    expect(bottleneck?.selfTimeMs).toBe(70);
    expect(bottleneck?.percentOfTrace).toBeCloseTo(70, 6);
  });

  it("counts overlapping children once, so self-time is not over-subtracted", () => {
    const root = makeSpan({ id: "root", durationMs: 100 });
    // Union of [20, 60] and [30, 70] is 50 ms. Adding the durations would
    // claim 80 ms of coverage and understate the parent's self-time.
    const payment = makeSpan({
      id: "payment",
      parentId: "root",
      startMs: 20,
      durationMs: 40,
      operation: "payment.charge",
    });
    const inventory = makeSpan({
      id: "inventory",
      parentId: "root",
      startMs: 30,
      durationMs: 40,
      operation: "inventory.reserve",
    });

    const bottleneck = computeBottleneck([root, payment, inventory], 100);

    expect(bottleneck?.span.spanId).toBe("root");
    expect(bottleneck?.selfTimeMs).toBe(50);
    expect(bottleneck?.percentOfTrace).toBeCloseTo(50, 6);
  });

  it("picks the largest self-time, not the largest total duration", () => {
    const checkout = makeSpan({ id: "checkout", durationMs: 609, operation: "checkout" });
    const payment = makeSpan({
      id: "payment",
      parentId: "checkout",
      startMs: 5,
      durationMs: 600,
      service: "payment-service",
      operation: "payment.charge",
    });

    const bottleneck = computeBottleneck([checkout, payment], 609);

    // The root span is the longest overall, but the leaf owns the latency.
    expect(bottleneck?.span.spanId).toBe("payment");
    expect(bottleneck?.selfTimeMs).toBe(600);
    expect(bottleneck?.percentOfTrace).toBeCloseTo((600 / 609) * 100, 6);
  });

  it("returns null for an empty span list", () => {
    expect(computeBottleneck([], 0)).toBeNull();
  });
});
