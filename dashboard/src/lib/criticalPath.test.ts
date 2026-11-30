import { describe, expect, it } from "vitest";
import { computeCriticalPath } from "./criticalPath";
import type { Span } from "../types/tracing";

const BASE_NANOS = 1_730_000_000_000_000_000n;
const NANOS_PER_MS = 1_000_000;

interface SpanInit {
  id: string;
  parentId?: string;
  startMs?: number;
  durationMs: number;
}

function makeSpan({ id, parentId, startMs = 0, durationMs }: SpanInit): Span {
  return {
    spanId: id,
    parentSpanId: parentId,
    serviceName: "gateway",
    operationName: id,
    startTimeUnixNano: (BASE_NANOS + BigInt(Math.round(startMs * NANOS_PER_MS))).toString(),
    durationMs,
    status: "ok",
    attributes: {},
    events: [],
  };
}

describe("computeCriticalPath", () => {
  it("returns an empty path for an empty trace", () => {
    expect(computeCriticalPath([])).toEqual([]);
  });

  it("returns a single root", () => {
    expect(computeCriticalPath([makeSpan({ id: "root", durationMs: 10 })])).toEqual(["root"]);
  });

  it("follows the longest child at each level", () => {
    const spans = [
      makeSpan({ id: "root", durationMs: 100 }),
      makeSpan({ id: "fast", parentId: "root", startMs: 10, durationMs: 10 }),
      makeSpan({ id: "slow", parentId: "root", startMs: 20, durationMs: 70 }),
      makeSpan({ id: "slow-leaf", parentId: "slow", startMs: 25, durationMs: 60 }),
      makeSpan({ id: "fast-leaf", parentId: "fast", startMs: 12, durationMs: 8 }),
    ];

    expect(computeCriticalPath(spans)).toEqual(["root", "slow", "slow-leaf"]);
  });

  it("treats a missing parent as a root and still walks the tree", () => {
    const spans = [
      makeSpan({ id: "orphan", parentId: "gone", durationMs: 50 }),
      makeSpan({ id: "child", parentId: "orphan", startMs: 5, durationMs: 40 }),
    ];

    expect(computeCriticalPath(spans)).toEqual(["orphan", "child"]);
  });

  it("breaks duration ties by earliest start, then span id", () => {
    const spans = [
      makeSpan({ id: "root", durationMs: 100 }),
      makeSpan({ id: "beta", parentId: "root", startMs: 20, durationMs: 30 }),
      makeSpan({ id: "alpha", parentId: "root", startMs: 20, durationMs: 30 }),
    ];

    expect(computeCriticalPath(spans)).toEqual(["root", "alpha"]);
  });

  it("does not loop on a cyclic parent link", () => {
    const spans = [
      makeSpan({ id: "a", parentId: "b", durationMs: 20 }),
      makeSpan({ id: "b", parentId: "a", startMs: 1, durationMs: 10 }),
    ];

    expect(computeCriticalPath(spans)).toEqual(["a", "b"]);
  });
});
