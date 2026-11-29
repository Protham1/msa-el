import { useCallback, useEffect, useState } from "react";
import {
  Activity,
  ArrowRight,
  ArrowUpRight,
  CheckCircle2,
  Clock3,
  FlaskConical,
  GitCompareArrows,
  LoaderCircle,
  Network,
  Play,
  RotateCcw,
  Server,
  Sparkles,
  Square,
  TriangleAlert,
  Undo2,
} from "lucide-react";
import { Link } from "react-router-dom";
import { ApiError, api } from "../api/client";
import type {
  CheckoutResult,
  DemoConfig,
  Overview,
  Scenario,
  ScenarioRun,
  SeedResult,
  ServiceNode,
  TrafficStatus,
} from "../types/tracing";
import { EmptyState, ErrorState, LoadingState } from "../components/States";
import TraceTable from "../components/TraceTable";
import { displayServiceName, formatCount, formatLatency, formatMs, pluralize } from "../lib/format";
import "../styles/live.css";

interface Props {
  refreshKey: number;
  onDataStatus: (status: "live" | "unavailable") => void;
}

export default function OverviewPage({ refreshKey, onDataStatus }: Props) {
  const [overview, setOverview] = useState<Overview | null>(null);
  const [services, setServices] = useState<ServiceNode[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [checkout, setCheckout] = useState<CheckoutResult | null>(null);
  const [running, setRunning] = useState(false);
  const [config, setConfig] = useState<DemoConfig>({
    auth: { delayMs: 100, failure: false },
    payment: { delayMs: 0, failure: false },
    inventory: { delayMs: 0 },
  });
  const [saving, setSaving] = useState(false);
  const [savedAt, setSavedAt] = useState("");
  const [configError, setConfigError] = useState("");
  const [scenarios, setScenarios] = useState<Scenario[]>([]);
  const [selectedScenarioId, setSelectedScenarioId] = useState("");
  const [scenariosError, setScenariosError] = useState("");
  const [scenarioRunning, setScenarioRunning] = useState(false);
  const [scenarioRun, setScenarioRun] = useState<ScenarioRun | null>(null);
  const [runError, setRunError] = useState("");
  const [seeding, setSeeding] = useState(false);
  const [seedResult, setSeedResult] = useState<SeedResult | null>(null);
  const [seedError, setSeedError] = useState("");
  const [refund, setRefund] = useState<CheckoutResult | null>(null);
  const [refundRunning, setRefundRunning] = useState(false);
  const [refundError, setRefundError] = useState("");
  const [traffic, setTraffic] = useState<TrafficStatus | null>(null);
  const [trafficBusy, setTrafficBusy] = useState(false);
  const [trafficError, setTrafficError] = useState("");
  const [trafficUnavailable, setTrafficUnavailable] = useState(false);
  const [trafficRate, setTrafficRate] = useState(1);
  const [trafficDuration, setTrafficDuration] = useState(60);

  const trafficRunning = traffic?.running ?? false;

  const load = useCallback(async (options?: { quiet?: boolean }) => {
    const quiet = options?.quiet ?? false;
    if (!quiet) {
      setLoading(true);
      setError("");
    }
    try {
      const [overviewData, serviceData] = await Promise.all([api.overview(), api.services()]);
      setOverview(overviewData);
      setServices(serviceData);
      onDataStatus("live");
    } catch (err) {
      // Polling must not blank the page: keep the current content and let the
      // next quiet refresh try again.
      if (quiet) return;
      setError(err instanceof Error ? err.message : "Could not reach the TraceFlow API.");
      onDataStatus("unavailable");
    } finally {
      if (!quiet) setLoading(false);
    }
  }, [onDataStatus]);

  useEffect(() => { void load(); }, [load, refreshKey]);

  const loadConfig = useCallback(async () => {
    try {
      setConfig(await api.getConfig());
    } catch {
      // Keep the last known config; the controls still render.
    }
  }, []);

  useEffect(() => { void loadConfig(); }, [loadConfig, refreshKey]);

  // Scenarios are optional: an older API without the demo routes must not break
  // the overview. Keep the panel usable for seeding traffic either way.
  useEffect(() => {
    let cancelled = false;
    setScenariosError("");
    api.scenarios()
      .then((data) => {
        if (cancelled) return;
        setScenarios(data);
        setSelectedScenarioId((current) => (
          data.some((scenario) => scenario.id === current) ? current : data[0]?.id ?? ""
        ));
      })
      .catch((err) => {
        if (cancelled) return;
        setScenariosError(err instanceof Error ? err.message : "Could not load scenario presets.");
      });
    return () => { cancelled = true; };
  }, [refreshKey]);

  // Live traffic is optional too: an older API build without the route only
  // needs the small unavailable note inside the scenario lab.
  useEffect(() => {
    let cancelled = false;
    api.traffic()
      .then((status) => {
        if (cancelled) return;
        setTraffic(status);
        setTrafficUnavailable(false);
        setTrafficError("");
        // A run started from the command palette (or another tab) may use a
        // different rate; show the controls the generator is actually using.
        if (status.running) {
          setTrafficRate(status.ratePerSecond);
          setTrafficDuration(status.durationSeconds);
        }
      })
      .catch((err) => {
        if (cancelled) return;
        if (isUnsupported(err)) {
          setTrafficUnavailable(true);
          setTraffic(null);
          return;
        }
        setTrafficError(err instanceof Error ? err.message : "Could not read live traffic status.");
      });
    return () => { cancelled = true; };
  }, [refreshKey]);

  // Poll the generator and quietly refresh the overview only while a run is
  // active. Depending on the derived boolean (not the status object) keeps the
  // slower overview timer from being reset every time the counts change.
  useEffect(() => {
    if (!trafficRunning) return;
    let cancelled = false;
    let statusInFlight = false;
    let overviewInFlight = false;

    const pollStatus = async () => {
      if (statusInFlight) return;
      statusInFlight = true;
      try {
        const status = await api.traffic();
        if (cancelled) return;
        setTraffic(status);
        setTrafficUnavailable(false);
        if (status.running) {
          setTrafficRate(status.ratePerSecond);
          setTrafficDuration(status.durationSeconds);
        }
        // Pick up the final checkouts as soon as the run finishes.
        if (!status.running) void load({ quiet: true });
      } catch (err) {
        if (!cancelled && isUnsupported(err)) {
          setTrafficUnavailable(true);
          setTraffic(null);
        }
        // Other poll failures are transient; the next tick retries quietly.
      } finally {
        statusInFlight = false;
      }
    };

    const refreshOverview = async () => {
      if (overviewInFlight) return;
      overviewInFlight = true;
      try {
        await load({ quiet: true });
      } finally {
        overviewInFlight = false;
      }
    };

    const statusTimer = window.setInterval(() => { void pollStatus(); }, 2000);
    const overviewTimer = window.setInterval(() => { void refreshOverview(); }, 3000);
    return () => {
      cancelled = true;
      window.clearInterval(statusTimer);
      window.clearInterval(overviewTimer);
    };
  }, [load, trafficRunning]);

  async function runCheckout() {
    setRunning(true);
    setCheckout(null);
    try {
      const result = await api.checkout();
      setCheckout(result);
      await load();
    } catch (err) {
      setCheckout({ error: err instanceof Error ? err.message : "Checkout request failed" });
    } finally {
      setRunning(false);
    }
  }

  async function runSelectedScenario() {
    if (!selectedScenarioId) return;
    setScenarioRunning(true);
    setRunError("");
    setScenarioRun(null);
    try {
      const result = await api.runScenario(selectedScenarioId);
      setScenarioRun(result);
      await Promise.all([load(), loadConfig()]);
    } catch (err) {
      setScenarioRun(null);
      setRunError(err instanceof Error ? err.message : "Scenario run failed.");
    } finally {
      setScenarioRunning(false);
    }
  }

  async function seedTraffic() {
    setSeeding(true);
    setSeedError("");
    setSeedResult(null);
    try {
      const result = await api.seed(5);
      setSeedResult(result);
      await Promise.all([load(), loadConfig()]);
    } catch (err) {
      setSeedError(err instanceof Error ? err.message : "Could not generate sample traffic.");
    } finally {
      setSeeding(false);
    }
  }

  async function runRefund() {
    setRefundRunning(true);
    setRefund(null);
    setRefundError("");
    try {
      const result = await api.refund();
      setRefund(result);
      await load({ quiet: true });
    } catch (err) {
      setRefundError(
        isUnsupported(err)
          ? "Refunds are not available in this API build."
          : err instanceof Error ? err.message : "Refund request failed.",
      );
    } finally {
      setRefundRunning(false);
    }
  }

  async function startTraffic() {
    setTrafficBusy(true);
    setTrafficError("");
    try {
      const status = await api.startTraffic(trafficRate, trafficDuration);
      setTraffic(status);
      setTrafficUnavailable(false);
      // Let the first checkouts land in the background without blanking the page.
      void load({ quiet: true });
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        setTrafficError("A run is already active");
        try {
          setTraffic(await api.traffic());
          setTrafficUnavailable(false);
        } catch {
          // Keep the conflict message; the next status refresh can recover.
        }
      } else if (isUnsupported(err)) {
        setTrafficUnavailable(true);
      } else {
        setTrafficError(err instanceof Error ? err.message : "Could not start live traffic.");
      }
    } finally {
      setTrafficBusy(false);
    }
  }

  async function stopTraffic() {
    setTrafficBusy(true);
    setTrafficError("");
    try {
      setTraffic(await api.stopTraffic());
      void load({ quiet: true });
    } catch (err) {
      if (isUnsupported(err)) {
        setTrafficUnavailable(true);
      } else {
        setTrafficError(err instanceof Error ? err.message : "Could not stop live traffic.");
      }
    } finally {
      setTrafficBusy(false);
    }
  }

  async function saveConfig(next: DemoConfig) {
    const previous = config;
    setConfig(next);
    setSaving(true);
    setSavedAt("");
    setConfigError("");
    try {
      setConfig(await api.updateConfig(next));
      setSavedAt(new Date().toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" }));
    } catch (err) {
      setConfig(previous);
      setConfigError(err instanceof Error ? err.message : "Could not update simulator settings.");
    } finally {
      setSaving(false);
    }
  }

  if (loading) return <LoadingState label="Loading system overview" variant="overview" />;
  if (error) return <ErrorState message={error} retry={() => void load()} />;

  const traces = overview?.recentTraces || [];
  const errorCount = overview?.errorCount;
  const errorRate = overview?.errorRate;
  const selectedScenario = scenarios.find((scenario) => scenario.id === selectedScenarioId) ?? null;
  const demoBusy = scenarioRunning || seeding;
  const trafficStopAt = traffic?.stopsAt ? clockTime(traffic.stopsAt) : "";
  const refundFailed = Boolean(refund?.error) || refund?.success === false;
  const cards = [
    {
      label: "Total traces",
      value: overview?.totalTraces != null ? formatCount(overview.totalTraces) : "—",
      meta: overview?.metricsPartial
        ? `Partial sample · ${formatCount(overview.sampleCount)} checkout traces`
        : "Checkout traces · 24h",
      icon: Activity,
      tone: "accent",
    },
    {
      label: "Average latency",
      value: overview?.averageDurationMs != null ? `${formatMs(overview.averageDurationMs)} ms` : "—",
      meta: overview?.p50DurationMs != null && overview?.p95DurationMs != null
        ? `p50 ${formatMs(overview.p50DurationMs)} ms · p95 ${formatMs(overview.p95DurationMs)} ms`
        : "End-to-end across traces",
      icon: Clock3,
      tone: "violet",
    },
    {
      label: "Errors",
      value: errorCount != null ? formatCount(errorCount) : "—",
      meta: errorRate != null ? `${formatMs(errorRate * 100)}% error rate` : "No error data yet",
      icon: TriangleAlert,
      tone: errorCount ? "red" : "green",
    },
    {
      label: "Services",
      value: overview?.serviceCount != null ? formatCount(overview.serviceCount) : "—",
      meta: "Reporting telemetry",
      icon: Network,
      tone: "amber",
    },
  ];

  return (
    <div className="page-stack">
      <section className="metric-grid" aria-label="Key metrics">
        {cards.map(({ label, value, meta, icon: Icon, tone }) => (
          <article className="metric-card" key={label}>
            <div className={`metric-icon tone-${tone}`}><Icon size={18} /></div>
            <div className="metric-body">
              <span>{label}</span>
              <strong>{value}</strong>
              <small>{meta}</small>
            </div>
          </article>
        ))}
      </section>

      <div className="overview-grid">
        <section className="panel service-panel">
          <div className="panel-header">
            <div>
              <h2>Service health</h2>
              <p>Status from TCP reachability; sampled metrics appear once demo traffic is flowing.</p>
            </div>
            <Link to="/services" className="text-link">
              Open map <ArrowUpRight size={13} />
            </Link>
          </div>
          {services.length === 0 ? (
            <EmptyState title="No services observed" message="Jaeger has not reported any service names yet." />
          ) : (
            <div className="service-list">
              {services.map((service) => {
                const tone = service.status === "healthy" ? "ok" : service.status === "degraded" ? "error" : "neutral";
                const idle = service.status === "unknown" && service.averageLatencyMs == null && service.requestCount == null;
                return (
                  <div className={`service-row ${idle ? "is-idle" : ""}`} key={service.id || service.name}>
                    <span className={`service-avatar ${service.status}`}><Server size={15} /></span>
                    <div className="service-identity">
                      <strong>{displayServiceName(service.name)}</strong>
                      <small>{service.name}</small>
                    </div>
                    {idle ? (
                      <span className="service-idle"><i className="status-dot neutral" />Awaiting traffic</span>
                    ) : (
                      <>
                        <div className="service-latency">
                          <strong>{service.averageLatencyMs != null ? formatLatency(service.averageLatencyMs) : "—"}</strong>
                          <small>
                            {service.requestCount != null
                              ? pluralize(service.requestCount, "request")
                              : "No sampled traffic"}
                          </small>
                        </div>
                        <i className={`status-pill ${tone}`}>
                          {service.status === "healthy" ? "Healthy" : service.status === "degraded" ? "Degraded" : "No data"}
                        </i>
                      </>
                    )}
                  </div>
                );
              })}
            </div>
          )}
        </section>

        <section className="panel action-panel">
          <div className="panel-header">
            <div>
              <h2>Run checkout</h2>
              <p>Generate a complete distributed trace.</p>
            </div>
          </div>
          <div className="checkout-body">
            <div>
              <div className="checkout-route" aria-label="Checkout request path">
                <span>Gateway</span><ArrowRight size={12} />
                <span>Auth</span><ArrowRight size={12} />
                <span>Order</span><ArrowRight size={12} />
                <span>Payment</span><span className="route-plus">+</span><span>Inventory</span>
              </div>
              <p className="panel-copy">
                Runs one checkout through the gateway, then fans out to payment and inventory.
                The resulting trace appears here within a couple of seconds.
              </p>
            </div>
            <div className="checkout-action">
              <div className="checkout-buttons">
                <button className="primary-button" onClick={runCheckout} disabled={running}>
                  <Play size={15} fill="currentColor" />
                  {running ? "Running checkout…" : "Run checkout"}
                </button>
                <button
                  className="secondary-button refund-button"
                  onClick={() => void runRefund()}
                  disabled={refundRunning}
                  aria-describedby="refund-hint"
                  title="Refund: API → gateway → order → payment. Honours the payment delay; ignores the payment failure flag."
                >
                  {refundRunning ? <LoaderCircle className="spin" size={14} /> : <Undo2 size={14} />}
                  {refundRunning ? "Running refund…" : "Run refund"}
                </button>
              </div>
              <span className="sr-only" id="refund-hint">
                A short sequential trace through API, gateway, order and payment. Refunds honour
                the payment delay but ignore the payment failure flag.
              </span>
              {refund && (
                <div className={`checkout-result ${refundFailed ? "error" : "success"}`} role="status">
                  <div className="checkout-result-title">
                    {refundFailed ? <TriangleAlert size={14} /> : <CheckCircle2 size={14} />}
                    <strong>{refundFailed ? "Refund failed" : "Refund completed"}</strong>
                  </div>
                  {refund.traceId && (
                    <Link className="text-link" to={`/traces/${refund.traceId}`}>
                      Open refund trace <ArrowUpRight size={12} />
                    </Link>
                  )}
                  {refund.message && <span>{refund.message}</span>}
                  {refund.error && <span>{refund.error}</span>}
                  {refundFailed && !refund.error && !refund.message && <span>Refund failed.</span>}
                </div>
              )}
              {refundError && (
                <div className="controls-error refund-error" role="alert">
                  <TriangleAlert size={13} />
                  <span><strong>Refund failed.</strong> {refundError}</span>
                </div>
              )}
              {checkout && (
                <div className={`checkout-result ${checkout.error ? "error" : "success"}`} role="status">
                  <div className="checkout-result-title">
                    {checkout.error ? <TriangleAlert size={14} /> : <CheckCircle2 size={14} />}
                    <strong>{checkout.error ? "Checkout failed" : "Checkout completed"}</strong>
                  </div>
                  {checkout.traceId && (
                    <Link to={`/traces/${checkout.traceId}`}>
                      Open resulting trace <ArrowUpRight size={12} />
                    </Link>
                  )}
                  {checkout.message && <span>{checkout.message}</span>}
                  {checkout.error && <span>{checkout.error}</span>}
                </div>
              )}
            </div>
          </div>
        </section>
      </div>

      <section className="panel scenario-panel" aria-labelledby="scenario-heading">
        <div className="panel-header">
          <div>
            <h2 id="scenario-heading">Scenario lab</h2>
            <p>Run a healthy baseline and a faulted checkout, then compare both traces.</p>
          </div>
          <span className="scenario-hint">Faults stay active for manual checkouts</span>
        </div>
        <div className="scenario-body">
          <div className="scenario-controls">
            {scenarios.length > 0 ? (
              <>
                <label className="scenario-field">
                  <span>Preset</span>
                  <select
                    value={selectedScenarioId}
                    disabled={scenarioRunning}
                    onChange={(event) => setSelectedScenarioId(event.target.value)}
                  >
                    {scenarios.map((scenario) => (
                      <option value={scenario.id} key={scenario.id}>{scenario.name}</option>
                    ))}
                  </select>
                </label>
                <button
                  className="primary-button scenario-run"
                  onClick={() => void runSelectedScenario()}
                  disabled={demoBusy || !selectedScenarioId}
                >
                  {scenarioRunning ? <LoaderCircle className="spin" size={15} /> : <FlaskConical size={15} />}
                  {scenarioRunning ? "Running scenario…" : "Run scenario"}
                </button>
              </>
            ) : (
              <span className="scenario-muted">
                {scenariosError ? "No scenario presets loaded." : "Loading scenario presets…"}
              </span>
            )}
            <button
              className="secondary-button scenario-seed"
              onClick={() => void seedTraffic()}
              disabled={demoBusy}
            >
              {seeding ? <LoaderCircle className="spin" size={14} /> : <Sparkles size={14} />}
              {seeding ? "Generating sample traffic…" : "Generate sample traffic"}
            </button>
          </div>

          {selectedScenario && <p className="scenario-description">{selectedScenario.description}</p>}
          {!scenarioRun && !demoBusy && !seedResult && !runError && !seedError && (
            <p className="scenario-empty">
              No run yet. A scenario captures a baseline and a faulted checkout, then links both
              traces for comparison.
            </p>
          )}

          {scenariosError && (
            <div className="controls-error" role="alert">
              <TriangleAlert size={13} />
              <span>
                <strong>{scenarios.length > 0 ? "Could not refresh scenario presets." : "Scenario presets unavailable."}</strong>{" "}
                {scenariosError}
              </span>
            </div>
          )}
          {runError && (
            <div className="controls-error" role="alert">
              <TriangleAlert size={13} />
              <span><strong>Scenario run failed.</strong> {runError}</span>
            </div>
          )}
          {seedError && (
            <div className="controls-error" role="alert">
              <TriangleAlert size={13} />
              <span><strong>Sample traffic failed.</strong> {seedError}</span>
            </div>
          )}
          {seedResult && (
            <div className="scenario-note" role="status">
              <CheckCircle2 size={13} />
              <span>
                Added {pluralize(seedResult.traceIds.length, "sample trace")}; baseline settings are active again.
              </span>
              <Link to="/traces" className="text-link">
                View traces <ArrowUpRight size={12} />
              </Link>
            </div>
          )}

          {scenarioRun && <ScenarioResults run={scenarioRun} />}

          <section className="live-traffic" aria-labelledby="live-traffic-heading">
            <div className="live-traffic-row">
              <div className="live-traffic-identity">
                <h3 className="live-traffic-label" id="live-traffic-heading">Live traffic</h3>
                {!trafficUnavailable && (
                  <>
                    <span className="live-traffic-state" role="status" aria-live="polite">
                      <i
                        className={`status-dot ${trafficRunning ? "ok live-traffic-pulse" : "neutral"}`}
                        aria-hidden="true"
                      />
                      {trafficRunning ? "Running" : "Stopped"}
                    </span>
                    {traffic && (
                      <span className="live-traffic-counts">
                        <strong>{formatCount(traffic.generated)}</strong>{" "}generated
                        <span className="live-traffic-separator" aria-hidden="true">·</span>
                        <strong className={traffic.failed > 0 ? "is-error" : undefined}>
                          {formatCount(traffic.failed)}
                        </strong>{" "}failed
                      </span>
                    )}
                    {trafficStopAt && (
                      <span className="live-traffic-stop">
                        {trafficRunning
                          ? "Stops at"
                          : (traffic?.generated ?? 0) > 0
                            ? "Last run ended"
                            : "Run window"}{" "}
                        {trafficStopAt}
                      </span>
                    )}
                  </>
                )}
              </div>
              {!trafficUnavailable && (
                <div className="live-traffic-controls">
                  <label className="live-traffic-field">
                    <span>Rate</span>
                    <select
                      value={trafficRate}
                      disabled={trafficBusy || trafficRunning}
                      onChange={(event) => setTrafficRate(Number(event.target.value))}
                    >
                      <option value={0.5}>0.5 / sec</option>
                      <option value={1}>1 / sec</option>
                      <option value={2}>2 / sec</option>
                    </select>
                  </label>
                  <label className="live-traffic-field">
                    <span>Duration</span>
                    <select
                      value={trafficDuration}
                      disabled={trafficBusy || trafficRunning}
                      onChange={(event) => setTrafficDuration(Number(event.target.value))}
                    >
                      <option value={30}>30 s</option>
                      <option value={60}>60 s</option>
                      <option value={300}>300 s</option>
                    </select>
                  </label>
                  <button
                    className={trafficRunning ? "secondary-button live-traffic-button" : "primary-button live-traffic-button"}
                    onClick={() => void (trafficRunning ? stopTraffic() : startTraffic())}
                    disabled={trafficBusy}
                  >
                    {trafficBusy
                      ? <LoaderCircle className="spin" size={14} />
                      : trafficRunning
                        ? <Square size={13} fill="currentColor" />
                        : <Play size={14} fill="currentColor" />}
                    {trafficBusy ? (trafficRunning ? "Stopping…" : "Starting…") : trafficRunning ? "Stop" : "Start"}
                  </button>
                </div>
              )}
            </div>
            {trafficUnavailable ? (
              <p className="live-traffic-unavailable">Live traffic is not available in this API build</p>
            ) : (
              <p className="live-traffic-copy">
                Sequential checkouts on a timer using the current simulator settings. Traces are
                tagged <code>live · traffic</code>; status polling creates no spans.
              </p>
            )}
            {trafficError && !trafficUnavailable && (
              <div className="controls-error live-traffic-error" role="alert">
                <TriangleAlert size={13} />
                <span>{trafficError}</span>
              </div>
            )}
            {traffic?.lastError && !trafficUnavailable && (
              <div className="controls-error live-traffic-error" role="alert">
                <TriangleAlert size={13} />
                <span><strong>Last live checkout failed.</strong> {traffic.lastError}</span>
              </div>
            )}
          </section>
        </div>
      </section>

      <div className="overview-grid lower">
        <section className="panel traces-panel">
          <div className="panel-header">
            <div>
              <h2>Recent traces</h2>
              <p>The newest requests seen in Jaeger.</p>
            </div>
            <Link to="/traces" className="text-link">
              View all <ArrowUpRight size={13} />
            </Link>
          </div>
          {traces.length === 0 ? (
            <EmptyState
              title="No recent traces"
              message="Jaeger has not received any traces yet. Generate sample traffic to populate the dashboard."
              icon={<Sparkles size={20} />}
              action={
                <button className="secondary-button" onClick={() => void seedTraffic()} disabled={demoBusy}>
                  {seeding ? <LoaderCircle className="spin" size={14} /> : <Sparkles size={14} />}
                  {seeding ? "Generating sample traffic…" : "Generate sample traffic"}
                </button>
              }
            />
          ) : (
            <TraceTable traces={traces.slice(0, 8)} />
          )}
        </section>

        <section className="panel controls-panel">
          <div className="panel-header">
            <div>
              <h2>Simulation</h2>
              <p>Inject latency or failure into the demo.</p>
            </div>
            <button
              className="icon-button small"
              title="Reset simulation"
              aria-label="Reset simulation"
              disabled={saving}
              onClick={() => void saveConfig({
                auth: { delayMs: 100, failure: false },
                payment: { delayMs: 0, failure: false },
                inventory: { delayMs: 0 },
              })}
            >
              <RotateCcw size={14} />
            </button>
          </div>

          <div className="controls-body">
            <ControlSelect
              label="Auth delay"
              hint="Added to the auth span"
              value={config.auth.delayMs}
              options={[0, 100, 500, 1500, 3000]}
              disabled={saving}
              onChange={(value) => void saveConfig({ ...config, auth: { ...config.auth, delayMs: value } })}
            />
            <label className="switch-row">
              <span>
                <strong>Auth failure</strong>
                <small>Return a simulated HTTP 401</small>
              </span>
              <span className="switch">
                <input
                  type="checkbox"
                  checked={config.auth.failure}
                  disabled={saving}
                  onChange={(event) => void saveConfig({
                    ...config,
                    auth: { ...config.auth, failure: event.target.checked },
                  })}
                />
                <span className="switch-track" aria-hidden="true" />
              </span>
            </label>
            <ControlSelect
              label="Payment delay"
              hint="Added to the payment span"
              value={config.payment.delayMs}
              options={[0, 500, 1500, 3000]}
              disabled={saving}
              onChange={(value) => void saveConfig({ ...config, payment: { ...config.payment, delayMs: value } })}
            />
            <ControlSelect
              label="Inventory delay"
              hint="Added to the inventory span"
              value={config.inventory.delayMs}
              options={[0, 500, 1500]}
              disabled={saving}
              onChange={(value) => void saveConfig({ ...config, inventory: { ...config.inventory, delayMs: value } })}
            />
            <label className="switch-row">
              <span>
                <strong>Payment failure</strong>
                <small>Return a simulated HTTP 500</small>
              </span>
              <span className="switch">
                <input
                  type="checkbox"
                  checked={config.payment.failure}
                  disabled={saving}
                  onChange={(event) => void saveConfig({
                    ...config,
                    payment: { ...config.payment, failure: event.target.checked },
                  })}
                />
                <span className="switch-track" aria-hidden="true" />
              </span>
            </label>
            {configError && (
              <div className="controls-error" role="alert">
                <TriangleAlert size={13} />
                <span><strong>Settings not saved.</strong> {configError}. The previous values are still active.</span>
              </div>
            )}
            <div className="controls-footnote" role="status">
              <span className={`status-dot ${configError ? "degraded" : "neutral"}`} />
              <span>
                {saving
                  ? "Saving changes…"
                  : configError
                    ? "Showing the last saved values."
                    : savedAt
                      ? `Saved at ${savedAt}`
                      : "Changes apply to new requests instantly."}
              </span>
            </div>
          </div>
        </section>
      </div>
    </div>
  );
}

function ScenarioResults({ run }: { run: ScenarioRun }) {
  const baselineId = run.baseline.traceId || "";
  const faultId = run.fault.traceId || "";

  return (
    <div className="scenario-results">
      <ScenarioOutcome label="Baseline" result={run.baseline} />
      <ScenarioOutcome label="Fault" result={run.fault} />
      <div className="scenario-compare">
        <span className="scenario-muted">Last run · {run.scenario.name}</span>
        {baselineId && faultId ? (
          <Link
            className="text-link"
            to={`/compare?left=${encodeURIComponent(baselineId)}&right=${encodeURIComponent(faultId)}`}
          >
            <GitCompareArrows size={13} /> Compare baseline and fault
          </Link>
        ) : (
          <span className="scenario-muted">Both trace IDs are needed to compare this run.</span>
        )}
      </div>
    </div>
  );
}

function ScenarioOutcome({ label, result }: { label: string; result: CheckoutResult }) {
  const failed = Boolean(result.error) || result.success === false;
  const succeeded = result.success === true && !failed;
  const tone = failed ? "error" : succeeded ? "success" : "neutral";
  const statusLabel = failed ? "Failed" : succeeded ? "Succeeded" : "Unknown";

  return (
    <div className={`scenario-result ${tone}`}>
      <div className="scenario-result-head">
        <strong>{label}</strong>
        <span className={`status-pill ${tone === "success" ? "ok" : tone === "error" ? "error" : "neutral"}`}>
          {statusLabel}
        </span>
      </div>
      {result.traceId ? (
        <Link
          className="scenario-trace-link"
          to={`/traces/${result.traceId}`}
          title={result.traceId}
          aria-label={`Open trace ${result.traceId}`}
        >
          <span className="mono scenario-trace-id">{result.traceId}</span>
          <ArrowUpRight size={12} />
        </Link>
      ) : (
        <span className="scenario-muted">No trace ID returned.</span>
      )}
      {(result.gatewayStatusCode != null || result.message || result.error) && (
        <div className="scenario-result-meta">
          {result.gatewayStatusCode != null && <span>HTTP {result.gatewayStatusCode}</span>}
          {result.message && <span>{result.message}</span>}
          {result.error && <span>{result.error}</span>}
        </div>
      )}
    </div>
  );
}

function ControlSelect({ label, hint, value, options, disabled, onChange }: {
  label: string;
  hint: string;
  value: number;
  options: number[];
  disabled: boolean;
  onChange: (value: number) => void;
}) {
  return (
    <label className="control-row">
      <span>
        <strong>{label}</strong>
        <small>{hint}</small>
      </span>
      <select value={value} disabled={disabled} onChange={(event) => onChange(Number(event.target.value))}>
        {options.map((option) => <option value={option} key={option}>{option} ms</option>)}
      </select>
    </label>
  );
}

function isUnsupported(error: unknown): boolean {
  return error instanceof ApiError && (error.status === 404 || error.status === 405);
}

function clockTime(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
}
