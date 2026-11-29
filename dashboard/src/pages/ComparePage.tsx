import { useEffect, useRef, useState, type FormEvent } from "react";
import {
  ArrowLeft,
  ArrowLeftRight,
  ArrowUpRight,
  GitCompareArrows,
  LoaderCircle,
  TriangleAlert,
} from "lucide-react";
import { Link, useSearchParams } from "react-router-dom";
import { api, ApiError } from "../api/client";
import type { Span, TraceDetail } from "../types/tracing";
import { EmptyState, ErrorState, LoadingState } from "../components/States";
import { computeBottleneck } from "../lib/bottleneck";
import { displayServiceName, formatCount, formatMs, serviceColors } from "../lib/format";
import { humanizeScenario, traceMeta } from "../lib/traceMeta";

interface Props {
  refreshKey: number;
  onDataStatus: (status: "live" | "unavailable") => void;
}

// Spans arrive from each service in separate OTLP batches, so a trace that just
// finished can still be growing. Re-fetch recent traces quietly for a moment.
const RECENT_TRACE_WINDOW_MS = 30_000;
const REFRESH_DELAYS_MS = [1500, 3000, 5000];
// A just-finished trace can be missing from Jaeger while the first batches are
// still being exported, so retry "not found" briefly before failing.
const NOT_FOUND_RETRY_DELAYS_MS = [400, 700, 1000, 1500];

interface TraceErrors {
  left?: string;
  right?: string;
}

interface FatalError {
  title: string;
  message: string;
}

interface ServiceTiming {
  name: string;
  leftMs: number | null;
  rightMs: number | null;
  deltaMs: number | null;
}

