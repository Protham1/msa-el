import { describe, expect, it } from "vitest";
import { spanMatchesQuery, withAncestorIds } from "./spanSearch";
import type { Span } from "../types/tracing";

function makeSpan(id: string, parentId?: string): Span {
  return {
    spanId: id,
    parentSpanId: parentId,
    serviceName: "gateway",
    operationName: `op ${id}`,
    kind: "server",
    startTimeUnixNano: "0",
    durationMs: 1,
    status: "ok",
    attributes: { "http.route": "/checkout", attempt: 2 },
    events: [],
  };
}

describe("spanMatchesQuery", () => {
  const span = makeSpan("a");

  it("matches everything for an empty query", () => {
    expect(spanMatchesQuery(span, "   ")).toBe(true);
  });

  it("matches operation, service, id, kind and attributes", () => {
    expect(spanMatchesQuery(span, "OP A")).toBe(true);
    expect(spanMatchesQuery(span, "gateway")).toBe(true);
    expect(spanMatchesQuery(span, "server")).toBe(true);
    expect(spanMatchesQuery(span, "checkout")).toBe(true);
    expect(spanMatchesQuery(span, "attempt")).toBe(true);
    expect(spanMatchesQuery(span, "2")).toBe(true);
  });

  it("returns false when nothing matches", () => {
    expect(spanMatchesQuery(span, "payment")).toBe(false);
  });
});

describe("withAncestorIds", () => {
  it("keeps the ancestor chain of a matched leaf", () => {
    const spans = [makeSpan("root"), makeSpan("middle", "root"), makeSpan("leaf", "middle"), makeSpan("other", "root")];

    expect([...withAncestorIds(spans, new Set(["leaf"]))].sort()).toEqual(["leaf", "middle", "root"]);
  });

  it("returns an empty set when nothing matched", () => {
    expect(withAncestorIds([makeSpan("root")], new Set()).size).toBe(0);
  });

  it("stops on a parent cycle", () => {
    const spans = [makeSpan("a", "b"), makeSpan("b", "a")];

    expect([...withAncestorIds(spans, new Set(["a"]))].sort()).toEqual(["a", "b"]);
  });
});
