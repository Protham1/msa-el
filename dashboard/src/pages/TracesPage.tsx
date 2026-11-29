import { useCallback, useEffect, useState } from "react";
import { ArrowUpRight, FilterX, GitCompareArrows, Search, X } from "lucide-react";
import { Link, useNavigate } from "react-router-dom";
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

interface Props {
  refreshKey: number;
  onDataStatus: (status: "live" | "unavailable") => void;
}

const STATUS_FILTERS: Array<{ value: TraceStatusFilter; label: string }> = [
  { value: "all", label: "All" },
  { value: "ok", label: "OK" },
  { value: "error", label: "Error" },
];

export default function TracesPage({ refreshKey, onDataStatus }: Props) {
  const navigate = useNavigate();
  const [traces, setTraces] = useState<TraceSummary[]>([]);
  const [services, setServices] = useState<string[]>([]);
  const [search, setSearch] = useState("");
  const [service, setService] = useState("");
  const [scenario, setScenario] = useState("");
  const [minDuration, setMinDuration] = useState("");
  const [status, setStatus] = useState<TraceStatusFilter>("all");
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  const load = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const params = new URLSearchParams({ limit: "50" });
      if (service) params.set("service", service);
      const [traceData, serviceData] = await Promise.all([api.traces(params), api.services()]);
      setTraces(traceData);
      setServices(serviceData.map((item) => item.name));
      // A service change can remove every trace for the selected scenario.
      // Drop the stale filter rather than leaving an invisible active filter.
      setScenario((current) => (current && !scenarioOptions(traceData).includes(current) ? "" : current));
      onDataStatus("live");
    } catch (err) {
      setError(err instanceof Error ? err.message : "Could not reach the TraceFlow API.");
      onDataStatus("unavailable");
    } finally {
      setLoading(false);
    }
  }, [onDataStatus, service]);

  useEffect(() => { void load(); }, [load, refreshKey]);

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
  const filtered = baseTraces.filter((trace) => matchesStatusFilter(trace, status));

  const counts = {
    all: baseTraces.length,
    ok: baseTraces.filter((trace) => !trace.hasError).length,
    error: baseTraces.filter((trace) => trace.hasError).length,
  };

  const hasActiveFilters = Boolean(
    search.trim() || service || scenario || minDuration || status !== "all",
  );

  function openTrace() {
    if (tracePath) navigate(tracePath);
  }

  if (loading) return <LoadingState label="Loading traces" variant="table" />;
  if (error) return <ErrorState message={error} retry={load} />;

  return (
    <div className="panel full-panel">
      <div className="trace-toolbar">
        <div className="trace-search">
          <label className="search-box">
            <Search size={15} />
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
                <X size={13} />
              </button>
            )}
          </label>
          {tracePath && (
            <div className="trace-id-hint" id="trace-search-hint">
              <span>
                Full trace ID<span className="sr-only">. Press Enter or choose Open trace to inspect it.</span>
              </span>
              <Link className="text-link" to={tracePath}>
                Open trace <ArrowUpRight size={12} />
              </Link>
            </div>
          )}
        </div>

        <select
          value={service}
          onChange={(event) => setService(event.target.value)}
          aria-label="Filter by service"
        >
          <option value="">All services</option>
          {services.map((name) => <option value={name} key={name}>{displayServiceName(name)}</option>)}
        </select>

        <select
          value={scenario}
          onChange={(event) => setScenario(event.target.value)}
          aria-label="Filter by scenario"
          disabled={scenarios.length === 0}
        >
          <option value="">All scenarios</option>
          {scenarios.map((name) => <option value={name} key={name}>{name}</option>)}
        </select>

        <select
          value={minDuration}
          onChange={(event) => setMinDuration(event.target.value)}
          aria-label="Minimum duration"
        >
          {MIN_DURATION_OPTIONS.map((option) => (
            <option value={option.value} key={option.value}>{option.label}</option>
          ))}
        </select>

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

        <div className="trace-toolbar-actions">
          <span className="result-count" role="status" aria-live="polite">
            {filtered.length} {filtered.length === 1 ? "trace" : "traces"}
          </span>
          {hasActiveFilters && (
            <button type="button" className="secondary-button" onClick={clearFilters}>
              <FilterX size={14} /> Clear filters
            </button>
          )}
          <Link className="secondary-button trace-compare-link" to="/compare">
            <GitCompareArrows size={14} /> Compare two traces
          </Link>
        </div>
      </div>

      {filtered.length === 0 ? (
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
                    Open trace <ArrowUpRight size={13} />
                  </Link>
                )}
                <button type="button" className="secondary-button" onClick={clearFilters}>
                  <FilterX size={14} /> Clear filters
                </button>
              </>
            }
          />
        )
      ) : (
        <TraceTable traces={filtered} showStarted />
      )}
    </div>
  );
}
