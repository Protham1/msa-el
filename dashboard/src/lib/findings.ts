import type { Bottleneck } from "./bottleneck";
import type { Span, TraceDetail } from "../types/tracing";
import { displayServiceName, formatCount, formatMs, pluralize } from "./format";

export type FindingTone = "info" | "warning" | "error";

export interface Finding {
  id: string;
  tone: FindingTone;
  title: string;
  detail: string;
}

const NANOS_PER_MS = 1_000_000;
const MAX_FINDINGS = 5;

// An overlap smaller than this is not worth calling out. The parent-relative
// check keeps a long span's tiny overlap from looking like real concurrency.
const MIN_CONCURRENCY_SAVE_MS = 0.5;
const MIN_CONCURRENCY_SAVE_RATIO = 0.05;
const MIN_SEQUENTIAL_CHILD_MS = 1;
const MIN_ROOT_SELF_TIME_MS = 1;
const ROOT_SELF_TIME_RATIO = 0.05;

// Demo topology: an API-triggered checkout adds the traceflow-api pair, while a
// direct gateway checkout starts at the gateway. These are shape checks, not
// claims that a different number of spans means data was permanently lost.
const API_CHECKOUT = { spans: 16, services: 6 };
const DIRECT_CHECKOUT = { spans: 14, services: 5 };
// A refund is a short sequential flow. The API-triggered shape includes the
// BFF's server and client spans; a direct Gateway call starts one hop lower.
const REFUND_FLOW = { spans: 10, services: 4 };
const DIRECT_REFUND = { spans: 8, services: 3 };

interface Interval {
  start: bigint;
  end: bigint;
}

interface Hierarchy {
  spanById: Map<string, Span>;
  childrenByParent: Map<string, Span[]>;
}

interface ConcurrencyInsight {
  parent: Span;
  participants: Span[];
  savingMs: number;
}

interface SequentialInsight {
  parent: Span;
  previous: Span;
  child: Span;
  childDurationMs: number;
  gapMs: number;
}

/**
 * Derives short, deterministic explanations from span timing and parentage.
 * No wall-clock reads or external calls: the same trace always yields the same
 * findings, which keeps the panel reproducible and testable.
 */
export function computeFindings(trace: TraceDetail, bottleneck: Bottleneck | null): Finding[] {
  const spans = trace.spans;
  if (spans.length === 0) return [];

  const { spanById, childrenByParent } = buildHierarchy(spans);
  const traceDurationMs = effectiveTraceDurationMs(trace, spans);
  const root = findRoot(spans, spanById);
  const findings: Finding[] = [];

  // Errors first: they change how every latency observation below should be read.
  findings.push(errorFinding(spans, spanById));

  const bottleneckFinding = bottleneck ? bottleneckFindingFor(bottleneck) : null;
  if (bottleneckFinding) findings.push(bottleneckFinding);

  const concurrency = findConcurrency(childrenByParent, spanById);
  if (concurrency) findings.push(concurrencyFindingFor(concurrency, childrenByParent));

  const sequential = findSequential(childrenByParent, spanById);
  if (sequential) findings.push(sequentialFindingFor(sequential, childrenByParent));

  const apiTriggered = isApiTriggered(spans, spanById);
  const completeness = completenessFinding(spans, apiTriggered);
  if (completeness) findings.push(completeness);

  // While the trace may still be arriving, root self-time would overstate the
  // entry point because the missing children are not yet subtracted.
  if (!completeness && root && bottleneck?.span.spanId !== root.spanId) {
    const rootFinding = rootSelfTimeFinding(root, childrenByParent, traceDurationMs);
    if (rootFinding) findings.push(rootFinding);
  }

  return findings.slice(0, MAX_FINDINGS);
}

function buildHierarchy(spans: Span[]): Hierarchy {
  const spanById = new Map(spans.map((span) => [span.spanId, span]));
  const childrenByParent = new Map<string, Span[]>();

  for (const span of spans) {
    const parentId = span.parentSpanId;
    if (!parentId || parentId === span.spanId || !spanById.has(parentId)) continue;
    const siblings = childrenByParent.get(parentId);
    if (siblings) siblings.push(span);
    else childrenByParent.set(parentId, [span]);
  }

  for (const siblings of childrenByParent.values()) siblings.sort(compareByStart);
  return { spanById, childrenByParent };
}

