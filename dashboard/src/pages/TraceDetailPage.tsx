import "../styles/detail.css";
import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
} from "react";
import {
  ArrowLeft,
  Check,
  ChevronDown,
  ChevronRight,
  CircleAlert,
  Clock3,
  Copy,
  ExternalLink,
  GitBranch,
  Info,
  Layers,
  LoaderCircle,
  Network,
  Search,
  TriangleAlert,
  X,
} from "lucide-react";
import { Link, useParams } from "react-router-dom";
import { api, ApiError } from "../api/client";
import type { DemoConfig, Span, TraceDetail } from "../types/tracing";
import { EmptyState, ErrorState, LoadingState } from "../components/States";
import { computeBottleneck } from "../lib/bottleneck";
import { copyText } from "../lib/clipboard";
import { computeCriticalPath } from "../lib/criticalPath";
import { computeFindings, type Finding } from "../lib/findings";
import {
  absoluteTime,
  displayServiceName,
  formatCount,
  formatLatency,
  formatMs,
  pluralize,
  serviceColors,
  shortTraceId,
} from "../lib/format";
import { spanMatchesQuery, withAncestorIds } from "../lib/spanSearch";
import { traceMeta } from "../lib/traceMeta";

interface Props {
  refreshKey: number;
  onDataStatus: (status: "live" | "unavailable") => void;
}

type InspectorTab = "overview" | "attributes" | "events";

// Spans arrive from each service in separate OTLP batches, so a trace that just
// finished can still be growing. Re-fetch it quietly a few times right after it starts.
const RECENT_TRACE_WINDOW_MS = 30_000;
const REFRESH_DELAYS_MS = [1500, 3000, 5000];
// A just-finished trace can be missing from Jaeger for a moment while the first
// batches are still being exported, so retry "not found" briefly before failing.
const NOT_FOUND_RETRY_DELAYS_MS = [400, 700, 1000, 1500];
const TIME_TICKS = [0, 0.25, 0.5, 0.75, 1];

