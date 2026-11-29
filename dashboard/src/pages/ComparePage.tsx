import "../styles/compare.css";
import { useEffect, useRef, useState, type FormEvent } from "react";
import {
  ArrowLeft,
  ArrowLeftRight,
  ArrowUpRight,
  Check,
  Copy,
  GitCompareArrows,
  History,
  LoaderCircle,
  RotateCw,
  TriangleAlert,
} from "lucide-react";
import { Link, useSearchParams } from "react-router-dom";
import { api, ApiError } from "../api/client";
import type { Span, TraceDetail, TraceSummary } from "../types/tracing";
import { EmptyState, ErrorState, LoadingState } from "../components/States";
import { computeBottleneck, type Bottleneck } from "../lib/bottleneck";
import {
  displayServiceName,
  formatCount,
  formatMs,
  pluralize,
  serviceColors,
  shortTraceId,
} from "../lib/format";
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

type Side = "Left" | "Right";
type FindingTone = "better" | "worse" | "same" | "moved";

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

interface TraceFactsData {
  serviceCount: number;
  errorCount: number;
  bottleneck: Bottleneck | null;
}

interface ComparisonFinding {
  id: string;
  title: string;
  detail: string;
  tone: FindingTone;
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
  const [latestLoading, setLatestLoading] = useState(false);
  const [latestMessage, setLatestMessage] = useState("");
  const [latestError, setLatestError] = useState(false);

  const loadGeneration = useRef(0);
  const refreshTimers = useRef<number[]>([]);
  const scheduledRefreshFor = useRef("");
  const latestRequest = useRef(0);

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
    latestRequest.current += 1;
    clearRefreshTimers();
  }, []);

  function clearRefreshTimers() {
    refreshTimers.current.forEach((timer) => window.clearTimeout(timer));
    refreshTimers.current = [];
  }

  function clearLatestNotice() {
    latestRequest.current += 1;
    setLatestLoading(false);
    setLatestMessage("");
    setLatestError(false);
  }

  function retryPair() {
    clearLatestNotice();
    setLoading(true);
    setReloadKey((key) => key + 1);
  }

  function applyPair(
    nextLeft: string,
    nextRight: string,
    options?: { preserveLatestNotice?: boolean },
  ) {
    const leftValue = nextLeft.trim();
    const rightValue = nextRight.trim();
    if (!leftValue || !rightValue) return;
    // A manual pair change supersedes any in-flight "latest pair" lookup.
    if (!options?.preserveLatestNotice) clearLatestNotice();
    setLoading(true);
    if (leftValue === leftId && rightValue === rightId) {
      // Re-submitting the same pair still means "load it again".
      setReloadKey((key) => key + 1);
      return;
    }
    setSearchParams({ left: leftValue, right: rightValue });
  }

  function submitPair(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    applyPair(leftInput, rightInput);
  }

  function swapSides() {
    if (!leftId || !rightId) return;
    applyPair(rightId, leftId);
  }

  async function useLatestPair() {
    const request = ++latestRequest.current;
    setLatestLoading(true);
    setLatestError(false);
    setLatestMessage("");
    try {
      const recent = await api.traces(new URLSearchParams({ limit: "20" }));
      if (request !== latestRequest.current) return;
      onDataStatus("live");
      const pair = pickLatestPair(recent);
      if (!pair) {
        setLatestMessage("No recent traces yet. Run a checkout or seed traffic from the overview.");
        return;
      }
      const [baseline, comparison] = pair;
      const leftLabel = runDescriptor(baseline, "Left");
      const rightLabel = runDescriptor(comparison, "Right");
      const pairLabel =
        baseline.scenario || baseline.phase || comparison.scenario || comparison.phase
          ? `${leftLabel} → ${rightLabel}`
          : "latest two traces";
      const message =
        `Selected ${pairLabel} · ` +
        `${shortTraceId(baseline.traceId, 8)} / ${shortTraceId(comparison.traceId, 8)}`;
      setLeftInput(baseline.traceId);
      setRightInput(comparison.traceId);
      applyPair(baseline.traceId, comparison.traceId, { preserveLatestNotice: true });
      setLatestMessage(message);
    } catch (err) {
      if (request !== latestRequest.current) return;
      setLatestError(true);
      setLatestMessage(err instanceof Error ? err.message : "Could not load recent traces.");
      onDataStatus("unavailable");
    } finally {
      if (request === latestRequest.current) setLatestLoading(false);
    }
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
          <div className="compare-fill-row">
            <button
              className="secondary-button compare-fill-button"
              type="button"
              onClick={() => { void useLatestPair(); }}
              disabled={latestLoading}
              aria-busy={latestLoading}
            >
              {latestLoading ? <LoaderCircle className="spin" size={13} /> : <History size={13} />}
              {latestLoading ? "Finding latest pair…" : "Use latest two demo traces"}
            </button>
            {latestMessage && (
              <span
                className={`compare-fill-note${latestError ? " is-error" : ""}`}
                role="status"
                aria-live="polite"
              >
                {latestMessage}
              </span>
            )}
          </div>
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
          retry={retryPair}
          action={
            <>
              <Link className="secondary-button" to="/compare" onClick={clearLatestNotice}>
                Change trace IDs
              </Link>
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
      <CompareHeader collecting={collecting} onSwap={swapSides} onReload={retryPair} />
      <CompareSummary left={left} right={right} errors={traceErrors} onRetry={retryPair} />
      {left && right && <WhatChanged left={left} right={right} />}
      <ServiceTimingPanel left={left} right={right} />
    </div>
  );
}