export default function ComparePage({ refreshKey, onDataStatus }: Props) {
  const [searchParams, setSearchParams] = useSearchParams();
  const leftId = (searchParams.get("left") || "").trim();
  const rightId = (searchParams.get("right") || "").trim();
  const hasPair = Boolean(leftId && rightId);

  const [left, setLeft] = useState<TraceDetail | null>(null);
  const [right, setRight] = useState<TraceDetail | null>(null);
  const [loading, setLoading] = useState(hasPair);
  const [fatalError, setFatalError] = useState<FatalError | null>(null);
  const [traceErrors, setTraceErrors] = useState<TraceErrors>({});
  const [collecting, setCollecting] = useState(false);
  const [reloadKey, setReloadKey] = useState(0);
  const [leftInput, setLeftInput] = useState(leftId);
  const [rightInput, setRightInput] = useState(rightId);

  const loadGeneration = useRef(0);
  const refreshTimers = useRef<number[]>([]);
  const scheduledRefreshFor = useRef("");

  useEffect(() => {
    setLeftInput(leftId);
    setRightInput(rightId);
  }, [leftId, rightId]);

  useEffect(() => {
    if (!leftId || !rightId) {
      loadGeneration.current += 1;
      clearRefreshTimers();
      scheduledRefreshFor.current = "";
      setCollecting(false);
      setLeft(null);
      setRight(null);
      setTraceErrors({});
      setFatalError(null);
      setLoading(false);
      return;
    }

    const generation = ++loadGeneration.current;
    clearRefreshTimers();
    scheduledRefreshFor.current = "";
    setCollecting(false);
    setLoading(true);
    setFatalError(null);
    setTraceErrors({});
    setLeft(null);
    setRight(null);

    void (async () => {
      const [leftResult, rightResult] = await Promise.allSettled([
        fetchTraceWhenIndexed(leftId),
        fetchTraceWhenIndexed(rightId),
      ]);
      if (generation !== loadGeneration.current) return;

      const nextErrors: TraceErrors = {};
      if (leftResult.status === "rejected") nextErrors.left = describeTraceError(leftResult.reason);
      if (rightResult.status === "rejected") nextErrors.right = describeTraceError(rightResult.reason);

      const apiResponded = [leftResult, rightResult].some(
        (result) => result.status === "fulfilled" || result.reason instanceof ApiError,
      );
      onDataStatus(apiResponded ? "live" : "unavailable");

      if (leftResult.status === "rejected" && rightResult.status === "rejected") {
        const bothNotFound =
          leftResult.reason instanceof ApiError && leftResult.reason.status === 404 &&
          rightResult.reason instanceof ApiError && rightResult.reason.status === 404;
        setFatalError({
          title: bothNotFound ? "Traces not found" : "Could not load traces",
          message: bothNotFound
            ? "Neither trace is in Jaeger yet. Check the IDs, or wait a moment for the spans to be indexed."
            : [nextErrors.left, nextErrors.right].filter(Boolean).join(" "),
        });
        setLoading(false);
        return;
      }

      if (leftResult.status === "fulfilled") setLeft(leftResult.value);
      if (rightResult.status === "fulfilled") setRight(rightResult.value);
      setTraceErrors(nextErrors);
      setLoading(false);
    })();
  }, [leftId, onDataStatus, refreshKey, reloadKey, rightId]);

  // Quietly refresh both sides once a recent trace is found. The first effect
  // clears these timers whenever the compared traces change or the page unmounts.
  useEffect(() => {
    if (!leftId || !rightId) return;
    // Ignore the previous pair during a query-string transition.
    if ((left && left.traceId !== leftId) || (right && right.traceId !== rightId)) return;
    if (!isRecentTrace(left?.startTime) && !isRecentTrace(right?.startTime)) return;
    const key = `${leftId}:${rightId}`;
    if (scheduledRefreshFor.current === key) return;
    scheduledRefreshFor.current = key;
    setCollecting(true);

    const generation = loadGeneration.current;
    const refreshQuietly = async () => {
      const [leftResult, rightResult] = await Promise.allSettled([api.trace(leftId), api.trace(rightId)]);
      if (generation !== loadGeneration.current) return;
      if (leftResult.status === "fulfilled") setLeft(leftResult.value);
      if (rightResult.status === "fulfilled") setRight(rightResult.value);
    };

    refreshTimers.current = REFRESH_DELAYS_MS.map((delay, index) =>
      window.setTimeout(() => {
        void refreshQuietly().finally(() => {
          if (index === REFRESH_DELAYS_MS.length - 1) {
            refreshTimers.current = [];
            setCollecting(false);
          }
        });
      }, delay),
    );
  }, [left, leftId, right, rightId]);

  useEffect(() => () => {
    loadGeneration.current += 1;
    clearRefreshTimers();
  }, []);

  function clearRefreshTimers() {
    refreshTimers.current.forEach((timer) => window.clearTimeout(timer));
    refreshTimers.current = [];
  }

  function submitPair(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const nextLeft = leftInput.trim();
    const nextRight = rightInput.trim();
    if (!nextLeft || !nextRight) return;
    setLoading(true);
    setSearchParams({ left: nextLeft, right: nextRight });
  }

  function swapSides() {
    if (!leftId || !rightId) return;
    setLoading(true);
    setSearchParams({ left: rightId, right: leftId });
  }

  if (!hasPair) {
    return (
      <div className="compare-page">
        <CompareHeader />
        <section className="panel compare-form-panel">
          <div className="panel-header">
            <div>
              <h2>Compare two traces</h2>
              <p>Paste a left and a right trace ID. Both are loaded directly from Jaeger.</p>
            </div>
          </div>
          <form className="compare-form" onSubmit={submitPair}>
            <label className="compare-field">
              <span>Left trace ID</span>
              <input
                value={leftInput}
                onChange={(event) => setLeftInput(event.target.value)}
                placeholder="Trace ID"
                aria-label="Left trace ID"
                autoComplete="off"
                spellCheck={false}
                required
              />
            </label>
            <label className="compare-field">
              <span>Right trace ID</span>
              <input
                value={rightInput}
                onChange={(event) => setRightInput(event.target.value)}
                placeholder="Trace ID"
                aria-label="Right trace ID"
                autoComplete="off"
                spellCheck={false}
                required
              />
            </label>
            <button
              className="primary-button compare-submit"
              type="submit"
              disabled={!leftInput.trim() || !rightInput.trim()}
            >
              <GitCompareArrows size={15} /> Compare
            </button>
          </form>
          <p className="compare-form-hint">
            Tip: run a scenario from the overview to open a comparison with both IDs filled in.
          </p>
        </section>
      </div>
    );
  }

  if (loading) {
    return (
      <div className="compare-page">
        <CompareHeader />
        <LoadingState label="Loading trace comparison" variant="detail" />
      </div>
    );
  }

  if (fatalError) {
    return (
      <div className="compare-page">
        <CompareHeader />
        <ErrorState
          title={fatalError.title}
          message={fatalError.message}
          retry={() => setReloadKey((key) => key + 1)}
          action={
            <>
              <Link className="secondary-button" to="/compare">Change trace IDs</Link>
              <Link className="secondary-button" to="/">Back to overview</Link>
            </>
          }
        />
      </div>
    );
  }

  if (!left && !right) {
    return (
      <div className="compare-page">
        <CompareHeader />
        <EmptyState title="Nothing to compare" message="Both traces are unavailable." />
      </div>
    );
  }

  return (
    <div className="compare-page">
      <CompareHeader collecting={collecting} onSwap={swapSides} />
      <CompareSummary left={left} right={right} errors={traceErrors} />
      <ServiceTimingPanel left={left} right={right} />
    </div>
  );
}

