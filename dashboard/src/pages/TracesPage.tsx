import { useCallback, useEffect, useRef, useState } from "react";
import { ArrowUpRight, FilterX, GitCompareArrows, RotateCw, Search, X } from "lucide-react";
import { Link, useNavigate, useSearchParams } from "react-router-dom";
import { api } from "../api/client";
import type { TraceSummary } from "../types/tracing";
import { EmptyState, ErrorState, LoadingState } from "../components/States";
import TraceTable from "../components/TraceTable";
import { displayServiceName } from "../lib/format";
import {
  isFullTraceId,
  matchesBaseTraceFilters,
  matchesStatusFilter,
  MIN_DURATION_OPTIONS,
  normalizeTraceId,
  scenarioOptions,
  type TraceStatusFilter,
} from "../lib/traceFilters";
import "../styles/explorer.css";

interface Props {
  refreshKey: number;
  onDataStatus: (status: "live" | "unavailable") => void;
}

type TraceSort = "newest" | "slowest" | "fastest" | "errors";
type TraceLimit = 50 | 100 | 200;

const STATUS_FILTERS: Array<{ value: TraceStatusFilter; label: string }> = [
  { value: "all", label: "All" },
  { value: "ok", label: "OK" },
  { value: "error", label: "Error" },
];

const SORT_OPTIONS: Array<{ value: TraceSort; label: string; context: string }> = [
  { value: "newest", label: "Newest", context: "newest first" },
  { value: "slowest", label: "Slowest", context: "slowest first" },
  { value: "fastest", label: "Fastest", context: "fastest first" },
  { value: "errors", label: "Errors first", context: "errors first" },
];

const TRACE_LIMIT_MAX: TraceLimit = 200;
const AUTO_REFRESH_MS = 5000;
const DURATION_VALUES = new Set(MIN_DURATION_OPTIONS.map((option) => option.value));
const SORT_VALUES = new Set<string>(SORT_OPTIONS.map((option) => option.value));

function readStatusParam(value: string | null): TraceStatusFilter {
  return value === "ok" || value === "error" ? value : "all";
}

function readDurationParam(value: string | null): string {
  return value !== null && DURATION_VALUES.has(value) ? value : "";
}

function readSortParam(value: string | null): TraceSort {
  return value !== null && SORT_VALUES.has(value) ? (value as TraceSort) : "newest";
}

function nextTraceLimit(limit: TraceLimit): TraceLimit {
  return limit === 50 ? 100 : 200;
}

function traceStartMs(trace: TraceSummary): number {
  const start = Date.parse(trace.startTime);
  return Number.isNaN(start) ? 0 : start;
}

// Sorting is local to the loaded window. Every mode falls back to the newest
// start time so equal durations and equal statuses keep a stable order.
function sortTraces(traces: TraceSummary[], sort: TraceSort): TraceSummary[] {
  return [...traces].sort((left, right) => {
    const newestFirst = traceStartMs(right) - traceStartMs(left);
    if (sort === "slowest") return right.durationMs - left.durationMs || newestFirst;
    if (sort === "fastest") return left.durationMs - right.durationMs || newestFirst;
    if (sort === "errors") return Number(right.hasError) - Number(left.hasError) || newestFirst;
    return newestFirst;
  });
}