function findRoot(spans: Span[], spanById: Map<string, Span>): Span | null {
  const roots = spans.filter(
    (span) => !span.parentSpanId || span.parentSpanId === span.spanId || !spanById.has(span.parentSpanId),
  );
  const candidates = roots.length > 0 ? roots : spans;
  return [...candidates].sort(compareByStart)[0] ?? null;
}

function effectiveTraceDurationMs(trace: TraceDetail, spans: Span[]): number {
  if (Number.isFinite(trace.durationMs) && trace.durationMs > 0) return trace.durationMs;

  let firstStart: bigint | null = null;
  let lastEnd: bigint | null = null;
  for (const span of spans) {
    const interval = spanInterval(span);
    if (!interval) continue;
    if (firstStart === null || interval.start < firstStart) firstStart = interval.start;
    if (lastEnd === null || interval.end > lastEnd) lastEnd = interval.end;
  }
  return firstStart !== null && lastEnd !== null && lastEnd > firstStart
    ? nanosToMs(lastEnd - firstStart)
    : 0;
}

function bottleneckFindingFor(bottleneck: Bottleneck): Finding {
  const share = bottleneck.percentOfTrace > 0
    ? `${formatPercent(bottleneck.percentOfTrace)} of the trace duration`
    : "trace duration unavailable";
  return {
    id: "bottleneck",
    tone: "warning",
    title: `Bottleneck at ${displayServiceName(bottleneck.span.serviceName)}`,
    detail:
      `${bottleneck.span.operationName} on ${displayServiceName(bottleneck.span.serviceName)} owns the largest ` +
      `self-time: ~${formatMs(bottleneck.selfTimeMs)} ms (${share}). Self-time is span duration minus time ` +
      "covered by direct children.",
  };
}

/**
 * Overlap saving = sum of direct-child durations - union of those intervals.
 * Intervals are clipped to the parent so clock skew or an overlong child cannot
 * claim overlap outside the parent's lifetime.
 */
function findConcurrency(childrenByParent: Map<string, Span[]>, spanById: Map<string, Span>): ConcurrencyInsight | null {
  let best: ConcurrencyInsight | null = null;

  for (const [parentId, children] of childrenByParent) {
    if (children.length < 2) continue;
    const parent = spanById.get(parentId);
    if (!parent) continue;
    const parentInterval = spanInterval(parent);
    if (!parentInterval || parentInterval.end <= parentInterval.start) continue;

    const intervals: Array<{ child: Span; interval: Interval }> = [];
    for (const child of children) {
      const interval = spanInterval(child);
      if (!interval) continue;
      const clipped = clipTo(interval, parentInterval);
      if (clipped) intervals.push({ child, interval: clipped });
    }
    if (intervals.length < 2) continue;

    let total = 0n;
    for (const { interval } of intervals) total += interval.end - interval.start;
    const union = unionNanos(intervals.map(({ interval }) => interval));
    const savingNanos = total - union;
    if (savingNanos <= 0n) continue;

    const savingMs = nanosToMs(savingNanos);
    const parentDurationMs = nanosToMs(parentInterval.end - parentInterval.start);
    if (savingMs < MIN_CONCURRENCY_SAVE_MS) continue;
    if (savingMs < parentDurationMs * MIN_CONCURRENCY_SAVE_RATIO) continue;

    // Only name branches that actually share time with another branch, so a
    // sequential third child is not described as concurrent.
    const participants = intervals
      .filter(({ interval }) => intervals.some((other) => other.interval !== interval && overlaps(interval, other.interval)))
      .map(({ child }) => child);
    if (participants.length < 2) continue;

    if (
      !best ||
      savingMs > best.savingMs ||
      (savingMs === best.savingMs && compareByStart(parent, best.parent) < 0)
    ) {
      best = { parent, participants, savingMs };
    }
  }

  return best;
}