function CompareHeader({ collecting = false, onSwap }: {
  collecting?: boolean;
  onSwap?: () => void;
}) {
  return (
    <div className="trace-heading compare-heading">
      <div className="breadcrumb">
        <Link to="/"><ArrowLeft size={14} /> Overview</Link>
        <span className="crumb-divider">/</span>
        <span>Compare runs</span>
      </div>
      <div className="compare-heading-actions">
        {collecting && (
          <span className="collecting-badge" title="Spans are still being exported by the services" aria-live="polite">
            <LoaderCircle className="spin" size={11} /> Collecting spans…
          </span>
        )}
        {onSwap && (
          <button className="secondary-button compare-swap" type="button" onClick={onSwap}>
            <ArrowLeftRight size={14} /> Swap
          </button>
        )}
      </div>
    </div>
  );
}

function CompareSummary({ left, right, errors }: {
  left: TraceDetail | null;
  right: TraceDetail | null;
  errors: TraceErrors;
}) {
  const durationDelta = left && right ? right.durationMs - left.durationMs : null;
  const spanDelta = left && right ? right.spans.length - left.spans.length : null;

  return (
    <section className="panel compare-summary-panel" aria-labelledby="compare-summary-heading">
      <div className="panel-header">
        <div>
          <h2 id="compare-summary-heading">Run comparison</h2>
          <p>Side-by-side summary. Δ is the right trace minus the left trace.</p>
        </div>
        <span className="compare-legend">Δ right − left</span>
      </div>
      <div className="compare-summary">
        <TraceSide side="Left" trace={left} error={errors.left} />
        <div className="compare-delta-column">
          <span className="compare-delta-label">Δ duration</span>
          <strong className={`compare-delta ${deltaTone(durationDelta)}`}>{formatSignedMs(durationDelta)}</strong>
          <span className="compare-delta-label">Δ spans</span>
          <strong className="compare-delta">{formatSignedCount(spanDelta)}</strong>
        </div>
        <TraceSide side="Right" trace={right} error={errors.right} />
      </div>
    </section>
  );
}

function TraceSide({ side, trace, error }: {
  side: "Left" | "Right";
  trace: TraceDetail | null;
  error?: string;
}) {
  const label = sideLabel(side, trace);

  return (
    <article className="compare-side">
      <div className="compare-side-head">
        <span className="compare-side-label">{label}</span>
        {trace && (
          <Link className="text-link" to={`/traces/${trace.traceId}`}>
            Open trace <ArrowUpRight size={12} />
          </Link>
        )}
      </div>
      {trace ? (
        <>
          <Link className="compare-trace-id mono" to={`/traces/${trace.traceId}`} title={trace.traceId}>
            {trace.traceId}
          </Link>
          <TraceFacts trace={trace} />
        </>
      ) : (
        <EmptyState
          title={`${side} trace unavailable`}
          message={error || "This trace could not be loaded."}
          icon={<TriangleAlert size={20} />}
        />
      )}
    </article>
  );
}

// Scenario runs tag the baseline/fault phase, which is what makes the two
// sides meaningful. Fall back to the scenario id, then to the plain side name.
function sideLabel(side: "Left" | "Right", trace: TraceDetail | null): string {
  const prefix = side.toUpperCase();
  if (!trace) return prefix;
  const { scenario, phase } = traceMeta(trace);
  const descriptor = humanizeScenario(phase || scenario);
  return descriptor ? `${prefix} · ${descriptor}` : prefix;
}

function TraceFacts({ trace }: { trace: TraceDetail }) {
  const spans = trace.spans;
  const services = new Set(spans.map((span) => span.serviceName));
  const hasError = spans.some((span) => span.status === "error");
  const bottleneck = computeBottleneck(spans, trace.durationMs);
  const status = spans.length === 0 ? null : hasError ? "Error" : "OK";

  return (
    <>
      <dl className="compare-facts">
        <div>
          <dt>Duration</dt>
          <dd>{Number.isFinite(trace.durationMs) ? `${formatMs(trace.durationMs)} ms` : "—"}</dd>
        </div>
        <div><dt>Spans</dt><dd>{formatCount(spans.length)}</dd></div>
        <div><dt>Services</dt><dd>{formatCount(services.size)}</dd></div>
        <div>
          <dt>Status</dt>
          <dd>
            {status ? (
              <i className={`status-pill ${hasError ? "error" : "ok"}`}>{status}</i>
            ) : (
              "—"
            )}
          </dd>
        </div>
      </dl>
      <div className="compare-bottleneck">
        <span>Bottleneck</span>
        {bottleneck ? (
          <>
            <strong>
              {displayServiceName(bottleneck.span.serviceName)} ·{" "}
              <span className="mono">{bottleneck.span.operationName}</span>
            </strong>
            <small>
              {formatMs(bottleneck.selfTimeMs)} ms self time · {Math.round(bottleneck.percentOfTrace)}% of trace
            </small>
          </>
        ) : (
          <strong>—</strong>
        )}
      </div>
    </>
  );
}

