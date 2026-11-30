import { describe, expect, it } from "vitest";
import { computeBottleneck } from "./bottleneck";
import { computeFindings, type Finding } from "./findings";
import type { Span, SpanStatus, TraceDetail } from "../types/tracing";

const BASE_NANOS = 1_730_000_000_000_000_000n;
const NANOS_PER_MS = 1_000_000;

interface SpanInit {
  id: string;
  parentId?: string;
  startMs?: number;
  durationMs: number;
  service?: string;
  operation?: string;
  status?: SpanStatus;
}

function makeSpan({
  id,
  parentId,
  startMs = 0,
  durationMs,
  service = "gateway",
  operation,
  status = "ok",
}: SpanInit): Span {
  return {
    spanId: id,
    parentSpanId: parentId,
    serviceName: service,
    operationName: operation ?? id,
    startTimeUnixNano: (BASE_NANOS + BigInt(Math.round(startMs * NANOS_PER_MS))).toString(),
    durationMs,
    status,
    attributes: {},
    events: [],
  };
}

function makeTrace(durationMs: number, spans: Span[]): TraceDetail {
  return {
    traceId: "trace-findings",
    durationMs,
    startTime: "2024-11-05T00:00:00Z",
    spans,
  };
}

function findingsFor(spans: Span[], durationMs: number): Finding[] {
  const trace = makeTrace(durationMs, spans);
  return computeFindings(trace, computeBottleneck(spans, trace.durationMs));
}

function findingById(findings: Finding[], id: string): Finding {
  const finding = findings.find((candidate) => candidate.id === id);
  if (!finding) throw new Error(`Expected finding "${id}", got ${findings.map((item) => item.id).join(", ")}`);
  return finding;
}