function concurrencyFindingFor(insight: ConcurrencyInsight, childrenByParent: Map<string, Span[]>): Finding {
  // Larger branches first makes the sentence read in the useful order
  // ("Payment and Inventory") when the spans start at the same time.
  const participants = [...insight.participants].sort((left, right) => {
    const durationDifference = spanDurationMs(right) - spanDurationMs(left);
    return durationDifference !== 0 ? durationDifference : compareByStart(left, right);
  });
  const labels = uniqueLabels(
    participants.map((child) => branchLabel(insight.parent, child, childrenByParent)),
  );
  const names = listNames(labels);
  const detail = labels.length >= 2
    ? `${insight.parent.operationName} runs ${names} concurrently; counting the overlap once saves ` +
      `~${formatMs(insight.savingMs)} ms versus sequential execution.`
    : `${insight.parent.operationName} has overlapping child spans; counting the shared time once saves ` +
      `~${formatMs(insight.savingMs)} ms versus sequential execution.`;

  return {
    id: "concurrency",
    tone: "info",
    title: `Concurrent work at ${displayServiceName(insight.parent.serviceName)}`,
    detail,
  };
}

function findSequential(childrenByParent: Map<string, Span[]>, spanById: Map<string, Span>): SequentialInsight | null {
  let best: SequentialInsight | null = null;

  for (const [parentId, siblings] of childrenByParent) {
    if (siblings.length < 2) continue;
    const parent = spanById.get(parentId);
    if (!parent) continue;

    for (let index = 1; index < siblings.length; index += 1) {
      const previous = siblings[index - 1];
      const child = siblings[index];
      const previousInterval = spanInterval(previous);
      const childInterval = spanInterval(child);
      if (!previousInterval || !childInterval) continue;
      if (previousInterval.end <= previousInterval.start) continue;

      const gapNanos = childInterval.start - previousInterval.end;
      if (gapNanos < 0n) continue;

      const childDurationMs = nanosToMs(childInterval.end - childInterval.start);
      if (childDurationMs < MIN_SEQUENTIAL_CHILD_MS) continue;
      const gapMs = nanosToMs(gapNanos);

      if (
        !best ||
        childDurationMs > best.childDurationMs ||
        (childDurationMs === best.childDurationMs && gapMs > best.gapMs) ||
        (childDurationMs === best.childDurationMs && gapMs === best.gapMs && compareByStart(parent, best.parent) < 0)
      ) {
        best = { parent, previous, child, childDurationMs, gapMs };
      }
    }
  }

  return best;
}

function sequentialFindingFor(insight: SequentialInsight, childrenByParent: Map<string, Span[]>): Finding {
  let previousLabel = branchLabel(insight.parent, insight.previous, childrenByParent);
  let childLabel = branchLabel(insight.parent, insight.child, childrenByParent);
  if (previousLabel === childLabel) {
    previousLabel = `${previousLabel} ${insight.previous.operationName}`;
    childLabel = `${childLabel} ${insight.child.operationName}`;
  }
  const gapText = insight.gapMs >= 0.5 ? ` (${formatMs(insight.gapMs)} ms after it ends)` : "";

  return {
    id: "sequential",
    tone: "warning",
    title: `Sequential hand-off at ${displayServiceName(insight.parent.serviceName)}`,
    detail:
      `${previousLabel} finishes before ${childLabel} starts${gapText} under ${insight.parent.operationName}; ` +
      `that work adds ~${formatMs(insight.childDurationMs)} ms along the critical path.`,
  };
}

function errorFinding(spans: Span[], spanById: Map<string, Span>): Finding {
  const errored = spans.filter((span) => span.status === "error").sort(compareByStart);
  if (errored.length === 0) {
    return {
      id: "no-errors",
      tone: "info",
      title: "No error spans",
      detail: `The trace's ${pluralize(spans.length, "span")} finished without an error status.`,
    };
  }

  const earliest = errored[0];
  const leaves = errored
    .filter((span) => !errored.some((other) => other !== span && isDescendant(other, span, spanById)))
    .sort((left, right) => {
      const depthDifference = spanDepth(right, spanById) - spanDepth(left, spanById);
      return depthDifference !== 0 ? depthDifference : compareByStart(left, right);
    });
  const origin = leaves[0] ?? earliest;
  const errorServiceCount = new Set(errored.map((span) => span.serviceName)).size;
  const errorShare =
    `${formatCount(errored.length)} ${errored.length === 1 ? "span" : "spans"} across ` +
    `${pluralize(errorServiceCount, "service")}`;
  const verb = errored.length === 1 ? "carries" : "carry";
  const earliestText = `${displayServiceName(earliest.serviceName)} · ${earliest.operationName}`;
  const originText = `${displayServiceName(origin.serviceName)} · ${origin.operationName}`;

  let detail: string;
  if (origin.spanId === earliest.spanId) {
    detail = errored.length === 1
      ? `The only errored span is ${originText}; every other span finished without an error status.`
      : `The earliest errored span is also the deepest errored leaf: ${originText}. ${errorShare} ${verb} ` +
        "error status, consistent with the failure originating here and propagating outward.";
  } else {
    detail =
      `The earliest errored span by start time is ${earliestText}. The deepest errored leaf is ${originText}; ` +
      `${errorShare} ${verb} error status, consistent with the failure originating there and propagating outward.`;
  }

  return {
    id: "error-origin",
    tone: "error",
    title: `Error origin: ${displayServiceName(origin.serviceName)}`,
    detail,
  };
}