export default function TraceDetailPage({ refreshKey, onDataStatus }: Props) {
  const { traceId = "" } = useParams();
  const [trace, setTrace] = useState<TraceDetail | null>(null);
  const [config, setConfig] = useState<DemoConfig | null>(null);
  const [selected, setSelected] = useState<Span | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [errorTitle, setErrorTitle] = useState("TraceFlow API unavailable");
  const [errorStatus, setErrorStatus] = useState<number | null>(null);
  const [collecting, setCollecting] = useState(false);
  const [spanQuery, setSpanQuery] = useState("");
  const [inspectorTab, setInspectorTab] = useState<InspectorTab>("overview");
  const [showCriticalPath, setShowCriticalPath] = useState(false);
  const traceIdCopy = useCopyFeedback();
  const traceJsonCopy = useCopyFeedback();
  const spanCopy = useCopyFeedback();
  const spanSearchInput = useRef<HTMLInputElement>(null);
  const refreshTimers = useRef<number[]>([]);
  const scheduledRefreshFor = useRef("");
  const loadGeneration = useRef(0);

  const load = useCallback(async () => {
    const generation = ++loadGeneration.current;
    setLoading(true);
    setError("");
    setErrorTitle("TraceFlow API unavailable");
    setErrorStatus(null);
    try {
      const [data, configData] = await Promise.all([
        fetchTraceWhenIndexed(traceId),
        api.getConfig().catch(() => null),
      ]);
      if (generation !== loadGeneration.current) return;
      setTrace(data);
      setConfig(configData);
      setSelected(data.spans[0] || null);
      onDataStatus("live");
    } catch (err) {
      if (generation !== loadGeneration.current) return;
      const status = err instanceof ApiError ? err.status : null;
      setErrorStatus(status);
      setErrorTitle(status === 404 ? "Trace not found" : "TraceFlow API unavailable");
      setError(
        status === 404
          ? "This trace is not in Jaeger. It may have expired, or the link may be incomplete."
          : err instanceof Error ? err.message : "Could not load this trace.",
      );
      onDataStatus(status === 404 ? "live" : "unavailable");
    } finally {
      if (generation === loadGeneration.current) setLoading(false);
    }
  }, [onDataStatus, traceId]);

  useEffect(() => { void load(); }, [load, refreshKey]);

  // Quiet refetch: no loading state, keeps the current span selected when it survives.
  const refreshSilently = useCallback(async () => {
    const generation = loadGeneration.current;
    try {
      const data = await api.trace(traceId);
      if (generation !== loadGeneration.current) return;
      setTrace(data);
      setSelected((previous) => {
        if (!previous) return data.spans[0] || null;
        return data.spans.find((span) => span.spanId === previous.spanId) || data.spans[0] || null;
      });
      onDataStatus("live");
    } catch {
      // Keep the last good view; the next scheduled attempt may still succeed.
    }
  }, [onDataStatus, traceId]);

  // Drop pending refetches when the trace changes or the page unmounts.
  useEffect(() => () => {
    refreshTimers.current.forEach((timer) => window.clearTimeout(timer));
    refreshTimers.current = [];
    scheduledRefreshFor.current = "";
  }, [traceId]);

  useEffect(() => {
    if (!trace || trace.traceId !== traceId || !isRecentTrace(trace.startTime)) return;
    // One round of refetches per trace, even if a later batch shifts startTime.
    if (scheduledRefreshFor.current === traceId) return;
    scheduledRefreshFor.current = traceId;

    refreshTimers.current = REFRESH_DELAYS_MS.map((delay, index) =>
      window.setTimeout(() => {
        void refreshSilently().finally(() => {
          if (index === REFRESH_DELAYS_MS.length - 1) {
            refreshTimers.current = [];
            setCollecting(false);
          }
        });
      }, delay),
    );
    setCollecting(true);
  }, [refreshSilently, trace, traceId]);

  if (loading) return <LoadingState label="Loading trace detail" variant="detail" />;
  if (error) {
    return (
      <ErrorState
        title={errorTitle}
        message={error}
        retry={errorStatus === 404 ? undefined : load}
        action={errorStatus === 404 ? <Link className="secondary-button" to="/traces">Back to traces</Link> : undefined}
      />
    );
  }
  if (!trace) return <EmptyState title="Trace unavailable" />;

  const spans = [...trace.spans].sort((a, b) => startNano(a) - startNano(b));
  const services = new Set(spans.map((span) => span.serviceName));
  const errorSpan = spans.find((span) => span.status === "error");
  const bottleneck = computeBottleneck(spans, trace.durationMs);
  const findings = computeFindings(trace, bottleneck);
  const configuredDelay = bottleneck ? configuredDelayFor(bottleneck.span.serviceName, config) : null;
  const colors = serviceColors(services);
  const traceStart = spans.length ? Math.min(...spans.map(startNano)) : 0;
  const traceDuration = trace.durationMs > 0 ? trace.durationMs : 1;
  const meta = traceMeta(trace);
  const criticalPath = showCriticalPath ? new Set(computeCriticalPath(spans)) : null;
  const jaegerUrl = `http://localhost:16686/trace/${encodeURIComponent(traceId)}`;
  const activeQuery = spanQuery.trim();
  const searchActive = activeQuery.length > 0;
  const matchedIds = new Set(
    searchActive ? spans.filter((span) => spanMatchesQuery(span, activeQuery)).map((span) => span.spanId) : [],
  );
  const visibleIds = searchActive ? withAncestorIds(spans, matchedIds) : null;

  function copyTraceId() {
    void traceIdCopy.copy(traceId);
  }

  return (
    <div className="detail-page">
      <div className="trace-heading">
        <div className="breadcrumb">
          <Link to="/traces"><ArrowLeft size={14} /> Traces</Link>
          <span className="crumb-divider">/</span>
          <span className="mono trace-id-full" title={traceId}>{traceId}</span>
          <button className="copy-button" onClick={copyTraceId} title={traceIdCopy.copied ? "Copied" : "Copy trace ID"} aria-label={traceIdCopy.copied ? "Trace ID copied" : "Copy trace ID"}>
            {traceIdCopy.copied ? <Check size={13} /> : <Copy size={13} />}
          </button>
          {collecting && (
            <span className="collecting-badge" title="Spans are still being exported by the services" aria-live="polite">
              <LoaderCircle className="spin" size={11} /> Collecting spans…
            </span>
          )}
        </div>
        <div className="trace-heading-meta">
          <span className="trace-started">
            {meta.scenario && (
              <span
                className="scenario-tag trace-meta-tag"
                title={`Scenario ${meta.scenario}${meta.phase ? `, phase ${meta.phase}` : ""}`}
              >
                {meta.scenario}{meta.phase ? ` · ${meta.phase}` : ""}
              </span>
            )}
            <span>Started {absoluteTime(trace.startTime)}</span>
          </span>
          <button
            type="button"
            className={`copy-action ${traceJsonCopy.copied ? "is-copied" : ""}`}
            onClick={() => void traceJsonCopy.copy(JSON.stringify(trace, null, 2))}
            title={traceJsonCopy.copied ? "Copied trace JSON" : "Copy trace JSON"}
            aria-label={traceJsonCopy.copied ? "Trace JSON copied" : "Copy trace JSON"}
          >
            {traceJsonCopy.copied ? <Check size={12} aria-hidden="true" /> : <Copy size={12} aria-hidden="true" />}
            <span>{traceJsonCopy.copied ? "Copied" : "Copy JSON"}</span>
          </button>
          <a
            className="jaeger-link"
            href={jaegerUrl}
            target="_blank"
            rel="noreferrer"
            aria-label={`Open trace ${traceId} in Jaeger (opens in a new tab)`}
            title="Open this trace in Jaeger"
          >
            Open in Jaeger <ExternalLink size={12} aria-hidden="true" />
          </a>
        </div>
      </div>

      <section className="detail-metrics" aria-label="Trace metrics">
        <DetailMetric label="Duration" value={`${formatMs(trace.durationMs)} ms`} icon={<Clock3 size={14} />} />
        <DetailMetric label="Spans" value={formatCount(spans.length)} icon={<Layers size={14} />} />
        <DetailMetric label="Services" value={formatCount(services.size)} icon={<Network size={14} />} />
        <DetailMetric
          label="Status"
          value={errorSpan ? "Error" : "OK"}
          icon={errorSpan ? <CircleAlert size={14} /> : <Check size={14} />}
          error={Boolean(errorSpan)}
        />
      </section>

      {bottleneck ? (
        <section className="bottleneck-banner">
          <div className="bottleneck-icon"><TriangleAlert size={17} /></div>
          <div className="bottleneck-copy">
            <span className="bottleneck-label">Measured bottleneck · longest self-time</span>
            <strong>{displayServiceName(bottleneck.span.serviceName)} · <span className="mono">{bottleneck.span.operationName}</span></strong>
            <p>Span duration minus time covered by direct child spans.</p>
            {configuredDelay && (
              <small>Current simulator {configuredDelay.label.toLowerCase()} delay: {configuredDelay.value} ms</small>
            )}
            {errorSpan && <small>Trace contains errors; this measures latency, not the cause.</small>}
          </div>
          <div className="bottleneck-duration">
            <strong>{formatMs(bottleneck.selfTimeMs)} ms</strong>
            <span>{trace.durationMs > 0 ? `${Math.round(bottleneck.percentOfTrace)}% of trace` : "Trace duration unavailable"}</span>
          </div>
        </section>
      ) : (
        <section className="bottleneck-banner unavailable">
          <span>Not enough span data to identify a bottleneck.</span>
        </section>
      )}

      {findings.length > 0 && (
        <section className="panel findings-panel" aria-labelledby="findings-heading">
          <div className="panel-header">
            <div>
              <h2 id="findings-heading">Findings</h2>
              <p>Deterministic read of span timing and parentage.</p>
            </div>
            <span className="findings-count">{pluralize(findings.length, "finding")}</span>
          </div>
          <ul className="findings-list">
            {findings.map((finding) => (
              <li className={`finding ${finding.tone}`} key={finding.id}>
                <span className="finding-marker" aria-hidden="true">{findingIcon(finding.tone)}</span>
                <div className="finding-copy">
                  <h3>{finding.title}</h3>
                  <p>{finding.detail}</p>
                </div>
              </li>
            ))}
          </ul>
        </section>
      )}

      <div className="detail-grid">
        <section className="panel waterfall-panel">
          <div className="panel-header waterfall-header">
            <div>
              <h2>Span waterfall</h2>
              <p>{pluralize(spans.length, "span")} ordered by start time.</p>
            </div>
            <div className="waterfall-tools">
              <div className="span-search">
                <Search size={13} aria-hidden="true" />
                <input
                  type="search"
                  ref={spanSearchInput}
                  value={spanQuery}
                  onChange={(event) => setSpanQuery(event.target.value)}
                  onKeyDown={(event) => {
                    if (event.key === "Escape" && spanQuery) {
                      event.preventDefault();
                      setSpanQuery("");
                    }
                  }}
                  placeholder="Find span, service, attribute"
                  aria-label="Find span, service, attribute"
                  autoComplete="off"
                  spellCheck={false}
                />
                {spanQuery && (
                  <button
                    type="button"
                    className="clear-button"
                    aria-label="Clear span search"
                    title="Clear span search"
                    onClick={() => {
                      setSpanQuery("");
                      spanSearchInput.current?.focus();
                    }}
                  >
                    <X size={12} aria-hidden="true" />
                  </button>
                )}
              </div>
              <button
                type="button"
                className="critical-path-toggle"
                aria-pressed={showCriticalPath}
                aria-controls={spans.length > 0 ? "trace-waterfall" : undefined}
                onClick={() => setShowCriticalPath((value) => !value)}
                title="Highlight the chain of spans that explains the trace's wall time"
              >
                <GitBranch size={13} aria-hidden="true" />
                Critical path
              </button>
              <span className="span-search-count" aria-live="polite">
                {searchActive ? pluralize(matchedIds.size, "match", "matches") : ""}
              </span>
            </div>
            <div className="waterfall-legend" aria-label="Service colors">
              {[...colors].map(([name, color]) => (
                <span key={name}><i style={{ background: color }} />{displayServiceName(name)}</span>
              ))}
            </div>
          </div>
          {spans.length === 0 ? <EmptyState title="No spans" /> : (
            <div className="waterfall" id="trace-waterfall" onKeyDown={handleWaterfallKeyDown}>
              <div className="waterfall-axis" aria-hidden="true">
                <span />
                <div className="waterfall-axis-track">
                  {TIME_TICKS.map((tick, index) => (
                    <span
                      key={tick}
                      className={`axis-tick ${index === 0 ? "first" : ""} ${index === TIME_TICKS.length - 1 ? "last" : ""}`}
                      style={{ left: `${tick * 100}%` }}
                    >
                      {formatMs(traceDuration * tick)}{index === TIME_TICKS.length - 1 ? " ms" : ""}
                    </span>
                  ))}
                </div>
                <span />
              </div>
              {spans.map((span) => {
                const offset = Math.min(100, Math.max(0, ((startNano(span) - traceStart) / 1_000_000 / traceDuration) * 100));
                const width = Math.min(100 - offset, Math.max(0.6, (span.durationMs / traceDuration) * 100));
                const color = colors.get(span.serviceName) || "var(--accent)";
                const onCriticalPath = criticalPath?.has(span.spanId) ?? false;
                const dimmed = searchActive && !matchedIds.has(span.spanId);
                const rowClasses = [
                  "waterfall-row",
                  selected?.spanId === span.spanId ? "selected" : "",
                  onCriticalPath ? "on-critical" : "",
                  criticalPath && !onCriticalPath ? "off-critical" : "",
                  dimmed ? "is-search-dim" : "",
                ].filter(Boolean).join(" ");
                return (
                  <button
                    className={rowClasses}
                    key={span.spanId}
                    onClick={() => setSelected(span)}
                    aria-pressed={selected?.spanId === span.spanId}
                    aria-label={`${span.operationName} on ${span.serviceName}, ${formatMs(span.durationMs)} milliseconds${onCriticalPath ? ", on the critical path" : ""}`}
                  >
                    <div className="waterfall-label">
                      <i className="service-dot" style={{ background: color }} />
                      <div>
                        <strong>{span.operationName}</strong>
                        <small>{displayServiceName(span.serviceName)} · {shortTraceId(span.spanId, 8)}</small>
                      </div>
                    </div>
                    <div className="waterfall-track">
                      <i
                        className={`waterfall-bar ${span.status}`}
                        style={{ left: `${offset}%`, width: `${width}%`, "--bar-color": color } as CSSProperties}
                      />
                    </div>
                    <b>{formatMs(span.durationMs)}<span> ms</span></b>
                  </button>
                );
              })}
            </div>
          )}
        </section>

        <section className="panel span-panel">
          <div className="panel-header span-panel-header">
            <div><h2>Span details</h2><p>Selected span attributes and events.</p></div>
            {selected && (
              <button
                type="button"
                className={`copy-action ${spanCopy.copied ? "is-copied" : ""}`}
                onClick={() => void spanCopy.copy(JSON.stringify(selected, null, 2))}
                title={spanCopy.copied ? "Copied span JSON" : "Copy span JSON"}
                aria-label={spanCopy.copied ? "Span JSON copied" : "Copy span JSON"}
              >
                {spanCopy.copied ? <Check size={12} aria-hidden="true" /> : <Copy size={12} aria-hidden="true" />}
                <span>{spanCopy.copied ? "Copied" : "Copy span"}</span>
              </button>
            )}
          </div>
          {selected ? (
            <div className="span-details">
              <div className="detail-name">
                <i className={`status-dot ${selected.status === "error" ? "degraded" : selected.status === "ok" ? "healthy" : "neutral"}`} />
                <div>
                  <strong>{selected.operationName}</strong>
                  <small>
                    {displayServiceName(selected.serviceName)} · {selected.serviceName}
                    {selected.kind ? ` · ${selected.kind} span` : ""}
                  </small>
                </div>
              </div>

              <div className="inspector-tabs" role="group" aria-label="Span details sections">
                <InspectorTabButton tab="overview" current={inspectorTab} onSelect={setInspectorTab}>Overview</InspectorTabButton>
                <InspectorTabButton tab="attributes" current={inspectorTab} onSelect={setInspectorTab} count={Object.keys(selected.attributes).length}>Attributes</InspectorTabButton>
                <InspectorTabButton tab="events" current={inspectorTab} onSelect={setInspectorTab} count={selected.events.length}>Events</InspectorTabButton>
              </div>

              {inspectorTab === "overview" && (
                <dl className="inspector-list">
                  <div><dt>Span ID</dt><dd className="mono">{selected.spanId}</dd></div>
                  <div><dt>Parent span</dt><dd className="mono">{selected.parentSpanId || "Root span"}</dd></div>
                  <div><dt>Kind</dt><dd>{selected.kind ? selected.kind[0].toUpperCase() + selected.kind.slice(1) : "—"}</dd></div>
                  <div><dt>Status</dt><dd>{selected.status === "unset" ? "Unset" : selected.status === "error" ? "Error" : "OK"}</dd></div>
                  <div><dt>Duration</dt><dd>{formatLatency(selected.durationMs)}</dd></div>
                </dl>
              )}

              {inspectorTab === "attributes" && (
                Object.keys(selected.attributes).length > 0 ? (
                  <div className="attribute-list">
                    {Object.entries(selected.attributes).map(([key, value]) => (
                      <div key={key}><span>{key}</span><code>{formatAttributeValue(value)}</code></div>
                    ))}
                  </div>
                ) : <p className="inspector-empty">This span has no attributes.</p>
              )}

              {inspectorTab === "events" && (
                selected.events.length > 0 ? (
                  <div className="event-list">
                    {selected.events.map((event, index) => (
                      <div className="event-card" key={index}>
                        <strong>{eventName(event)}</strong>
                        <pre>{JSON.stringify(event, null, 2)}</pre>
                      </div>
                    ))}
                  </div>
                ) : <p className="inspector-empty">This span has no events.</p>
              )}
            </div>
          ) : <EmptyState title="Select a span" />}
        </section>
      </div>

      <section className="panel tree-panel">
        <div className="panel-header">
          <div>
            <h2>Span tree</h2>
            <p>
              {searchActive
                ? "Matching spans and their ancestors; clear the search to collapse branches."
                : "Call hierarchy; use the chevrons to collapse branches."}
            </p>
          </div>
        </div>
        <SpanTree
          spans={spans}
          colors={colors}
          selectedId={selected?.spanId}
          onSelect={setSelected}
          visibleIds={visibleIds}
          searchQuery={activeQuery}
        />
      </section>
    </div>
  );
}

