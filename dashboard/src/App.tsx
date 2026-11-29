import { useEffect, useState } from "react";
import { NavLink, Route, Routes, useLocation } from "react-router-dom";
import { Activity, GitCompareArrows, GitFork, ListTree, RefreshCw, Search } from "lucide-react";
import OverviewPage from "./pages/OverviewPage";
import TracesPage from "./pages/TracesPage";
import TraceDetailPage from "./pages/TraceDetailPage";
import ComparePage from "./pages/ComparePage";
import ServiceMapPage from "./pages/ServiceMapPage";
import NotFoundPage from "./pages/NotFoundPage";
import CommandPalette from "./components/CommandPalette";
import { ToastProvider } from "./components/Toaster";
import { api } from "./api/client";
import "./styles/command.css";

type DataStatus = "connecting" | "live" | "unavailable";

const PAGE_META: Record<string, { title: string; subtitle: string }> = {
  "/": {
    title: "System overview",
    subtitle: "Service health, recent traces and demo controls.",
  },
  "/services": {
    title: "Service map",
    subtitle: "How requests flow through the TraceFlow services.",
  },
  "/traces": {
    title: "Trace explorer",
    subtitle: "Search and inspect recent distributed traces.",
  },
  "/compare": {
    title: "Compare runs",
    subtitle: "Compare two traces side by side.",
  },
};

const TRACE_DETAIL_META = { title: "Trace detail", subtitle: "Span timing, attributes and the measured bottleneck." };
const NOT_FOUND_META = { title: "Page not found", subtitle: "No page at this address." };

function isMacPlatform(): boolean {
  const platform = navigator.platform || "";
  const userAgent = navigator.userAgent || "";
  return /Mac|iPhone|iPad|iPod/i.test(platform) || /Macintosh|iPhone|iPad|iPod/i.test(userAgent);
}

const COMMAND_SHORTCUT = isMacPlatform() ? "⌘K" : "Ctrl K";

function App() {
  const [refreshKey, setRefreshKey] = useState(0);
  const [paletteSignal, setPaletteSignal] = useState(0);
  const [dataStatus, setDataStatus] = useState<DataStatus>("connecting");
  const location = useLocation();
  const path = location.pathname.replace(/\/+$/, "") || "/";
  const isTraceDetail = /^\/traces\/[^/]+$/.test(path);
  const pageMeta = isTraceDetail ? TRACE_DETAIL_META : PAGE_META[path];
  const meta = pageMeta || NOT_FOUND_META;
  const notFound = !pageMeta;

  useEffect(() => {
    document.title = `${meta.title} · TraceFlow`;
  }, [meta.title]);

  // Pages report their own requests, but routes that have not fetched yet
  // (notably an empty Compare pair) still need an honest connection badge.
  useEffect(() => {
    let cancelled = false;
    api.health()
      .then((health) => {
        if (!cancelled) setDataStatus(health.jaegerReachable ? "live" : "unavailable");
      })
      .catch(() => {
        if (!cancelled) setDataStatus("unavailable");
      });
    return () => { cancelled = true; };
  }, [refreshKey]);

  return (
    <ToastProvider>
      <div className="app-shell">
        <a className="skip-link" href="#main-content">Skip to content</a>

        <aside className="sidebar">
          <NavLink to="/" className="brand" aria-label="TraceFlow overview">
            <span className="brand-mark"><Activity size={20} /></span>
            <span className="brand-text">
              <strong>TraceFlow</strong>
              <small>Observability</small>
            </span>
          </NavLink>

          <span className="nav-label">Workspace</span>
          <nav className="nav" aria-label="Main navigation">
            <NavLink to="/" end title="Overview"><Activity size={17} /> <span>Overview</span></NavLink>
            <NavLink to="/services" title="Service map"><GitFork size={17} /> <span>Service map</span></NavLink>
            <NavLink to="/traces" title="Traces"><ListTree size={17} /> <span>Traces</span></NavLink>
            <NavLink to="/compare" title="Compare"><GitCompareArrows size={17} /> <span>Compare</span></NavLink>
          </nav>

          <div className="sidebar-footer">
            <div className="environment">
              <span className="pulse" />
              <div>
                <small>Environment</small>
                <strong>Local demo</strong>
              </div>
            </div>
          </div>
        </aside>

        <main className="main" id="main-content">
          <header className="topbar">
            <div className="topbar-title">
              <h1>{meta.title}</h1>
              <p>{meta.subtitle}</p>
            </div>
            {!notFound && (
              <div className="topbar-actions">
                <button
                  type="button"
                  className="command-trigger"
                  aria-label="Open command palette"
                  aria-keyshortcuts="Meta+K Control+K"
                  title={`Open command palette (${COMMAND_SHORTCUT})`}
                  onClick={() => setPaletteSignal((signal) => signal + 1)}
                >
                  <Search size={15} aria-hidden="true" />
                  <kbd className="command-trigger-kbd" aria-hidden="true">{COMMAND_SHORTCUT}</kbd>
                </button>
                <span
                  className={`source-badge ${dataStatus}`}
                  role="status"
                  aria-live="polite"
                  aria-label={
                    dataStatus === "live"
                      ? "Jaeger connected"
                      : dataStatus === "unavailable"
                        ? "TraceFlow API unavailable"
                        : "Connecting to the TraceFlow API"
                  }
                  title={
                    dataStatus === "live"
                      ? "The TraceFlow API is reachable"
                      : dataStatus === "unavailable"
                        ? "The TraceFlow API is not reachable"
                        : "Connecting to the TraceFlow API"
                  }
                >
                  <i className="source-dot" />
                  <span className="source-text">
                    {dataStatus === "live" ? "Jaeger connected" : dataStatus === "connecting" ? "Connecting" : "API unavailable"}
                  </span>
                </span>
                <button
                  className="icon-button"
                  title="Refresh data"
                  aria-label="Refresh data"
                  onClick={() => setRefreshKey((key) => key + 1)}
                >
                  <RefreshCw size={17} />
                </button>
              </div>
            )}
          </header>

          <div className="content">
            <Routes>
              <Route path="/" element={<OverviewPage refreshKey={refreshKey} onDataStatus={setDataStatus} />} />
              <Route path="/services" element={<ServiceMapPage refreshKey={refreshKey} onDataStatus={setDataStatus} />} />
              <Route path="/traces" element={<TracesPage refreshKey={refreshKey} onDataStatus={setDataStatus} />} />
              <Route path="/traces/:traceId" element={<TraceDetailPage refreshKey={refreshKey} onDataStatus={setDataStatus} />} />
              <Route path="/compare" element={<ComparePage refreshKey={refreshKey} onDataStatus={setDataStatus} />} />
              <Route path="*" element={<NotFoundPage />} />
            </Routes>
          </div>
        </main>
      </div>

      <CommandPalette
        onRefresh={() => setRefreshKey((key) => key + 1)}
        openSignal={paletteSignal}
      />
    </ToastProvider>
  );
}

export default App;
