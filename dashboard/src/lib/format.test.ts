import { afterEach, describe, expect, it, vi } from "vitest";
import {
  formatCount,
  formatLatency,
  formatMs,
  displayServiceName,
  pluralize,
  relativeTime,
  shortTraceId,
  serviceColors,
  absoluteTime,
} from "./format";

describe("formatMs", () => {
  it("formats numbers with at most two decimals and group separators", () => {
    expect(formatMs(12.34)).toBe("12.34");
    expect(formatMs(1500.5)).toBe("1,500.5");
    expect(formatMs(1000)).toBe("1,000");
  });

  it("returns an em dash for non-finite values", () => {
    expect(formatMs(Number.NaN)).toBe("—");
    expect(formatMs(Number.POSITIVE_INFINITY)).toBe("—");
  });
});

describe("formatLatency", () => {
  it("appends the millisecond unit", () => {
    expect(formatLatency(12.34)).toBe("12.34 ms");
    expect(formatLatency(0)).toBe("0 ms");
  });
});

describe("formatCount", () => {
  it("formats integers with group separators", () => {
    expect(formatCount(0)).toBe("0");
    expect(formatCount(999)).toBe("999");
    expect(formatCount(1234567)).toBe("1,234,567");
  });
});

describe("pluralize", () => {
  it("uses the singular form only for exactly one", () => {
    expect(pluralize(0, "span")).toBe("0 spans");
    expect(pluralize(1, "span")).toBe("1 span");
    expect(pluralize(2, "span")).toBe("2 spans");
  });

  it("honours a custom plural and formats the count", () => {
    expect(pluralize(1, "child", "children")).toBe("1 child");
    expect(pluralize(3, "child", "children")).toBe("3 children");
    expect(pluralize(1200, "trace")).toBe("1,200 traces");
  });
});

describe("displayServiceName", () => {
  it("uses curated labels for known services", () => {
    expect(displayServiceName("traceflow-api")).toBe("TraceFlow API");
    expect(displayServiceName("gateway")).toBe("Gateway");
    expect(displayServiceName("payment-service")).toBe("Payment");
  });

  it("falls back to a title-cased name with separators replaced", () => {
    expect(displayServiceName("recommendation-engine")).toBe("Recommendation Engine");
    expect(displayServiceName("custom_service")).toBe("Custom Service");
    expect(displayServiceName("search")).toBe("Search");
  });
});

describe("shortTraceId", () => {
  it("truncates only ids longer than the limit", () => {
    const traceId = "0123456789abcdef0123456789abcdef";
    expect(shortTraceId(traceId)).toBe("0123456789ab");
    expect(shortTraceId(traceId, 8)).toBe("01234567");
    expect(shortTraceId("short-id")).toBe("short-id");
  });
});

describe("relativeTime", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("describes recent timestamps without locale-dependent formatting", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-11-30T12:00:00Z"));

    expect(relativeTime("2026-11-30T11:59:55Z")).toBe("just now");
    expect(relativeTime("2026-11-30T11:55:00Z")).toBe("5m ago");
    expect(relativeTime("2026-11-30T09:00:00Z")).toBe("3h ago");
    expect(relativeTime("2026-11-27T12:00:00Z")).toBe("3d ago");
  });

  it("returns an em dash for unparseable input", () => {
    expect(relativeTime("not-a-date")).toBe("—");
  });
});

describe("absoluteTime", () => {
  it("returns unparseable input unchanged", () => {
    expect(absoluteTime("not-a-date")).toBe("not-a-date");
  });
});

describe("serviceColors", () => {
  it("assigns deterministic, distinct colors regardless of input order", () => {
    const colors = serviceColors(["beta", "alpha", "beta"]);
    expect(colors.size).toBe(2);
    expect(colors.get("alpha")).not.toBe(colors.get("beta"));

    const reversed = serviceColors(["alpha", "beta"]);
    expect(reversed.get("alpha")).toBe(colors.get("alpha"));
    expect(reversed.get("beta")).toBe(colors.get("beta"));
  });
});