function InspectorTabButton({ tab, current, onSelect, count, children }: {
  tab: InspectorTab;
  current: InspectorTab;
  onSelect: (tab: InspectorTab) => void;
  count?: number;
  children: ReactNode;
}) {
  return (
    <button
      type="button"
      aria-pressed={current === tab}
      className={current === tab ? "active" : ""}
      onClick={() => onSelect(tab)}
    >
      {children}{count != null && <span className="tab-count">{count}</span>}
    </button>
  );
}

function SpanTree({ spans, colors, selectedId, onSelect, visibleIds, searchQuery }: {
  spans: Span[];
  colors: Map<string, string>;
  selectedId?: string;
  onSelect: (span: Span) => void;
  visibleIds: Set<string> | null;
  searchQuery: string;
}) {
  const [collapsed, setCollapsed] = useState<Set<string>>(new Set());
  const searching = visibleIds !== null;

  const children = useMemo(() => {
    const map = new Map<string, Span[]>();
    for (const span of spans) {
      const key = span.parentSpanId || "__root";
      map.set(key, [...(map.get(key) || []), span]);
    }
    return map;
  }, [spans]);

  function toggle(spanId: string) {
    setCollapsed((previous) => {
      const next = new Set(previous);
      if (next.has(spanId)) next.delete(spanId);
      else next.add(spanId);
      return next;
    });
  }

  function render(span: Span, depth: number): JSX.Element | null {
    // While searching, unrelated branches disappear but ancestors of a match
    // stay in place so the remaining tree keeps its shape.
    if (visibleIds && !visibleIds.has(span.spanId)) return null;

    const nested = children.get(span.spanId) || [];
    const isCollapsed = !searching && collapsed.has(span.spanId);
    return (
      <div className="tree-node" key={span.spanId}>
        <div className={`tree-row ${selectedId === span.spanId ? "selected" : ""}`} style={{ paddingLeft: `${10 + depth * 18}px` }}>
          <button
            className="tree-toggle"
            onClick={() => toggle(span.spanId)}
            disabled={nested.length === 0 || searching}
            title={searching && nested.length > 0 ? "Branches stay open while searching" : undefined}
            aria-label={nested.length && !searching ? `${isCollapsed ? "Expand" : "Collapse"} ${span.operationName}` : undefined}
          >
            {nested.length ? (isCollapsed ? <ChevronRight size={14} /> : <ChevronDown size={14} />) : <span className="tree-spacer" />}
          </button>
          <button className="tree-main" onClick={() => onSelect(span)}>
            <i className="service-dot" style={{ background: colors.get(span.serviceName) || "var(--accent)" }} />
            <strong>{span.operationName}</strong>
            <small>{displayServiceName(span.serviceName)}</small>
            <b>{formatMs(span.durationMs)} ms</b>
          </button>
        </div>
        {!isCollapsed && nested.map((child) => render(child, depth + 1))}
      </div>
    );
  }

  if (searching && visibleIds.size === 0) {
    return (
      <div className="span-tree">
        <div className="span-tree-empty" role="status">
          <strong>No spans match</strong>
          <span>Nothing in this trace matches “{searchQuery}”.</span>
        </div>
      </div>
    );
  }

  const roots = children.get("__root") || spans.filter((span) => !span.parentSpanId);
  return roots.length ? <div className="span-tree">{roots.map((root) => render(root, 0))}</div> : <EmptyState title="No hierarchy available" />;
}