describe("computeFindings", () => {
  it("reports the bottleneck and concurrent branches for a normal trace", () => {
    // Not a checkout operation, so the completeness heuristic stays out of the way.
    const root = makeSpan({ id: "order", durationMs: 100, operation: "create order" });
    const payment = makeSpan({
      id: "payment",
      parentId: "order",
      startMs: 10,
      durationMs: 40,
      service: "payment-service",
      operation: "payment.charge",
    });
    const inventory = makeSpan({
      id: "inventory",
      parentId: "order",
      startMs: 10,
      durationMs: 40,
      service: "inventory-service",
      operation: "inventory.reserve",
    });

    const findings = findingsFor([root, payment, inventory], 100);

    expect(findings.map((finding) => finding.id)).toEqual(["no-errors", "bottleneck", "concurrency"]);

    const noErrors = findingById(findings, "no-errors");
    expect(noErrors.tone).toBe("info");
    expect(noErrors.title).toBe("No error spans");
    expect(noErrors.detail).toBe("The trace's 3 spans finished without an error status.");

    const bottleneck = findingById(findings, "bottleneck");
    expect(bottleneck.tone).toBe("warning");
    expect(bottleneck.title).toBe("Bottleneck at Gateway");
    expect(bottleneck.detail).toBe(
      "create order on Gateway owns the largest self-time: ~60 ms (60% of the trace duration). " +
        "Self-time is span duration minus time covered by direct children.",
    );

    const concurrency = findingById(findings, "concurrency");
    expect(concurrency.tone).toBe("info");
    expect(concurrency.title).toBe("Concurrent work at Gateway");
    expect(concurrency.detail).toBe(
      "create order runs Inventory and Payment concurrently; counting the overlap once saves " +
        "~40 ms versus sequential execution.",
    );
  });

  it("identifies the earliest and deepest errored leaf for an error trace", () => {
    const root = makeSpan({ id: "checkout", durationMs: 100, operation: "checkout" });
    const payment = makeSpan({
      id: "payment",
      parentId: "checkout",
      startMs: 10,
      durationMs: 80,
      service: "payment-service",
      operation: "payment.charge",
      status: "error",
    });
    // Starts later than payment.charge but is the leaf the failure originates at.
    const query = makeSpan({
      id: "query",
      parentId: "payment",
      startMs: 30,
      durationMs: 20,
      service: "payment-service",
      operation: "db.query",
      status: "error",
    });

    const findings = findingsFor([root, payment, query], 100);

    expect(findings.some((finding) => finding.id === "no-errors")).toBe(false);

    const error = findingById(findings, "error-origin");
    expect(error.tone).toBe("error");
    expect(error.title).toBe("Error origin: Payment");
    expect(error.detail).toBe(
      "The earliest errored span by start time is Payment · payment.charge. " +
        "The deepest errored leaf is Payment · db.query; 2 spans across 1 service carry error " +
        "status, consistent with the failure originating there and propagating outward.",
    );
  });

  it("reports a sequential hand-off when children do not overlap", () => {
    const root = makeSpan({ id: "checkout", durationMs: 100, operation: "checkout" });
    const payment = makeSpan({
      id: "payment",
      parentId: "checkout",
      startMs: 5,
      durationMs: 20,
      service: "payment-service",
      operation: "payment.charge",
    });
    const inventory = makeSpan({
      id: "inventory",
      parentId: "checkout",
      startMs: 30,
      durationMs: 40,
      service: "inventory-service",
      operation: "inventory.reserve",
    });

    const findings = findingsFor([root, payment, inventory], 100);

    expect(findings.some((finding) => finding.id === "concurrency")).toBe(false);

    const sequential = findingById(findings, "sequential");
    expect(sequential.tone).toBe("warning");
    expect(sequential.title).toBe("Sequential hand-off at Gateway");
    expect(sequential.detail).toBe(
      "Payment finishes before Inventory starts (5 ms after it ends) under checkout; " +
        "that work adds ~40 ms along the critical path.",
    );
  });

  it("warns that a partial checkout trace is still collecting spans", () => {
    const spans = [
      makeSpan({ id: "checkout", durationMs: 100, operation: "checkout" }),
      makeSpan({
        id: "auth",
        parentId: "checkout",
        startMs: 5,
        durationMs: 10,
        service: "auth-service",
        operation: "auth.verify",
      }),
      makeSpan({ id: "order", parentId: "checkout", startMs: 20, durationMs: 20, operation: "order.create" }),
      makeSpan({ id: "payment", parentId: "checkout", startMs: 45, durationMs: 20, operation: "payment.charge" }),
      makeSpan({
        id: "inventory",
        parentId: "checkout",
        startMs: 70,
        durationMs: 20,
        operation: "inventory.reserve",
      }),
    ];

    const findings = findingsFor(spans, 100);

    const completeness = findingById(findings, "completeness");
    expect(completeness.tone).toBe("warning");
    expect(completeness.title).toBe("Still collecting spans");
    expect(completeness.detail).toBe(
      "5 of ~14 checkout spans and 2 of 5 services are present so far. Each service exports " +
        "spans in its own OTLP batch, and recent traces are refetched automatically, so the " +
        "waterfall may fill in.",
    );
    // A partial trace must not also claim unaccounted entry-point time.
    expect(findings.some((finding) => finding.id === "root-self-time")).toBe(false);
  });

  it("uses the four-service refund shape for a partial refund trace", () => {
    const spans = [
      makeSpan({ id: "root", durationMs: 100, service: "traceflow-api", operation: "demo.refund" }),
      makeSpan({ id: "api-client", parentId: "root", startMs: 1, durationMs: 98, service: "traceflow-api", operation: "POST /refund" }),
      makeSpan({ id: "gateway", parentId: "api-client", startMs: 2, durationMs: 96, service: "gateway", operation: "POST /refund" }),
      makeSpan({ id: "refund-process", parentId: "gateway", startMs: 3, durationMs: 94, service: "gateway", operation: "refund.process" }),
      makeSpan({ id: "gw-client", parentId: "refund-process", startMs: 4, durationMs: 92, service: "gateway", operation: "POST /refund" }),
      makeSpan({ id: "order", parentId: "gw-client", startMs: 5, durationMs: 90, service: "order-service", operation: "POST /refund" }),
      makeSpan({ id: "order-refund", parentId: "order", startMs: 6, durationMs: 88, service: "order-service", operation: "order.refund" }),
      makeSpan({ id: "order-client", parentId: "order-refund", startMs: 7, durationMs: 50, service: "order-service", operation: "POST /refund" }),
    ];

    const findings = findingsFor(spans, 100);

    const completeness = findingById(findings, "completeness");
    expect(completeness.detail).toBe(
      "8 of ~10 refund spans and 3 of 4 services are present so far. Each service exports " +
        "spans in its own OTLP batch, and recent traces are refetched automatically, so the " +
        "waterfall may fill in.",
    );
  });

  it("does not report a complete refund trace as still collecting", () => {
    const spans = [
      makeSpan({ id: "root", durationMs: 100, service: "traceflow-api", operation: "demo.refund" }),
      makeSpan({ id: "api-client", parentId: "root", startMs: 1, durationMs: 98, service: "traceflow-api", operation: "POST /refund" }),
      makeSpan({ id: "gateway", parentId: "api-client", startMs: 2, durationMs: 96, service: "gateway", operation: "POST /refund" }),
      makeSpan({ id: "refund-process", parentId: "gateway", startMs: 3, durationMs: 94, service: "gateway", operation: "refund.process" }),
      makeSpan({ id: "gw-client", parentId: "refund-process", startMs: 4, durationMs: 92, service: "gateway", operation: "POST /refund" }),
      makeSpan({ id: "order", parentId: "gw-client", startMs: 5, durationMs: 90, service: "order-service", operation: "POST /refund" }),
      makeSpan({ id: "order-refund", parentId: "order", startMs: 6, durationMs: 88, service: "order-service", operation: "order.refund" }),
      makeSpan({ id: "order-client", parentId: "order-refund", startMs: 7, durationMs: 50, service: "order-service", operation: "POST /refund" }),
      makeSpan({ id: "payment", parentId: "order-client", startMs: 8, durationMs: 48, service: "payment-service", operation: "POST /refund" }),
      makeSpan({ id: "payment-refund", parentId: "payment", startMs: 9, durationMs: 46, service: "payment-service", operation: "payment.refund" }),
    ];

    const findings = findingsFor(spans, 100);

    expect(findings.some((finding) => finding.id === "completeness")).toBe(false);
  });

  it("does not report a direct gateway refund as incomplete", () => {
    const spans = [
      makeSpan({ id: "root", durationMs: 60, service: "gateway", operation: "refund.process" }),
      makeSpan({ id: "gw-client", parentId: "root", startMs: 1, durationMs: 58, service: "gateway", operation: "POST /refund" }),
      makeSpan({ id: "order", parentId: "gw-client", startMs: 2, durationMs: 56, service: "order-service", operation: "POST /refund" }),
      makeSpan({ id: "order-refund", parentId: "order", startMs: 3, durationMs: 54, service: "order-service", operation: "order.refund" }),
      makeSpan({ id: "order-client", parentId: "order-refund", startMs: 4, durationMs: 52, service: "order-service", operation: "POST /refund" }),
      makeSpan({ id: "payment", parentId: "order-client", startMs: 5, durationMs: 50, service: "payment-service", operation: "POST /refund" }),
      makeSpan({ id: "payment-refund", parentId: "payment", startMs: 6, durationMs: 48, service: "payment-service", operation: "payment.refund" }),
      makeSpan({ id: "gateway-server", durationMs: 60, service: "gateway", operation: "POST /refund" }),
    ];

    const findings = findingsFor(spans, 60);

    expect(findings.some((finding) => finding.id === "completeness")).toBe(false);
  });

  it("caps findings at five and produces deterministic IDs and order", () => {
    // Root has two overlapping branches (concurrency) while client-a's two
    // children run one after the other (sequential). The partial checkout shape
    // adds completeness, giving every finding category the cap allows.
    const spans = [
      makeSpan({ id: "checkout", durationMs: 100, operation: "checkout" }),
      makeSpan({ id: "client-a", parentId: "checkout", startMs: 5, durationMs: 25, operation: "GET payment" }),
      makeSpan({ id: "client-b", parentId: "checkout", startMs: 5, durationMs: 10, operation: "GET inventory" }),
      makeSpan({
        id: "payment",
        parentId: "client-a",
        startMs: 5,
        durationMs: 10,
        service: "payment-service",
        operation: "payment.charge",
      }),
      makeSpan({
        id: "payment-db",
        parentId: "client-a",
        startMs: 20,
        durationMs: 10,
        service: "payment-db",
        operation: "insert ledger",
      }),
      makeSpan({
        id: "inventory",
        parentId: "client-b",
        startMs: 5,
        durationMs: 10,
        service: "inventory-service",
        operation: "inventory.reserve",
      }),
    ];

    const first = findingsFor(spans, 100);
    const second = findingsFor(spans, 100);

    expect(first).toHaveLength(5);
    expect(first.length).toBeLessThanOrEqual(5);
    expect(first.map((finding) => finding.id)).toEqual([
      "no-errors",
      "bottleneck",
      "concurrency",
      "sequential",
      "completeness",
    ]);
    expect(new Set(first.map((finding) => finding.id)).size).toBe(first.length);
    expect(second).toEqual(first);
  });
});