function completenessFinding(spans: Span[], apiTriggered: boolean): Finding | null {
  const operations = spans.map((span) => span.operationName.toLowerCase());
  const isRefund = operations.some((operation) => operation.includes("refund"));
  const isCheckout = operations.some((operation) => operation.includes("checkout"));
  if (!isCheckout && !isRefund) return null;

  const expected = isRefund
    ? (apiTriggered ? REFUND_FLOW : DIRECT_REFUND)
    : (apiTriggered ? API_CHECKOUT : DIRECT_CHECKOUT);
  const serviceCount = new Set(spans.map((span) => span.serviceName)).size;
  if (spans.length >= expected.spans && serviceCount >= expected.services) return null;

  return {
    id: "completeness",
    tone: "warning",
    title: "Still collecting spans",
    detail:
      `${formatCount(spans.length)} of ~${formatCount(expected.spans)} ${isRefund ? "refund" : "checkout"} spans and ` +
      `${formatCount(serviceCount)} of ${expected.services} services are present so far. Each service exports ` +
      "spans in its own OTLP batch, and recent traces are refetched automatically, so the waterfall may fill in.",
  };
}

function isApiTriggered(spans: Span[], spanById: Map<string, Span>): boolean {
  if (spans.some((span) => span.serviceName === "traceflow-api")) return true;
  // A gateway root carrying a parent ID that is not in the trace means the
  // API-side spans have not arrived yet (or were dropped), so expect the full
  // API-triggered shape rather than the direct-checkout shape.
  return spans.some((span) => Boolean(span.parentSpanId) && !spanById.has(span.parentSpanId as string));
}

function rootSelfTimeFinding(
  root: Span,
  childrenByParent: Map<string, Span[]>,
  traceDurationMs: number,
): Finding | null {
  if (traceDurationMs <= 0) return null;
  const rootInterval = spanInterval(root);
  if (!rootInterval) return null;

  const covered = unionNanos(
    (childrenByParent.get(root.spanId) ?? [])
      .map((child) => {
        const interval = spanInterval(child);
        return interval ? clipTo(interval, rootInterval) : null;
      })
      .filter((interval): interval is Interval => interval !== null),
  );
  const selfNanos = rootInterval.end - rootInterval.start - covered;
  if (selfNanos <= 0n) return null;

  const selfTimeMs = nanosToMs(selfNanos);
  if (selfTimeMs < MIN_ROOT_SELF_TIME_MS) return null;
  const percentOfTrace = Math.min(100, (selfTimeMs / traceDurationMs) * 100);
  if (percentOfTrace / 100 <= ROOT_SELF_TIME_RATIO) return null;

  return {
    id: "root-self-time",
    tone: "info",
    title: "Unaccounted entry-point time",
    detail:
      `${root.operationName} on ${displayServiceName(root.serviceName)} spends ~${formatMs(selfTimeMs)} ms ` +
      `(${formatPercent(percentOfTrace)} of the trace) outside its direct child spans. That is entry-point ` +
      "work before or after the downstream call, not covered by an instrumented child.",
  };
}

/**
 * Gives a concurrent branch a human name. Client spans are created by the
 * caller (Order's outbound HTTP span), so when the direct child belongs to the
 * parent service, the nearest descendant on another service is the useful
 * label (Payment or Inventory).
 */