function handleWaterfallKeyDown(event: ReactKeyboardEvent<HTMLDivElement>) {
  if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;

  const target = event.target;
  if (!(target instanceof Element) || !target.classList.contains("waterfall-row")) return;

  const rows = Array.from(event.currentTarget.querySelectorAll<HTMLButtonElement>("button.waterfall-row"));
  const index = rows.indexOf(target as HTMLButtonElement);
  if (index < 0) return;

  // Move focus only: Enter and Space still select through the native button.
  event.preventDefault();
  const nextIndex = event.key === "ArrowDown"
    ? Math.min(rows.length - 1, index + 1)
    : Math.max(0, index - 1);
  rows[nextIndex]?.focus();
}

function useCopyFeedback(resetMs = 1600) {
  const [copied, setCopied] = useState(false);
  const timer = useRef<number | null>(null);

  useEffect(() => () => {
    if (timer.current) window.clearTimeout(timer.current);
  }, []);

  const copy = useCallback(async (text: string) => {
    const success = await copyText(text);
    if (!success) return false;

    setCopied(true);
    if (timer.current) window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => setCopied(false), resetMs);
    return true;
  }, [resetMs]);

  return { copied, copy };
}

function DetailMetric({ label, value, icon, error }: { label: string; value: string; icon: ReactNode; error?: boolean }) {
  return (
    <div className={`detail-metric ${error ? "error" : ""}`}>
      <span className="detail-metric-label">{icon}{label}</span>
      <strong>{value}</strong>
    </div>
  );
}