export default function TracesPage({ refreshKey, onDataStatus }: Props) {
  const navigate = useNavigate();
  const [searchParams, setSearchParams] = useSearchParams();

  const [traces, setTraces] = useState<TraceSummary[]>([]);
  const [services, setServices] = useState<string[]>([]);
  const [search, setSearch] = useState(() => searchParams.get("q") ?? "");
  const [service, setService] = useState(() => searchParams.get("service") ?? "");
  const [scenario, setScenario] = useState(() => searchParams.get("scenario") ?? "");
  const [minDuration, setMinDuration] = useState(() => readDurationParam(searchParams.get("duration")));
  const [status, setStatus] = useState<TraceStatusFilter>(() => readStatusParam(searchParams.get("status")));
  const [sort, setSort] = useState<TraceSort>(() => readSortParam(searchParams.get("sort")));
  const [limit, setLimit] = useState<TraceLimit>(50);
  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState("");
  const [refreshError, setRefreshError] = useState("");
  const [autoRefresh, setAutoRefresh] = useState(false);
  const [documentHidden, setDocumentHidden] = useState(() => typeof document !== "undefined" && document.hidden);

  const loadingRef = useRef(true);
  const errorRef = useRef("");
  const requestInFlight = useRef(false);
  const loadGeneration = useRef(0);
  const limitRef = useRef<TraceLimit>(50);

  const load = useCallback(async (quiet = false, nextLimit?: TraceLimit) => {
    const generation = ++loadGeneration.current;
    const requestLimit = nextLimit ?? limitRef.current;
    requestInFlight.current = true;

    if (!quiet) {
      loadingRef.current = true;
      errorRef.current = "";
      setLoading(true);
      setError("");
    }

    try {
      const params = new URLSearchParams({ limit: String(requestLimit) });
      if (service) params.set("service", service);
      const [traceData, serviceData] = await Promise.all([api.traces(params), api.services()]);
      if (generation !== loadGeneration.current) return;

      // Only commit a larger window once its request has actually succeeded.
      if (nextLimit !== undefined) {
        limitRef.current = nextLimit;
        setLimit(nextLimit);
      }
      setTraces(traceData);
      setServices(serviceData.map((item) => item.name));
      // A service change can remove every trace for the selected scenario.
      // Drop the stale filter rather than leaving an invisible active filter.
      setScenario((current) => (current && !scenarioOptions(traceData).includes(current) ? "" : current));
      setRefreshError("");
      onDataStatus("live");
    } catch (err) {
      if (generation !== loadGeneration.current) return;
      const message = err instanceof Error ? err.message : "Could not reach the TraceFlow API.";
      if (quiet) {
        // Keep the last good list on a failed background refresh. The live
        // status already reports that the API is unavailable.
        setRefreshError(message);
        onDataStatus("unavailable");
      } else {
        errorRef.current = message;
        setError(message);
        onDataStatus("unavailable");
      }
    } finally {
      if (generation === loadGeneration.current) {
        requestInFlight.current = false;
        if (!quiet) {
          loadingRef.current = false;
          setLoading(false);
        }
      }
    }
  }, [onDataStatus, service]);

  useEffect(() => { void load(); }, [load, refreshKey]);

  // Keep filters in the URL without replacing their initial state. Invalid
  // values are dropped here as well as when the page first mounts.
  const currentSearch = searchParams.toString();
  useEffect(() => {
    const next = new URLSearchParams(currentSearch);
    next.delete("q");
    next.delete("service");
    next.delete("scenario");
    next.delete("status");
    next.delete("duration");
    next.delete("sort");
    if (search) next.set("q", search);
    if (service) next.set("service", service);
    if (scenario) next.set("scenario", scenario);
    if (minDuration) next.set("duration", minDuration);
    if (status !== "all") next.set("status", status);
    if (sort !== "newest") next.set("sort", sort);
    if (next.toString() !== currentSearch) {
      setSearchParams(next, { replace: true });
    }
  }, [search, service, scenario, minDuration, status, sort, currentSearch, setSearchParams]);

  // The interval is intentionally recreated when the filter/load callback
  // changes; the cleanup keeps a single timer per mounted configuration.
  useEffect(() => {
    if (!autoRefresh) return;
    const timer = window.setInterval(() => {
      if (document.hidden || loadingRef.current || errorRef.current || requestInFlight.current) return;
      void load(true);
    }, AUTO_REFRESH_MS);
    return () => window.clearInterval(timer);
  }, [autoRefresh, load]);

  // Refresh as soon as the switch is turned on instead of waiting a full tick.
  const autoRefreshStarted = useRef(false);
  useEffect(() => {
    if (!autoRefresh) {
      autoRefreshStarted.current = false;
      return;
    }
    if (autoRefreshStarted.current) return;
    autoRefreshStarted.current = true;
    if (!document.hidden && !loadingRef.current && !errorRef.current && !requestInFlight.current) {
      void load(true);
    }
  }, [autoRefresh, load]);

  useEffect(() => {
    const handleVisibility = () => {
      const hidden = document.hidden;
      setDocumentHidden(hidden);
      if (!hidden && autoRefresh && !loadingRef.current && !errorRef.current && !requestInFlight.current) {
        void load(true);
      }
    };
    document.addEventListener("visibilitychange", handleVisibility);
    return () => document.removeEventListener("visibilitychange", handleVisibility);
  }, [autoRefresh, load]);

  const loadMore = useCallback(() => {
    if (limitRef.current >= TRACE_LIMIT_MAX || loadingMore) return;
    const next = nextTraceLimit(limitRef.current);
    setLoadingMore(true);
    void load(true, next).finally(() => setLoadingMore(false));
  }, [load, loadingMore]);

  const clearFilters = useCallback(() => {
    setSearch("");
    setService("");
    setScenario("");
    setMinDuration("");
    setStatus("all");
  }, []);

  const scenarios = scenarioOptions(traces);
  const fullTraceId = isFullTraceId(search);
  const tracePath = fullTraceId ? `/traces/${normalizeTraceId(search)}` : null;
  const minDurationMs = Number(minDuration) || 0;

  const baseTraces = traces.filter((trace) =>
    matchesBaseTraceFilters(trace, { search, scenario, minDurationMs }),
  );
  const statusTraces = baseTraces.filter((trace) => matchesStatusFilter(trace, status));
  const sortedTraces = sortTraces(statusTraces, sort);

  // Counts describe the base filter, before status and sort narrow the table.
  const counts = {
    all: baseTraces.length,
    ok: baseTraces.filter((trace) => !trace.hasError).length,
    error: baseTraces.filter((trace) => trace.hasError).length,
  };

  const hasActiveFilters = Boolean(
    search.trim() || service || scenario || minDuration || status !== "all",
  );
  const serverTruncated = traces.length >= limit;
  const canLoadMore = serverTruncated && limit < TRACE_LIMIT_MAX;
  const nextLimit = nextTraceLimit(limit);
  const sortContext = SORT_OPTIONS.find((option) => option.value === sort)?.context ?? "newest first";
  const liveLabel = !autoRefresh
    ? "Off"
    : documentHidden
      ? "Paused"
      : refreshError
        ? "Retrying"
        : "Live";
  const liveTone = !autoRefresh
    ? "is-off"
    : documentHidden
      ? "is-paused"
      : refreshError
        ? "is-error"
        : "is-live";

  if (loading) return <LoadingState label="Loading traces" variant="table" />;
  if (error) return <ErrorState message={error} retry={() => void load()} />;

  return (
    <div className="panel full-panel explorer">
      <div className="trace-toolbar explorer-toolbar">
        <div className="trace-search explorer-search">
          <label className="search-box">
            <Search size={15} aria-hidden="true" />
            <input
              value={search}
              onChange={(event) => setSearch(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === "Enter" && !event.nativeEvent.isComposing && tracePath) {
                  event.preventDefault();
                  navigate(tracePath);
                }
              }}
              placeholder="Search or paste trace ID"
              aria-label="Search or paste a trace ID"
              aria-describedby={tracePath ? "trace-search-hint" : undefined}
              autoComplete="off"
              spellCheck={false}
            />
            {search && (
              <button type="button" className="clear-button" aria-label="Clear search" onClick={() => setSearch("")}>
                <X size={13} aria-hidden="true" />
              </button>
            )}
          </label>
          {tracePath && (
            <div className="trace-id-hint" id="trace-search-hint">
              <span>
                Full trace ID<span className="sr-only">. Press Enter or choose Open trace to inspect it.</span>
              </span>
              <Link className="text-link" to={tracePath}>
                Open trace <ArrowUpRight size={12} aria-hidden="true" />
              </Link>
            </div>
          )}
        </div>

        <label className="select-field">
          <span className="field-label">Service</span>
          <select
            value={service}
            onChange={(event) => setService(event.target.value)}
            aria-label="Filter by service"
          >
            <option value="">All services</option>
            {services.map((name) => <option value={name} key={name}>{displayServiceName(name)}</option>)}
          </select>
        </label>

        <label className="select-field">
          <span className="field-label">Scenario</span>
          <select
            value={scenario}
            onChange={(event) => setScenario(event.target.value)}
            aria-label="Filter by scenario"
            disabled={scenarios.length === 0}
          >
            <option value="">All scenarios</option>
            {scenarios.map((name) => <option value={name} key={name}>{name}</option>)}
          </select>
        </label>

        <label className="select-field">
          <span className="field-label">Min. duration</span>
          <select
            value={minDuration}
            onChange={(event) => setMinDuration(event.target.value)}
            aria-label="Minimum duration"
          >
            {MIN_DURATION_OPTIONS.map((option) => (
              <option value={option.value} key={option.value}>{option.label}</option>
            ))}
          </select>
        </label>

        <div className="explorer-command-row">
          <div className="filter-field">
            <span className="field-label">Status</span>
            <div className="segmented" role="group" aria-label="Filter by status">
              {STATUS_FILTERS.map((filter) => (
                <button
                  type="button"
                  key={filter.value}
                  className={status === filter.value ? "active" : ""}
                  aria-pressed={status === filter.value}
                  onClick={() => setStatus(filter.value)}
                >
                  {filter.label}
                  <span>{counts[filter.value]}</span>
                </button>
              ))}
            </div>
          </div>

          <div className="explorer-actions">
            <span className="result-count explorer-count" role="status" aria-live="polite">
              Showing <b>{sortedTraces.length}</b> of <b>{traces.length}</b> loaded
              <span className="explorer-count-context">
                {" · "}{sortContext}
                {serverTruncated && <> · API limit <span className="mono">{limit}</span></>}
              </span>
            </span>
            {hasActiveFilters && (
              <button type="button" className="secondary-button" onClick={clearFilters}>
                <FilterX size={14} aria-hidden="true" /> Clear filters
              </button>
            )}
            <Link className="secondary-button trace-compare-link" to="/compare">
              <GitCompareArrows size={14} aria-hidden="true" /> Compare two traces
            </Link>
          </div>
        </div>

        <div className="explorer-operator-row">
          <label className="select-field">
            <span className="field-label">Sort</span>
            <select
              value={sort}
              onChange={(event) => setSort(event.target.value as TraceSort)}
              aria-label="Sort traces"
            >
              {SORT_OPTIONS.map((option) => (
                <option value={option.value} key={option.value}>{option.label}</option>
              ))}
            </select>
          </label>

          <div className="explorer-live">
            <button
              type="button"
              className="explorer-refresh-toggle"
              aria-pressed={autoRefresh}
              aria-label="Auto-refresh every 5 seconds"
              title="Refresh the trace list every 5 seconds"
              onClick={() => setAutoRefresh((current) => !current)}
            >
              <span className="explorer-refresh-track" aria-hidden="true" />
              Auto-refresh
            </button>
            <span
              className={`explorer-live-state ${liveTone}`}
              role="status"
              aria-live="polite"
              title={
                !autoRefresh
                  ? "Auto-refresh is off."
                  : refreshError
                    ? refreshError
                    : documentHidden
                      ? "Auto-refresh pauses while this tab is hidden."
                      : "Refreshes every 5 seconds."
              }
            >
              <i aria-hidden="true" />
              {liveLabel}
            </span>
          </div>

          <div className="explorer-operator-actions">
            {refreshError && !autoRefresh && (
              <span className="explorer-refresh-note" role="status" aria-live="polite">
                <RotateCw size={12} aria-hidden="true" />
                Refresh failed — showing the last loaded list
              </span>
            )}
            {canLoadMore && (
              <button
                type="button"
                className="secondary-button"
                onClick={loadMore}
                disabled={loadingMore}
                aria-busy={loadingMore}
                title={`Load up to ${nextLimit} traces`}
              >
                {loadingMore ? "Loading more…" : "Load more traces"}
              </button>
            )}
          </div>
        </div>
      </div>

      {sortedTraces.length === 0 ? (
        traces.length === 0 && !hasActiveFilters ? (
          <EmptyState
            title="No matching traces"
            message="Adjust the filters or run another checkout from the overview."
          />
        ) : (
          <EmptyState
            title={tracePath ? "Trace not in recent traces" : "No matching traces"}
            message={
              tracePath
                ? "No loaded trace matches this ID. It may be older than the recent traces, so open it directly."
                : "No loaded trace matches the current search and filters."
            }
            action={
              <>
                {tracePath && (
                  <Link className="secondary-button" to={tracePath}>
                    Open trace <ArrowUpRight size={13} aria-hidden="true" />
                  </Link>
                )}
                <button type="button" className="secondary-button" onClick={clearFilters}>
                  <FilterX size={14} aria-hidden="true" /> Clear filters
                </button>
              </>
            }
          />
        )
      ) : (
        <div className="explorer-table">
          <TraceTable traces={sortedTraces} showStarted />
        </div>
      )}
    </div>
  );
}
