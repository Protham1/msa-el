import type { Span } from "../types/tracing";

/**
 * Case-insensitive span search across the operation, service, span ID, kind and
 * top-level attribute names/values. An empty query matches every span.
 */
export function spanMatchesQuery(span: Span, query: string): boolean {
  const needle = query.trim().toLowerCase();
  if (!needle) return true;

  if (
    span.operationName.toLowerCase().includes(needle) ||
    span.serviceName.toLowerCase().includes(needle) ||
    span.spanId.toLowerCase().includes(needle) ||
    (span.kind ?? "").toLowerCase().includes(needle)
  ) {
    return true;
  }

  return Object.entries(span.attributes).some(([key, value]) => {
    if (key.toLowerCase().includes(needle)) return true;
    return attributeText(value).toLowerCase().includes(needle);
  });
}

/**
 * Expands a set of matched span IDs so every matched span keeps its ancestor
 * chain. The span tree can then stay structurally intact while unrelated
 * branches disappear.
 */
export function withAncestorIds(spans: Span[], matched: Set<string>): Set<string> {
  if (matched.size === 0) return new Set();
  const spanById = new Map(spans.map((span) => [span.spanId, span]));
  const visible = new Set(matched);

  for (const spanId of matched) {
    let current = spanById.get(spanId);
    const guard = new Set<string>();
    while (current?.parentSpanId && !guard.has(current.parentSpanId)) {
      guard.add(current.parentSpanId);
      visible.add(current.parentSpanId);
      current = spanById.get(current.parentSpanId);
    }
  }

  return visible;
}

function attributeText(value: unknown): string {
  if (value == null) return "";
  if (typeof value === "string") return value;
  if (typeof value === "number" || typeof value === "boolean" || typeof value === "bigint") {
    return String(value);
  }
  try {
    return JSON.stringify(value);
  } catch {
    return "";
  }
}