function findingIcon(tone: Finding["tone"]) {
  if (tone === "error") return <CircleAlert size={14} />;
  if (tone === "warning") return <TriangleAlert size={14} />;
  return <Info size={14} />;
}

function startNano(span: Span) {
  const value = Number(span.startTimeUnixNano);
  return Number.isFinite(value) ? value : 0;
}

function isRecentTrace(startTime: string) {
  // RFC3339Nano may carry 9 fractional digits; keep the 3 that Date.parse expects.
  const startedAt = Date.parse(startTime.replace(/(\.\d{3})\d+/, "$1"));
  return Number.isFinite(startedAt) && Date.now() - startedAt <= RECENT_TRACE_WINDOW_MS;
}

async function fetchTraceWhenIndexed(traceId: string): Promise<TraceDetail> {
  for (let attempt = 0; ; attempt += 1) {
    try {
      return await api.trace(traceId);
    } catch (err) {
      const notIndexedYet = err instanceof ApiError && err.status === 404;
      if (!notIndexedYet || attempt >= NOT_FOUND_RETRY_DELAYS_MS.length) throw err;
      await delay(NOT_FOUND_RETRY_DELAYS_MS[attempt]);
    }
  }
}

function delay(ms: number) {
  return new Promise((resolve) => window.setTimeout(resolve, ms));
}

function configuredDelayFor(serviceName: string, config: DemoConfig | null) {
  if (!config) return null;
  if (serviceName === "payment-service" && config.payment.delayMs > 0) {
    return { label: "Payment", value: config.payment.delayMs };
  }
  if (serviceName === "inventory-service" && config.inventory.delayMs > 0) {
    return { label: "Inventory", value: config.inventory.delayMs };
  }
  return null;
}

function formatAttributeValue(value: unknown) {
  if (typeof value === "string") return value;
  if (value == null) return String(value);
  if (typeof value === "object") return JSON.stringify(value);
  return String(value);
}

function eventName(event: unknown) {
  if (event && typeof event === "object" && "name" in event) {
    const name = (event as { name?: unknown }).name;
    if (typeof name === "string") return name;
  }
  return "Event";
}