function CompareHeader({ collecting = false, onSwap, onReload }: {
  collecting?: boolean;
  onSwap?: () => void;
  onReload?: () => void;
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
        {onReload && (
          <button className="secondary-button compare-reload" type="button" onClick={onReload}>
            <RotateCw size={13} /> Reload pair
          </button>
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

function CompareSummary({ left, right, errors, onRetry }: {
  left: TraceDetail | null;
  right: TraceDetail | null;
  errors: TraceErrors;
  onRetry: () => void;
}) {
  const durationDelta = left && right ? right.durationMs - left.durationMs : null;
  const spanDelta = left && right ? right.spans.length - left.spans.length : null;
  const leftFacts = readTraceFacts(left);
  const rightFacts = readTraceFacts(right);
  const errorChange = describeErrorChange(leftFacts, rightFacts);
  const bottleneckShift = describeBottleneckShift(leftFacts, rightFacts);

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
        <TraceSide side="Left" trace={left} error={errors.left} onRetry={onRetry} />
        <div className="compare-delta-column">
          <div className="compare-delta-item">
            <span className="compare-delta-label">Δ duration</span>
            <strong className={`compare-delta ${deltaTone(durationDelta)}`}>{formatSignedMs(durationDelta)}</strong>
          </div>
          <div className="compare-delta-item">
            <span className="compare-delta-label">Δ spans</span>
            <strong className="compare-delta">{formatSignedCount(spanDelta)}</strong>
          </div>
          <div className="compare-delta-item">
            <span className="compare-delta-label">Errors</span>
            <strong
              className={`compare-delta-text is-${errorChange.tone}`}
              title={errorChange.detail}
            >
              {errorChange.value}
            </strong>
          </div>
          <div className="compare-delta-item">
            <span className="compare-delta-label">Bottleneck</span>
            <strong
              className={`compare-delta-text is-${bottleneckShift.tone}`}
              title={bottleneckShift.detail}
            >
              {bottleneckShift.value}
            </strong>
          </div>
        </div>
        <TraceSide side="Right" trace={right} error={errors.right} onRetry={onRetry} />
      </div>
    </section>
  );
}

function TraceSide({ side, trace, error, onRetry }: {
  side: Side;
  trace: TraceDetail | null;
  error?: string;
  onRetry: () => void;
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
          <div className="compare-id-row">
            <Link className="compare-trace-id mono" to={`/traces/${trace.traceId}`} title={trace.traceId}>
              {trace.traceId}
            </Link>
            <CopyTraceButton value={trace.traceId} />
          </div>
          <TraceFacts trace={trace} />
        </>
      ) : (
        <EmptyState
          title={`${side} trace unavailable`}
          message={error || "This trace could not be loaded."}
          icon={<TriangleAlert size={20} />}
          action={
            <button className="secondary-button" type="button" onClick={onRetry}>
              <RotateCw size={13} /> Retry
            </button>
          }
        />
      )}
    </article>
  );
}

// Scenario runs tag the baseline/fault phase, which is what makes the two
// sides meaningful. Fall back to the scenario id, then to the plain side name.
function sideLabel(side: Side, trace: TraceDetail | null): string {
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

function WhatChanged({ left, right }: { left: TraceDetail; right: TraceDetail }) {
  const findings = buildComparisonFindings(left, right);

  return (
    <section className="panel compare-findings-panel" aria-labelledby="compare-findings-heading">
      <div className="panel-header">
        <div>
          <h2 id="compare-findings-heading">What changed</h2>
          <p>Deterministic read of the two runs, measured right minus left.</p>
        </div>
        <span className="compare-findings-count">{pluralize(findings.length, "finding")}</span>
      </div>
      <ul className="compare-findings">
        {findings.map((finding) => (
          <li className={`compare-finding is-${finding.tone}`} key={finding.id}>
            <span className="compare-finding-mark" aria-hidden="true" />
            <div className="compare-finding-body">
              <h3>{finding.title}</h3>
              <p>{finding.detail}</p>
            </div>
            <span className="compare-finding-tone">{findingToneLabel(finding.tone)}</span>
          </li>
        ))}
      </ul>
    </section>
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

function readTraceFacts(trace: TraceDetail | null): TraceFactsData | null {
  if (!trace) return null;
  const services = new Set(trace.spans.map((span) => span.serviceName));
  const errorCount = trace.spans.filter((span) => span.status === "error").length;
  return {
    serviceCount: services.size,
    errorCount,
    bottleneck: computeBottleneck(trace.spans, trace.durationMs),
  };
}

function describeErrorChange(left: TraceFactsData | null, right: TraceFactsData | null): {
  value: string;
  detail: string;
  tone: FindingTone;
} {
  if (!left || !right) {
    return { value: "—", detail: "Both traces are needed for a comparison.", tone: "same" };
  }
  const errorDelta = right.errorCount - left.errorCount;
  const detail = `${pluralize(left.errorCount, "error span")} on the left, ${pluralize(right.errorCount, "error span")} on the right.`;

  if (left.errorCount === 0 && right.errorCount === 0) {
    return { value: "None → None", detail: "No error spans on either side.", tone: "same" };
  }
  if (errorDelta > 0) {
    return {
      value: left.errorCount === 0 ? "None → Error" : "Error → Error",
      detail,
      tone: "worse",
    };
  }
  if (errorDelta < 0) {
    return {
      value: right.errorCount === 0 ? "Error → None" : "Error → Error",
      detail,
      tone: "better",
    };
  }
  return { value: "Error → Error", detail, tone: "same" };
}

function describeBottleneckShift(left: TraceFactsData | null, right: TraceFactsData | null): {
  value: string;
  detail: string;
  tone: FindingTone;
} {
  if (!left || !right) {
    return { value: "—", detail: "Both traces are needed for a comparison.", tone: "same" };
  }
  const leftBottleneck = left.bottleneck;
  const rightBottleneck = right.bottleneck;

  if (!leftBottleneck && !rightBottleneck) {
    return { value: "None → None", detail: "Neither trace has a measured bottleneck.", tone: "same" };
  }
  if (!leftBottleneck && rightBottleneck) {
    return {
      value: "New on right",
      detail: `${displayServiceName(rightBottleneck.span.serviceName)} · ${rightBottleneck.span.operationName}`,
      tone: "moved",
    };
  }
  if (leftBottleneck && !rightBottleneck) {
    return {
      value: "Only on left",
      detail: `${displayServiceName(leftBottleneck.span.serviceName)} · ${leftBottleneck.span.operationName}`,
      tone: "moved",
    };
  }
  if (!leftBottleneck || !rightBottleneck) {
    return { value: "—", detail: "Bottleneck data is incomplete.", tone: "same" };
  }

  const sameSpan =
    leftBottleneck.span.serviceName === rightBottleneck.span.serviceName &&
    leftBottleneck.span.operationName === rightBottleneck.span.operationName;
  if (sameSpan) {
    return {
      value: "Held",
      detail: `${displayServiceName(leftBottleneck.span.serviceName)} · ${leftBottleneck.span.operationName} · ` +
        `${formatMs(leftBottleneck.selfTimeMs)} → ${formatMs(rightBottleneck.selfTimeMs)} ms`,
      tone: "same",
    };
  }

  const sameService =
    leftBottleneck.span.serviceName === rightBottleneck.span.serviceName;
  return {
    value: sameService
      ? "Operation changed"
      : `${displayServiceName(leftBottleneck.span.serviceName)} → ${displayServiceName(rightBottleneck.span.serviceName)}`,
    detail: `${leftBottleneck.span.operationName} → ${rightBottleneck.span.operationName}`,
    tone: "moved",
  };
}

function buildComparisonFindings(left: TraceDetail, right: TraceDetail): ComparisonFinding[] {
  const findings: ComparisonFinding[] = [];
  const rightName = runDescriptor(right, "Right");
  const leftFacts = readTraceFacts(left);
  const rightFacts = readTraceFacts(right);
  const leftErrors = leftFacts?.errorCount ?? 0;
  const rightErrors = rightFacts?.errorCount ?? 0;

  // Duration.
  const durationDelta = right.durationMs - left.durationMs;
  if (Number.isFinite(durationDelta) && Number.isFinite(left.durationMs) && Number.isFinite(right.durationMs)) {
    if (durationDelta === 0) {
      findings.push({
        id: "duration",
        tone: "same",
        title: "Durations match",
        detail: `Both runs completed in ${formatMs(left.durationMs)} ms.`,
      });
    } else {
      const slower = durationDelta > 0;
      const percent = left.durationMs > 0
        ? ` (${formatSignedPercent((durationDelta / left.durationMs) * 100)})`
        : "";
      findings.push({
        id: "duration",
        tone: slower ? "worse" : "better",
        title: `${rightName} is ${formatMs(Math.abs(durationDelta))} ms ${slower ? "slower" : "faster"}`,
        detail: `${formatMs(left.durationMs)} ms → ${formatMs(right.durationMs)} ms${percent}, ` +
          "measured right minus left.",
      });
    }
  } else {
    findings.push({
      id: "duration",
      tone: "same",
      title: "Duration unavailable on one side",
      detail: "Both trace durations are needed to measure the change.",
    });
  }

  // Errors.
  if (leftErrors === 0 && rightErrors === 0) {
    findings.push({
      id: "errors",
      tone: "same",
      title: "No error spans in either run",
      detail: "Both traces completed without an error status.",
    });
  } else if (rightErrors !== leftErrors) {
    const gained = rightErrors > leftErrors;
    findings.push({
      id: "errors",
      tone: gained ? "worse" : "better",
      title: gained
        ? `${rightName} gained ${pluralize(rightErrors - leftErrors, "error span")}`
        : `${rightName} shed ${pluralize(leftErrors - rightErrors, "error span")}`,
      detail: `${pluralize(leftErrors, "error span")} on the left, ` +
        `${pluralize(rightErrors, "error span")} on the right.` +
        errorOriginSentence(gained ? right : left),
    });
  } else {
    findings.push({
      id: "errors",
      tone: "same",
      title: `Both runs report ${pluralize(rightErrors, "error span")}`,
      detail: `${pluralize(leftErrors, "error span")} on the left, ` +
        `${pluralize(rightErrors, "error span")} on the right.` +
        errorOriginSentence(left),
    });
  }

  // Bottleneck self-time and movement.
  const leftBottleneck = leftFacts?.bottleneck ?? null;
  const rightBottleneck = rightFacts?.bottleneck ?? null;
  if (!leftBottleneck && !rightBottleneck) {
    findings.push({
      id: "bottleneck",
      tone: "same",
      title: "No measured bottleneck on either run",
      detail: "Neither trace has enough span timing to separate self time from child time.",
    });
  } else if (!leftBottleneck || !rightBottleneck) {
    const present = rightBottleneck ? rightBottleneck : leftBottleneck;
    const side = rightBottleneck ? "right" : "left";
    if (present) {
      findings.push({
        id: "bottleneck",
        tone: "moved",
        title: `Bottleneck measured only on the ${side}`,
        detail: `${displayServiceName(present.span.serviceName)} · ${present.span.operationName} ` +
          `holds ${formatMs(present.selfTimeMs)} ms of self time.`,
      });
    }
  } else {
    const sameSpan =
      leftBottleneck.span.serviceName === rightBottleneck.span.serviceName &&
      leftBottleneck.span.operationName === rightBottleneck.span.operationName;
    const selfDelta = rightBottleneck.selfTimeMs - leftBottleneck.selfTimeMs;

    if (sameSpan) {
      findings.push({
        id: "bottleneck",
        tone: selfDelta > 0 ? "worse" : selfDelta < 0 ? "better" : "same",
        title: selfDelta === 0
          ? `Bottleneck held at ${displayServiceName(leftBottleneck.span.serviceName)} · ${leftBottleneck.span.operationName}`
          : `Bottleneck self time ${selfDelta > 0 ? "rose" : "fell"} ${formatMs(Math.abs(selfDelta))} ms`,
        detail: `${displayServiceName(leftBottleneck.span.serviceName)} · ${leftBottleneck.span.operationName}: ` +
          `${formatMs(leftBottleneck.selfTimeMs)} ms → ${formatMs(rightBottleneck.selfTimeMs)} ms ` +
          `(${Math.round(leftBottleneck.percentOfTrace)}% → ${Math.round(rightBottleneck.percentOfTrace)}% of the trace).`,
      });
    } else {
      findings.push({
        id: "bottleneck",
        tone: "moved",
        title: leftBottleneck.span.serviceName === rightBottleneck.span.serviceName
          ? "Bottleneck operation moved"
          : `Bottleneck moved to ${displayServiceName(rightBottleneck.span.serviceName)}`,
        detail: `${displayServiceName(leftBottleneck.span.serviceName)} · ${leftBottleneck.span.operationName} ` +
          `(${formatMs(leftBottleneck.selfTimeMs)} ms) → ` +
          `${displayServiceName(rightBottleneck.span.serviceName)} · ${rightBottleneck.span.operationName} ` +
          `(${formatMs(rightBottleneck.selfTimeMs)} ms).`,
      });
    }
  }

  // Largest service inbound shift.
  const timings = buildServiceTimings(left, right);
  const shared = timings
    .filter((timing) => timing.deltaMs != null && timing.leftMs != null && timing.rightMs != null)
    .sort((a, b) => Math.abs(b.deltaMs ?? 0) - Math.abs(a.deltaMs ?? 0));
  const largest = shared[0];
  if (largest) {
    const delta = largest.deltaMs ?? 0;
    if (delta === 0) {
      findings.push({
        id: "service-timing",
        tone: "same",
        title: "Service inbound latency held",
        detail: `Every shared service matched its left timing; ` +
          `${displayServiceName(largest.name)} stayed at ${formatMs(largest.leftMs ?? 0)} ms.`,
      });
    } else {
      findings.push({
        id: "service-timing",
        tone: delta > 0 ? "worse" : "better",
        title: `${displayServiceName(largest.name)} inbound latency ${delta > 0 ? "rose" : "fell"} ${formatMs(Math.abs(delta))} ms`,
        detail: `${formatMs(largest.leftMs ?? 0)} ms → ${formatMs(largest.rightMs ?? 0)} ms. ` +
          "The earliest span per service is used as inbound latency.",
      });
    }
  }

  // Span and service footprint.
  const leftServices = leftFacts?.serviceCount ?? 0;
  const rightServices = rightFacts?.serviceCount ?? 0;
  if (left.spans.length === right.spans.length && leftServices === rightServices) {
    findings.push({
      id: "footprint",
      tone: "same",
      title: "Span and service footprint unchanged",
      detail: `Both runs contain ${pluralize(left.spans.length, "span")} across ` +
        `${pluralize(leftServices, "service")}.`,
    });
  } else {
    findings.push({
      id: "footprint",
      tone: "moved",
      title: "Span footprint changed",
      detail: `${pluralize(left.spans.length, "span")} → ${pluralize(right.spans.length, "span")}; ` +
        `${pluralize(leftServices, "service")} → ${pluralize(rightServices, "service")}.`,
    });
  }

  return findings;
}

function errorOriginSentence(trace: TraceDetail): string {
  const errorSpan = trace.spans.find((span) => span.status === "error");
  if (!errorSpan) return "";
  return ` Error span: ${displayServiceName(errorSpan.serviceName)} · ${errorSpan.operationName}.`;
}

function findingToneLabel(tone: FindingTone): string {
  switch (tone) {
    case "worse": return "Worse";
    case "better": return "Better";
    case "moved": return "Moved";
    default: return "Same";
  }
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

function CopyTraceButton({ value }: { value: string }) {
  const [copied, setCopied] = useState(false);
  const copyTimer = useRef<number | null>(null);

  useEffect(() => () => {
    if (copyTimer.current !== null) window.clearTimeout(copyTimer.current);
  }, []);

  async function copy() {
    if (!(await copyText(value))) return;
    setCopied(true);
    if (copyTimer.current !== null) window.clearTimeout(copyTimer.current);
    copyTimer.current = window.setTimeout(() => setCopied(false), 1600);
  }

  return (
    <button
      className={`compare-copy${copied ? " is-copied" : ""}`}
      type="button"
      onClick={() => { void copy(); }}
      title={copied ? "Copied" : "Copy trace ID"}
      aria-label={copied ? "Trace ID copied" : "Copy trace ID"}
    >
      {copied ? <Check size={12} /> : <Copy size={12} />}
    </button>
  );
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

function formatSignedPercent(value: number): string {
  if (!Number.isFinite(value)) return "—";
  if (value === 0) return "0%";
  return `${value > 0 ? "+" : "−"}${formatMs(Math.abs(value))}%`;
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

function parseStartTime(value: string | undefined): number {
  if (!value) return Number.NaN;
  // RFC3339Nano may carry 9 fractional digits; keep the 3 that Date.parse expects.
  return Date.parse(value.replace(/(\.\d{3})\d+/, "$1"));
}

function isRecentTrace(startTime: string | undefined): boolean {
  const startedAt = parseStartTime(startTime);
  return Number.isFinite(startedAt) && Date.now() - startedAt <= RECENT_TRACE_WINDOW_MS;
}

// Prefer the latest baseline/fault pair; otherwise read the two newest traces
// with the older one on the left so the delta points forward in time.
function pickLatestPair(traces: TraceSummary[]): [TraceSummary, TraceSummary] | null {
  const sorted = [...traces].sort((a, b) => {
    const aTime = parseStartTime(a.startTime);
    const bTime = parseStartTime(b.startTime);
    if (!Number.isFinite(aTime) && !Number.isFinite(bTime)) return 0;
    if (!Number.isFinite(aTime)) return 1;
    if (!Number.isFinite(bTime)) return -1;
    return bTime - aTime;
  });
  if (sorted.length < 2) return null;

  const [newest, second] = sorted;
  const baseline = [newest, second].find((trace) => trace.phase === "baseline");
  const fault = [newest, second].find((trace) => trace.phase === "fault");
  if (baseline && fault && baseline.scenario === fault.scenario) return [baseline, fault];
  return [second, newest];
}

function runDescriptor(trace: TraceSummary | TraceDetail, side: Side): string {
  const meta = "spans" in trace
    ? traceMeta(trace)
    : { scenario: trace.scenario || "", phase: trace.phase || "" };
  return humanizeScenario(meta.phase || meta.scenario) || `${side} run`;
}

async function copyText(value: string): Promise<boolean> {
  if (navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(value);
      return true;
    } catch {
      // Permission denied or an insecure context; try the legacy path below.
    }
  }

  const textarea = document.createElement("textarea");
  textarea.value = value;
  textarea.setAttribute("readonly", "");
  textarea.setAttribute("aria-hidden", "true");
  textarea.tabIndex = -1;
  textarea.style.position = "fixed";
  textarea.style.top = "0";
  textarea.style.left = "0";
  textarea.style.opacity = "0";
  textarea.style.pointerEvents = "none";
  const previousFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;
  document.body.appendChild(textarea);
  try {
    textarea.select();
    textarea.setSelectionRange(0, value.length);
    return document.execCommand("copy");
  } catch {
    return false;
  } finally {
    document.body.removeChild(textarea);
    // Restore keyboard focus after the temporary selection steals it.
    previousFocus?.focus({ preventScroll: true });
  }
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
