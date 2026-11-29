import type { Span } from "../types/tracing";

/**
 * Returns the span IDs on the trace's critical path: the chain from the root
 * through the child with the longest duration at each level.
 *
 * The parent's duration already covers its children, so choosing the longest
 * child at every step follows the branch that explains the trace's wall time.
 * Ties are deterministic (earliest start, then span ID), and a parent link that
 * points outside the trace is treated as a root so partial traces still work.
 */
export function computeCriticalPath(spans: Span[]): string[] {
  if (spans.length === 0) return [];

  const spanById = new Map(spans.map((span) => [span.spanId, span]));
  const childrenByParent = new Map<string, Span[]>();

  for (const span of spans) {
    const parentId = span.parentSpanId;
    if (!parentId || parentId === span.spanId || !spanById.has(parentId)) continue;
    const siblings = childrenByParent.get(parentId);
    if (siblings) siblings.push(span);
    else childrenByParent.set(parentId, [span]);
  }

  const roots = spans.filter((span) => {
    const parentId = span.parentSpanId;
    return !parentId || parentId === span.spanId || !spanById.has(parentId);
  });

  let current: Span | undefined = earliest(roots) ?? earliest(spans);
  if (!current) return [];

  const path = [current.spanId];
  const seen = new Set(path);

  while (current) {
    const children: Span[] = (childrenByParent.get(current.spanId) ?? [])
      .filter((child) => !seen.has(child.spanId));
    if (children.length === 0) break;

    const next: Span | undefined = [...children].sort(compareLongestBranch)[0];
    if (!next) break;

    current = next;
    seen.add(current.spanId);
    path.push(current.spanId);
  }

  return path;
}

function compareLongestBranch(a: Span, b: Span): number {
  if (b.durationMs !== a.durationMs) return b.durationMs - a.durationMs;
  const startDelta = startNano(a) - startNano(b);
  if (startDelta !== 0) return startDelta;
  return a.spanId.localeCompare(b.spanId);
}

function earliest(spans: Span[]): Span | undefined {
  return [...spans].sort((a, b) => {
    const delta = startNano(a) - startNano(b);
    return delta !== 0 ? delta : a.spanId.localeCompare(b.spanId);
  })[0];
}

function startNano(span: Span): number {
  const value = Number(span.startTimeUnixNano);
  return Number.isFinite(value) ? value : Number.MAX_SAFE_INTEGER;
}
