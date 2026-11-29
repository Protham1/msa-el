import {
  useEffect,
  useRef,
  useState,
  type KeyboardEvent as ReactKeyboardEvent,
} from "react";
import { useNavigate } from "react-router-dom";
import {
  CornerDownLeft,
  FlaskConical,
  GitBranch,
  GitCompareArrows,
  LayoutDashboard,
  ListTree,
  LoaderCircle,
  Network,
  Play,
  Radio,
  RefreshCw,
  RotateCcw,
  Search,
  Sparkles,
  Square,
  type LucideIcon,
} from "lucide-react";
import { ApiError, api } from "../api/client";
import type { CheckoutResult, Scenario, TraceSummary, TrafficStatus } from "../types/tracing";
import { relativeTime, shortTraceId } from "../lib/format";
import { useToast } from "./Toaster";

type CommandKind = "navigate" | "action" | "instant";
type CommandGroupName = "Navigate" | "Demo actions" | "Scenarios" | "Recent traces";

interface Command {
  id: string;
  group: CommandGroupName;
  label: string;
  detail?: string;
  keywords: string;
  icon: LucideIcon;
  kind: CommandKind;
  hint?: string;
  disabled?: boolean;
  errorTitle?: string;
  run: () => void | Promise<void>;
}

interface Props {
  onRefresh: () => void;
  openSignal?: number;
}

const GROUP_ORDER: CommandGroupName[] = ["Navigate", "Demo actions", "Scenarios", "Recent traces"];

const LIST_ID = "command-palette-list";
const TITLE_ID = "command-palette-title";
const HELP_ID = "command-palette-help";

