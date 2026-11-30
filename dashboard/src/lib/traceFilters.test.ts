import { describe, expect, it } from "vitest";
import type { TraceSummary } from "../types/tracing";
import {
  isFullTraceId,
  matchesBaseTraceFilters,
  matchesStatusFilter,
  normalizeTraceId,
  scenarioOptions,
} from "./traceFilters";

function makeTrace(overrides: Partial<TraceSummary> = {}): TraceSummary {
  return {
    traceId: "0123456789abcdef0123456789abcdef",
    rootOperation: "POST /checkout",
    rootService: "gateway",
    startTime: "2026-11-30T10:00:00Z",
    durationMs: 100,
    spanCount: 16,
    serviceNames: ["gateway"],
    hasError: false,
    ...overrides,
  };
}

describe("isFullTraceId", () => {
  it("accepts 16- and 32-character hex IDs, ignoring case and surrounding space", () => {
    expect(isFullTraceId("0123456789abcdef")).toBe(true);
    expect(isFullTraceId("0123456789ABCDEF")).toBe(true);
    expect(isFullTraceId("  0123456789abcdef0123456789abcdef  ")).toBe(true);
  });

  it("rejects partial, overlong, and non-hex values", () => {
    expect(isFullTraceId("")).toBe(false);
    expect(isFullTraceId("0123456789abcde")).toBe(false);
    expect(isFullTraceId("0123456789abcdef0")).toBe(false);
    expect(isFullTraceId("0123456789abcdef0123456789abcde")).toBe(false);
    expect(isFullTraceId("g123456789abcdef")).toBe(false);
    expect(isFullTraceId("search")).toBe(false);
  });

  it("normalizes an ID for navigation", () => {
    expect(normalizeTraceId(" 0123456789ABCDEF ")).toBe("0123456789abcdef");
  });
});

describe("scenarioOptions", () => {
  it("deduplicates, sorts, and excludes manual or empty scenarios", () => {
    const traces = [
      makeTrace({ scenario: "slow-payment" }),
      makeTrace({ scenario: "manual" }),
      makeTrace({ scenario: "" }),
      makeTrace(),
      makeTrace({ scenario: "payment-failure" }),
      makeTrace({ scenario: "slow-payment" }),
    ];

    expect(scenarioOptions(traces)).toEqual(["payment-failure", "slow-payment"]);
  });
});

describe("matchesBaseTraceFilters", () => {
  const trace = makeTrace({ durationMs: 500, scenario: "slow-payment" });

  it("matches a substring of the trace ID", () => {
    expect(matchesBaseTraceFilters(trace, { search: "456789", scenario: "", minDurationMs: 0 })).toBe(true);
    expect(matchesBaseTraceFilters(trace, { search: "fedcba", scenario: "", minDurationMs: 0 })).toBe(false);
  });

  it("matches the selected scenario", () => {
    expect(matchesBaseTraceFilters(trace, { search: "", scenario: "slow-payment", minDurationMs: 0 })).toBe(true);
    expect(matchesBaseTraceFilters(trace, { search: "", scenario: "slow-auth", minDurationMs: 0 })).toBe(false);
  });

  it("includes traces at the minimum duration and excludes shorter ones", () => {
    expect(matchesBaseTraceFilters(trace, { search: "", scenario: "", minDurationMs: 500 })).toBe(true);
    expect(matchesBaseTraceFilters(trace, { search: "", scenario: "", minDurationMs: 1000 })).toBe(false);
  });
});

describe("matchesStatusFilter", () => {
  it("splits OK and error traces", () => {
    expect(matchesStatusFilter(makeTrace(), "all")).toBe(true);
    expect(matchesStatusFilter(makeTrace(), "ok")).toBe(true);
    expect(matchesStatusFilter(makeTrace(), "error")).toBe(false);
    expect(matchesStatusFilter(makeTrace({ hasError: true }), "ok")).toBe(false);
    expect(matchesStatusFilter(makeTrace({ hasError: true }), "error")).toBe(true);
  });
});