function branchLabel(parent: Span, child: Span, childrenByParent: Map<string, Span[]>): string {
  if (child.serviceName !== parent.serviceName) return displayServiceName(child.serviceName);

  const queue: Span[] = [child];
  const seen = new Set<string>([child.spanId]);
  while (queue.length > 0) {
    const current = queue.shift() as Span;
    for (const descendant of childrenByParent.get(current.spanId) ?? []) {
      if (seen.has(descendant.spanId)) continue;
      seen.add(descendant.spanId);
      if (descendant.serviceName !== parent.serviceName) return displayServiceName(descendant.serviceName);
      queue.push(descendant);
    }
  }

  return child.operationName;
}

function isDescendant(span: Span, ancestor: Span, spanById: Map<string, Span>): boolean {
  let parentId = span.parentSpanId;
  const seen = new Set<string>();
  while (parentId && !seen.has(parentId)) {
    if (parentId === ancestor.spanId) return true;
    seen.add(parentId);
    parentId = spanById.get(parentId)?.parentSpanId;
  }
  return false;
}

function spanDepth(span: Span, spanById: Map<string, Span>): number {
  let depth = 0;
  let parentId = span.parentSpanId;
  const seen = new Set<string>();
  while (parentId && !seen.has(parentId)) {
    seen.add(parentId);
    const parent = spanById.get(parentId);
    if (!parent) break;
    depth += 1;
    parentId = parent.parentSpanId;
  }
  return depth;
}

function startNanos(span: Span): bigint | null {
  try {
    return BigInt(span.startTimeUnixNano);
  } catch {
    return null;
  }
}

function durationNanos(span: Span): bigint {
  return BigInt(Math.round(spanDurationMs(span) * NANOS_PER_MS));
}

function spanDurationMs(span: Span): number {
  return Number.isFinite(span.durationMs) ? Math.max(0, span.durationMs) : 0;
}

function spanInterval(span: Span): Interval | null {
  const start = startNanos(span);
  if (start === null) return null;
  return { start, end: start + durationNanos(span) };
}

function clipTo(interval: Interval, bounds: Interval): Interval | null {
  const start = interval.start > bounds.start ? interval.start : bounds.start;
  const end = interval.end < bounds.end ? interval.end : bounds.end;
  return end > start ? { start, end } : null;
}

function unionNanos(intervals: Interval[]): bigint {
  if (intervals.length === 0) return 0n;
  const sorted = [...intervals].sort((left, right) => {
    if (left.start !== right.start) return left.start < right.start ? -1 : 1;
    if (left.end !== right.end) return left.end < right.end ? -1 : 1;
    return 0;
  });

  let total = 0n;
  let currentStart = sorted[0].start;
  let currentEnd = sorted[0].end;
  for (let index = 1; index < sorted.length; index += 1) {
    const interval = sorted[index];
    if (interval.start <= currentEnd) {
      if (interval.end > currentEnd) currentEnd = interval.end;
    } else {
      total += currentEnd - currentStart;
      currentStart = interval.start;
      currentEnd = interval.end;
    }
  }
  return total + (currentEnd - currentStart);
}

function overlaps(left: Interval, right: Interval): boolean {
  return left.start < right.end && right.start < left.end;
}

function compareByStart(left: Span, right: Span): number {
  const leftStart = startNanos(left);
  const rightStart = startNanos(right);
  if (leftStart !== null && rightStart !== null && leftStart !== rightStart) {
    return leftStart < rightStart ? -1 : 1;
  }
  if (leftStart === null && rightStart !== null) return 1;
  if (leftStart !== null && rightStart === null) return -1;
  return left.spanId.localeCompare(right.spanId);
}

function nanosToMs(value: bigint): number {
  return Number(value) / NANOS_PER_MS;
}

function formatPercent(value: number): string {
  if (!Number.isFinite(value) || value <= 0) return "0%";
  if (value < 1) return "<1%";
  return `${Math.round(value)}%`;
}

function uniqueLabels(labels: string[]): string[] {
  return [...new Set(labels)];
}

function listNames(labels: string[]): string {
  if (labels.length === 0) return "its child spans";
  if (labels.length === 1) return labels[0];
  if (labels.length === 2) return `${labels[0]} and ${labels[1]}`;
  return `${labels.slice(0, -1).join(", ")}, and ${labels[labels.length - 1]}`;
}