export default function CommandPalette({ onRefresh, openSignal }: Props) {
  const navigate = useNavigate();
  const { notify } = useToast();

  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [selection, setSelection] = useState(0);

  const [scenarios, setScenarios] = useState<Scenario[]>([]);
  const [scenariosLoading, setScenariosLoading] = useState(false);
  const [scenariosError, setScenariosError] = useState("");

  const [traces, setTraces] = useState<TraceSummary[]>([]);
  const [tracesLoading, setTracesLoading] = useState(false);
  const [tracesError, setTracesError] = useState("");

  const [traffic, setTraffic] = useState<TrafficStatus | null>(null);
  const [trafficLoading, setTrafficLoading] = useState(false);
  const [trafficError, setTrafficError] = useState("");

  const [busyId, setBusyId] = useState<string | null>(null);

  const busyRef = useRef<string | null>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const dialogRef = useRef<HTMLDivElement>(null);
  const listRef = useRef<HTMLDivElement>(null);
  const rowRefs = useRef(new Map<string, HTMLDivElement>());
  const lastOpenSignal = useRef(openSignal);

  function close() {
    setOpen(false);
    setQuery("");
    setSelection(0);
  }

  useEffect(() => {
    function handleShortcut(event: KeyboardEvent) {
      if (event.isComposing || event.defaultPrevented) return;
      if (
        (event.metaKey || event.ctrlKey) &&
        !event.altKey &&
        !event.shiftKey &&
        event.key.toLowerCase() === "k"
      ) {
        event.preventDefault();
        setOpen((current) => !current);
      }
    }

    window.addEventListener("keydown", handleShortcut);
    return () => window.removeEventListener("keydown", handleShortcut);
  }, []);

  // Escape also works if a click moved focus off the dialog. The dialog's own
  // handler stops the event first, so this is only the fallback.
  useEffect(() => {
    if (!open) return;

    function handleEscape(event: KeyboardEvent) {
      if (event.key !== "Escape") return;
      event.preventDefault();
      setOpen(false);
      setQuery("");
    }

    window.addEventListener("keydown", handleEscape);
    return () => window.removeEventListener("keydown", handleEscape);
  }, [open]);

  useEffect(() => {
    if (openSignal === undefined || openSignal === lastOpenSignal.current) return;
    lastOpenSignal.current = openSignal;
    setOpen(true);
  }, [openSignal]);

  // Fresh state for every open: clearing after close means the next open starts
  // with the first command selected, so Enter always has an obvious target.
  useEffect(() => {
    if (open) return;
    setQuery("");
    setSelection(0);
  }, [open]);

  // Lock the sheet behind the palette and put focus in the search field. The
  // focused control is remembered so closing returns the keyboard there.
  useEffect(() => {
    if (!open) return;

    const active = document.activeElement;
    const previousFocus = active instanceof HTMLElement && active !== document.body ? active : null;
    const previousOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";

    const frame = window.requestAnimationFrame(() => {
      inputRef.current?.focus();
      inputRef.current?.select();
    });

    return () => {
      window.cancelAnimationFrame(frame);
      document.body.style.overflow = previousOverflow;
      if (previousFocus?.isConnected) previousFocus.focus();
    };
  }, [open]);

  // Scenario presets, recent traces and the generator status are refreshed
  // whenever the palette opens. Failures stay inline; they must not turn into
  // a toast storm while the user is typing.
  useEffect(() => {
    if (!open) return;
    let cancelled = false;

    setScenariosLoading(true);
    setScenariosError("");
    api.scenarios()
      .then((data) => {
        if (!cancelled) setScenarios(data);
      })
      .catch((error: unknown) => {
        if (cancelled) return;
        setScenarios([]);
        setScenariosError(errorMessage(error));
      })
      .finally(() => {
        if (!cancelled) setScenariosLoading(false);
      });

    setTracesLoading(true);
    setTracesError("");
    api.traces(new URLSearchParams({ limit: "8" }))
      .then((data) => {
        if (!cancelled) setTraces(data);
      })
      .catch((error: unknown) => {
        if (cancelled) return;
        setTraces([]);
        setTracesError(errorMessage(error));
      })
      .finally(() => {
        if (!cancelled) setTracesLoading(false);
      });

    setTrafficLoading(true);
    setTrafficError("");
    api.traffic()
      .then((data) => {
        if (!cancelled) setTraffic(data);
      })
      .catch((error: unknown) => {
        if (cancelled) return;
        setTraffic(null);
        setTrafficError(errorMessage(error));
      })
      .finally(() => {
        if (!cancelled) setTrafficLoading(false);
      });

    return () => {
      cancelled = true;
    };
  }, [open]);

  async function runCheckout() {
    const result = await api.checkout();
    const failure = checkoutFailure(result);
    if (failure) {
      notify({ title: "Checkout failed", detail: failure, tone: "error" });
      return;
    }
    notify({
      title: "Checkout complete",
      detail: checkoutSuccessDetail(result),
      tone: "success",
      link: result.traceId
        ? { label: "Open trace", to: `/traces/${encodeURIComponent(result.traceId)}` }
        : undefined,
    });
    onRefresh();
  }

  async function runRefund() {
    const result = await api.refund();
    const failure = checkoutFailure(result);
    if (failure) {
      notify({ title: "Refund failed", detail: failure, tone: "error" });
      return;
    }
    notify({
      title: "Refund complete",
      detail: checkoutSuccessDetail(result),
      tone: "success",
      link: result.traceId
        ? { label: "Open trace", to: `/traces/${encodeURIComponent(result.traceId)}` }
        : undefined,
    });
    onRefresh();
  }

  async function seedSamples() {
    const result = await api.seed(5);
    const count = result.traceIds?.length ?? 0;
    notify({
      title: count > 0 ? `Seeded ${count} sample ${count === 1 ? "trace" : "traces"}` : "Seed finished",
      detail: count > 0
        ? "The simulator is back on baseline settings."
        : "The API returned no trace IDs.",
      tone: count > 0 ? "success" : "info",
      link: { label: "View traces", to: "/traces" },
    });
    onRefresh();
  }

  async function runScenario(scenario: Scenario) {
    const result = await api.runScenario(scenario.id);
    const baselineId = result.baseline?.traceId || "";
    const faultId = result.fault?.traceId || "";
    const link = baselineId && faultId
      ? {
          label: "Compare baseline and fault",
          to: `/compare?left=${encodeURIComponent(baselineId)}&right=${encodeURIComponent(faultId)}`,
        }
      : baselineId
        ? { label: "Open baseline trace", to: `/traces/${encodeURIComponent(baselineId)}` }
        : faultId
          ? { label: "Open fault trace", to: `/traces/${encodeURIComponent(faultId)}` }
          : undefined;

    notify({
      title: `${result.scenario?.name || scenario.name} complete`,
      detail: `Baseline ${outcomeLabel(result.baseline)} · Fault ${outcomeLabel(result.fault)}${link ? "" : " · no trace IDs returned"}`,
      tone: "success",
      link,
    });
    onRefresh();
  }

  async function startLiveTraffic() {
    const status = await api.startTraffic(1, 60);
    setTraffic(status);
    setTrafficError("");
    notify({
      title: "Live traffic started",
      detail: `1 checkout/s for 60 s${status.generated > 0 ? ` · ${status.generated} generated so far` : ""}.`,
      tone: "success",
    });
    onRefresh();
  }

  async function stopLiveTraffic() {
    const status = await api.stopTraffic();
    setTraffic(status);
    setTrafficError("");
    notify({
      title: "Live traffic stopped",
      detail: `${status.generated} generated · ${status.failed} failed.`,
      tone: "success",
    });
    onRefresh();
  }

  function refreshData() {
    onRefresh();
    notify({
      title: "Refreshing data",
      detail: "The current route will reload from the TraceFlow API.",
      tone: "info",
    });
  }

  async function runCommand(command: Command | undefined) {
    if (!command || command.disabled || busyRef.current) return;

    if (command.kind === "navigate" || command.kind === "instant") {
      close();
      command.run();
      return;
    }

    // Set the ref before state so a repeated Enter cannot start the same
    // checkout or scenario twice.
    busyRef.current = command.id;
    setBusyId(command.id);
    try {
      await command.run();
      close();
    } catch (error) {
      notifyFailure(command, error);
      close();
    } finally {
      busyRef.current = null;
      setBusyId(null);
    }
  }

  function notifyFailure(command: Command, error: unknown) {
    const unavailable = error instanceof ApiError && (error.status === 404 || error.status === 405);

    if ((command.id === "traffic-start" || command.id === "traffic-stop") && unavailable) {
      notify({
        title: "Traffic controls unavailable",
        detail: "This TraceFlow API does not expose /api/demo/traffic. Restart the API on the current build.",
        tone: "error",
      });
      return;
    }

    if (command.id === "traffic-start" && error instanceof ApiError && error.status === 409) {
      notify({
        title: "Traffic is already running",
        detail: "Stop the current run before starting another.",
        tone: "error",
      });
      void api.traffic().then(setTraffic).catch(() => undefined);
      return;
    }

    notify({
      title: command.errorTitle ?? `${command.label} failed`,
      detail: errorMessage(error),
      tone: "error",
    });
  }

  const isBusy = busyId !== null;
  const trafficRunning = traffic?.running === true;
  const trafficSummary = traffic
    ? `${trafficRunning ? "Running" : "Stopped"} · ${traffic.generated} generated`
    : trafficLoading
      ? "Checking traffic status…"
      : trafficError
        ? "Traffic status unavailable"
        : "Status unavailable";

  const navigateCommands: Command[] = [
    {
      id: "nav-overview",
      group: "Navigate",
      label: "Overview",
      detail: "System overview, ledger and demo controls.",
      keywords: "home index dashboard system overview start",
      icon: LayoutDashboard,
      kind: "navigate",
      disabled: isBusy,
      run: () => navigate("/"),
    },
    {
      id: "nav-services",
      group: "Navigate",
      label: "Service map",
      detail: "Service health, dependencies and the live flow.",
      keywords: "services map flow topology graph dependencies",
      icon: Network,
      kind: "navigate",
      disabled: isBusy,
      run: () => navigate("/services"),
    },
    {
      id: "nav-traces",
      group: "Navigate",
      label: "Traces",
      detail: "Search, filter and open recent traces.",
      keywords: "traces explorer list search recent",
      icon: ListTree,
      kind: "navigate",
      disabled: isBusy,
      run: () => navigate("/traces"),
    },
    {
      id: "nav-compare",
      group: "Navigate",
      label: "Compare runs",
      detail: "Read two traces side by side.",
      keywords: "compare diff two runs baseline fault traces",
      icon: GitCompareArrows,
      kind: "navigate",
      disabled: isBusy,
      run: () => navigate("/compare"),
    },
  ];

  const demoCommands: Command[] = [
    {
      id: "demo-checkout",
      group: "Demo actions",
      label: "Run checkout",
      detail: "Send one checkout through the gateway and record its trace.",
      keywords: "checkout purchase run demo gateway trace",
      icon: Play,
      kind: "action",
      disabled: isBusy,
      errorTitle: "Checkout failed",
      run: runCheckout,
    },
    {
      id: "demo-refund",
      group: "Demo actions",
      label: "Run refund",
      detail: "Send one refund and record its trace.",
      keywords: "refund return cancel demo gateway trace",
      icon: RotateCcw,
      kind: "action",
      disabled: isBusy,
      errorTitle: "Refund failed",
      run: runRefund,
    },
    {
      id: "demo-seed",
      group: "Demo actions",
      label: "Seed 5 sample traces",
      detail: "Generate five checkout traces and reset the simulator to baseline.",
      keywords: "seed sample traffic generate populate demo five",
      icon: Sparkles,
      kind: "action",
      disabled: isBusy,
      errorTitle: "Sample traffic failed",
      run: seedSamples,
    },
    {
      id: "traffic-start",
      group: "Demo actions",
      label: "Start live traffic",
      detail: `${trafficRunning ? `${trafficSummary} · stop before starting another` : `1 checkout/s for 60 s · ${trafficSummary}`}`,
      keywords: "traffic live start generator load continuous checkouts",
      icon: Radio,
      kind: "action",
      disabled: isBusy || trafficRunning,
      errorTitle: "Could not start live traffic",
      run: startLiveTraffic,
    },
    {
      id: "traffic-stop",
      group: "Demo actions",
      label: "Stop live traffic",
      detail: traffic
        ? `${trafficSummary} · ${trafficRunning ? "stop the generator now" : "nothing to stop"}`
        : `Stop the generator · ${trafficSummary}`,
      keywords: "traffic stop generator halt end checkouts",
      icon: Square,
      kind: "action",
      disabled: isBusy || (traffic !== null && !trafficRunning),
      errorTitle: "Could not stop live traffic",
      run: stopLiveTraffic,
    },
    {
      id: "demo-refresh",
      group: "Demo actions",
      label: "Refresh data",
      detail: "Reload the current route from the TraceFlow API.",
      keywords: "refresh reload update latest data",
      icon: RefreshCw,
      kind: "instant",
      disabled: isBusy,
      run: refreshData,
    },
  ];

  const scenarioCommands: Command[] = scenarios.map((scenario) => ({
    id: `scenario-${scenario.id}`,
    group: "Scenarios",
    label: scenario.name,
    detail: scenario.description || undefined,
    keywords: `scenario ${scenario.id} ${scenario.name} ${scenario.description} baseline fault run`,
    icon: FlaskConical,
    kind: "action",
    disabled: isBusy,
    errorTitle: "Scenario failed",
    run: () => runScenario(scenario),
  }));

  const traceCommands: Command[] = traces.map((trace) => {
    const scenario = trace.scenario?.replace(/[-_]/g, " ") ?? "";
    const detail = [
      scenario || trace.rootService,
      relativeTime(trace.startTime),
      trace.hasError ? "error" : "",
    ].filter(Boolean).join(" · ");

    return {
      id: `trace-${trace.traceId}`,
      group: "Recent traces",
      label: trace.rootOperation || "Unknown operation",
      detail,
      keywords: `trace ${trace.traceId} ${trace.rootOperation} ${trace.rootService} ${trace.scenario ?? ""} recent`,
      icon: GitBranch,
      kind: "navigate",
      hint: shortTraceId(trace.traceId, 10),
      disabled: isBusy,
      run: () => navigate(`/traces/${encodeURIComponent(trace.traceId)}`),
    };
  });

  const allCommands = [...navigateCommands, ...demoCommands, ...scenarioCommands, ...traceCommands];
  const normalizedQuery = query.trim().toLowerCase();
  const terms = normalizedQuery ? normalizedQuery.split(/\s+/) : [];
  const filteredCommands = terms.length === 0
    ? allCommands
    : allCommands.filter((command) => {
        const haystack = `${command.label} ${command.detail ?? ""} ${command.keywords}`.toLowerCase();
        return terms.every((term) => haystack.includes(term));
      });

  const indexedCommands = filteredCommands.map((command, index) => ({ command, index }));
  const groups = GROUP_ORDER
    .map((group) => {
      const items = indexedCommands.filter((item) => item.command.group === group);
      return { group, items, note: groupNote(group) };
    })
    .filter((entry) => entry.items.length > 0 || entry.note !== null);

  const selectedIndex = filteredCommands.length === 0
    ? -1
    : Math.min(selection, filteredCommands.length - 1);
  const selectedCommand = selectedIndex >= 0 ? filteredCommands[selectedIndex] : undefined;
  const selectedId = selectedCommand?.id;

  useEffect(() => {
    if (!open || !selectedId) return;
    const list = listRef.current;
    const row = rowRefs.current.get(selectedId);
    if (!list || !row) return;

    const listRect = list.getBoundingClientRect();
    const rowRect = row.getBoundingClientRect();
    if (rowRect.top < listRect.top) {
      list.scrollTop -= listRect.top - rowRect.top;
    } else if (rowRect.bottom > listRect.bottom) {
      list.scrollTop += rowRect.bottom - listRect.bottom;
    }
  }, [open, selectedId, query]);

  function groupNote(group: CommandGroupName): { kind: "loading" | "error"; text: string; title?: string } | null {
    if (normalizedQuery) return null;

    if (group === "Scenarios") {
      if (scenariosLoading && scenarios.length === 0) {
        return { kind: "loading", text: "Loading scenario presets…" };
      }
      if (scenariosError && scenarios.length === 0) {
        return { kind: "error", text: "Scenario presets unavailable.", title: scenariosError };
      }
    }

    if (group === "Recent traces") {
      if (tracesLoading && traces.length === 0) {
        return { kind: "loading", text: "Loading recent traces…" };
      }
      if (tracesError && traces.length === 0) {
        return { kind: "error", text: "Recent traces unavailable.", title: tracesError };
      }
    }

    return null;
  }

  function moveSelection(delta: number) {
    if (filteredCommands.length === 0) return;
    setSelection((current) => {
      const start = Math.min(current, filteredCommands.length - 1);
      let next = start;
      for (let step = 0; step < filteredCommands.length; step += 1) {
        next = (next + delta + filteredCommands.length) % filteredCommands.length;
        if (!filteredCommands[next].disabled) return next;
      }
      return start;
    });
  }

  function handleDialogKeyDown(event: ReactKeyboardEvent<HTMLDivElement>) {
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      close();
      return;
    }

    if (event.key === "Tab") {
      const dialog = dialogRef.current;
      if (!dialog) return;
      const focusable = Array.from(dialog.querySelectorAll<HTMLElement>(
        'a[href], button:not([disabled]), input:not([disabled]), [tabindex]:not([tabindex="-1"])',
      )).filter((element) => element.getClientRects().length > 0);
      if (focusable.length === 0) {
        event.preventDefault();
        return;
      }
      const first = focusable[0];
      const last = focusable[focusable.length - 1];
      if (event.shiftKey && document.activeElement === first) {
        event.preventDefault();
        last.focus();
      } else if (!event.shiftKey && document.activeElement === last) {
        event.preventDefault();
        first.focus();
      }
      return;
    }

    if (event.key === "ArrowDown") {
      event.preventDefault();
      if (event.target !== inputRef.current) inputRef.current?.focus();
      moveSelection(1);
      return;
    }

    if (event.key === "ArrowUp") {
      event.preventDefault();
      if (event.target !== inputRef.current) inputRef.current?.focus();
      moveSelection(-1);
      return;
    }

    if (event.key === "Enter") {
      if (event.nativeEvent.isComposing || event.target !== inputRef.current) return;
      event.preventDefault();
      void runCommand(selectedCommand);
    }
  }

  if (!open) return null;

  return (
    <div
      className="command-overlay"
      onMouseDown={(event) => {
        if (event.target === event.currentTarget) close();
      }}
    >
      <div
        ref={dialogRef}
        className="command-dialog"
        role="dialog"
        aria-modal="true"
        aria-labelledby={TITLE_ID}
        aria-busy={busyId !== null || undefined}
        onKeyDown={handleDialogKeyDown}
      >
        <h2 id={TITLE_ID} className="command-sr-only">Command palette</h2>
        <p id={HELP_ID} className="command-sr-only">
          Use the up and down arrow keys to move through commands. Press Enter to run the selected command.
          Press Escape to close.
        </p>

        <div className="command-dialog-head">
          <Search className="command-search-icon" size={16} aria-hidden="true" />
          <input
            ref={inputRef}
            className="command-input"
            type="text"
            value={query}
            onChange={(event) => {
              setQuery(event.target.value);
              setSelection(0);
            }}
            placeholder="Search commands, traces and scenarios"
            aria-label="Search commands"
            role="combobox"
            aria-expanded="true"
            aria-controls={LIST_ID}
            aria-autocomplete="list"
            aria-activedescendant={selectedIndex >= 0 ? `command-option-${selectedIndex}` : undefined}
            aria-describedby={HELP_ID}
            autoComplete="off"
            spellCheck={false}
          />
          <button
            type="button"
            className="command-esc"
            onClick={close}
            aria-label="Close command palette"
          >
            <span aria-hidden="true">esc</span>
          </button>
        </div>

        <div
          ref={listRef}
          id={LIST_ID}
          className="command-list"
          role="listbox"
          aria-label="Commands"
        >
          {groups.map(({ group, items, note }) => {
            const groupId = `command-group-${group.toLowerCase().replace(/[^a-z0-9]+/g, "-")}`;
            return (
              <div className="command-group" role="group" aria-labelledby={groupId} key={group}>
                <div className="command-group-head" role="presentation">
                  <span className="command-group-label" id={groupId}>{group}</span>
                  {items.length > 0 && (
                    <span className="command-group-count" aria-hidden="true">{items.length}</span>
                  )}
                </div>

                {items.map(({ command, index }) => {
                  const isSelected = index === selectedIndex;
                  const isPending = busyId === command.id;
                  const Icon = command.icon;
                  return (
                    <div
                      id={`command-option-${index}`}
                      key={command.id}
                      ref={(node) => {
                        if (node) rowRefs.current.set(command.id, node);
                        else rowRefs.current.delete(command.id);
                      }}
                      className="command-row"
                      role="option"
                      aria-selected={isSelected}
                      aria-disabled={command.disabled || undefined}
                      data-selected={isSelected ? "true" : undefined}
                      data-disabled={command.disabled ? "true" : undefined}
                      title={command.detail}
                      tabIndex={-1}
                      onMouseDown={(event) => event.preventDefault()}
                      onMouseEnter={() => {
                        if (!command.disabled) setSelection(index);
                      }}
                      onClick={() => {
                        if (command.disabled) return;
                        inputRef.current?.focus();
                        void runCommand(command);
                      }}
                    >
                      <span className="command-icon" aria-hidden="true">
                        <Icon size={14} />
                      </span>
                      <span className="command-copy">
                        <span className="command-label">{command.label}</span>
                        {command.detail && (
                          <span className="command-detail">{isPending ? "Running…" : command.detail}</span>
                        )}
                      </span>
                      <span className="command-meta">
                        {isPending ? (
                          <LoaderCircle className="spin" size={12} aria-hidden="true" />
                        ) : command.hint ? (
                          command.hint
                        ) : isSelected ? (
                          <CornerDownLeft size={12} aria-hidden="true" />
                        ) : null}
                      </span>
                    </div>
                  );
                })}

                {note && (
                  <div
                    className={`command-note command-note-${note.kind}`}
                    title={note.title}
                    role="presentation"
                  >
                    {note.kind === "loading" && <LoaderCircle className="spin" size={11} aria-hidden="true" />}
                    <span>{note.text}</span>
                  </div>
                )}
              </div>
            );
          })}

          {filteredCommands.length === 0 && (
            <div className="command-empty" role="option" aria-selected="false" aria-disabled="true">
              <strong>No commands match</strong>
              <span>Try “checkout”, “traffic”, a scenario, or a trace ID.</span>
            </div>
          )}
        </div>

        <div className="command-foot">
          <div className="command-foot-hints">
            <span><kbd>↑</kbd><kbd>↓</kbd> Move</span>
            <span><kbd>↵</kbd> Run</span>
            <span><kbd>esc</kbd> Close</span>
          </div>
          <span className="command-foot-count" aria-hidden="true">
            {filteredCommands.length} {filteredCommands.length === 1 ? "command" : "commands"}
          </span>
        </div>
      </div>
    </div>
  );
}

function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : "The request failed.";
}

function checkoutFailure(result: CheckoutResult): string {
  if (result.error) return result.error;
  if (result.success === false) return result.message || "The gateway reported a failed checkout.";
  return "";
}

function checkoutSuccessDetail(result: CheckoutResult): string {
  const parts: string[] = [];
  if (result.gatewayStatusCode != null) parts.push(`HTTP ${result.gatewayStatusCode}`);
  if (result.message) parts.push(result.message);
  return parts.join(" · ") || "A new trace was recorded.";
}

function outcomeLabel(result: CheckoutResult | undefined): string {
  if (!result) return "unknown";
  if (result.error || result.success === false) return "failed";
  if (result.success === true) return "ok";
  return "unknown";
}