function ServiceTimingPanel({ left, right }: {
  left: TraceDetail | null;
  right: TraceDetail | null;
}) {
  const timings = buildServiceTimings(left, right);
  const colors = serviceColors(timings.map((timing) => timing.name));

  return (
    <section className="panel compare-services-panel" aria-labelledby="compare-services-heading">
      <div className="panel-header">
        <div>
          <h2 id="compare-services-heading">Service timing</h2>
          <p>Earliest span per service, used as inbound latency. Sorted by absolute Δ.</p>
        </div>
        <span className="compare-legend">Δ right − left</span>
      </div>
      {timings.length === 0 ? (
        <EmptyState title="No services to compare" message="Neither trace contains any spans." />
      ) : (
        <table className="compare-service-table">
          <thead>
            <tr>
              <th scope="col">Service</th>
              <th scope="col">Left</th>
              <th scope="col">Right</th>
              <th scope="col">Δ</th>
            </tr>
          </thead>
          <tbody>
            {timings.map((timing) => (
              <tr key={timing.name}>
                <th scope="row">
                  <i className="service-dot" style={{ background: colors.get(timing.name) || "var(--accent)" }} />
                  <span>
                    {displayServiceName(timing.name)}
                    <small>{timing.name}</small>
                  </span>
                </th>
                <td>{timing.leftMs != null ? `${formatMs(timing.leftMs)} ms` : "—"}</td>
                <td>{timing.rightMs != null ? `${formatMs(timing.rightMs)} ms` : "—"}</td>
                <td className={`compare-service-delta ${deltaTone(timing.deltaMs)}`}>
                  {formatSignedMs(timing.deltaMs)}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  );
}

function buildServiceTimings(left: TraceDetail | null, right: TraceDetail | null): ServiceTiming[] {
  const names = new Set<string>();
  left?.spans.forEach((span) => names.add(span.serviceName));
  right?.spans.forEach((span) => names.add(span.serviceName));

  const timings = [...names].map((name) => {
    const leftMs = earliestServiceDuration(left, name);
    const rightMs = earliestServiceDuration(right, name);
    return {
      name,
      leftMs,
      rightMs,
      deltaMs: leftMs != null && rightMs != null ? rightMs - leftMs : null,
    };
  });

  timings.sort((a, b) => {
    if (a.deltaMs == null && b.deltaMs == null) return a.name.localeCompare(b.name);
    if (a.deltaMs == null) return 1;
    if (b.deltaMs == null) return -1;
    return Math.abs(b.deltaMs) - Math.abs(a.deltaMs) || a.name.localeCompare(b.name);
  });
  return timings;
}

function earliestServiceDuration(trace: TraceDetail | null, serviceName: string): number | null {
  if (!trace) return null;

  let earliestSpan: Span | null = null;
  let earliestStart: bigint | null = null;
  for (const span of trace.spans) {
    if (span.serviceName !== serviceName) continue;
    let start: bigint;
    try {
      start = BigInt(span.startTimeUnixNano);
    } catch {
      continue;
    }
    if (earliestStart === null || start < earliestStart) {
      earliestStart = start;
      earliestSpan = span;
    }
  }

  if (!earliestSpan || !Number.isFinite(earliestSpan.durationMs)) return null;
  return earliestSpan.durationMs;
}

function formatSignedMs(delta: number | null): string {
  if (delta == null || !Number.isFinite(delta)) return "—";
  if (delta === 0) return "0 ms";
  return `${delta > 0 ? "+" : "−"}${formatMs(Math.abs(delta))} ms`;
}

function formatSignedCount(delta: number | null): string {
  if (delta == null || !Number.isFinite(delta)) return "—";
  if (delta === 0) return "0";
  return `${delta > 0 ? "+" : "−"}${formatCount(Math.abs(delta))}`;
}

function deltaTone(delta: number | null) {
  if (delta == null || delta === 0) return "";
  return delta > 0 ? "is-worse" : "is-better";
}

function describeTraceError(reason: unknown): string {
  if (reason instanceof ApiError) {
    if (reason.status === 404) {
      return "This trace is not in Jaeger yet. It may still be indexing, or the ID may be wrong.";
    }
    return reason.message;
  }
  return reason instanceof Error ? reason.message : "Could not load this trace.";
}

function isRecentTrace(startTime: string | undefined): boolean {
  if (!startTime) return false;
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
