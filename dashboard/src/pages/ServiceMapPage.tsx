import "../styles/map.css";
import { useCallback, useEffect, useMemo, useRef, useState, type KeyboardEvent } from "react";
import {
  applyNodeChanges,
  Background,
  Controls,
  Handle,
  MarkerType,
  MiniMap,
  Position,
  ReactFlow,
  type Edge,
  type Node,
  type NodeProps,
  type ReactFlowInstance,
} from "@xyflow/react";
import { LocateFixed, Maximize2, RotateCcw, Server, X } from "lucide-react";
import { api } from "../api/client";
import type { DependencyEdge, ServiceNode } from "../types/tracing";
import { EmptyState, LoadingState } from "../components/States";
import { displayServiceName, formatLatency, formatMs, pluralize } from "../lib/format";

interface Props {
  refreshKey: number;
  onDataStatus: (status: "live" | "unavailable") => void;
}

type ServiceNodeData = {
  label: string;
  rawName: string;
  status: ServiceNode["status"];
  averageLatencyMs: number | null;
  requestCount: number | null;
  recentRequestCount: number | null;
  recentErrorCount: number | null;
  recentErrorRate: number | null;
  errorWindowSeconds: number;
  [key: string]: unknown;
};

const DEFAULT_ERROR_WINDOW_SECONDS = 5 * 60;

const STATIC_NODES: ServiceNode[] = [
  { id: "traceflow-api", name: "traceflow-api", status: "unknown" },
  { id: "gateway", name: "gateway", status: "unknown" },
  { id: "auth-service", name: "auth-service", status: "unknown" },
  { id: "order-service", name: "order-service", status: "unknown" },
  { id: "payment-service", name: "payment-service", status: "unknown" },
  { id: "inventory-service", name: "inventory-service", status: "unknown" },
];

const STATIC_EDGES: DependencyEdge[] = [
  { id: "traceflow-api-gateway", source: "traceflow-api", target: "gateway" },
  { id: "gateway-auth", source: "gateway", target: "auth-service" },
  { id: "gateway-order", source: "gateway", target: "order-service" },
  { id: "order-payment", source: "order-service", target: "payment-service" },
  { id: "order-inventory", source: "order-service", target: "inventory-service" },
];

const NODE_TYPES = { service: ServiceFlowNode };
const FIT_VIEW_OPTIONS = { padding: 0.18, minZoom: 0.35, maxZoom: 1.15 };
const LAYOUT_STORAGE_PREFIX = "traceflow.map.positions.v1";
const MINIMAP_MIN_CANVAS_WIDTH = 620;
const NUDGE_STEP = 20;
const NUDGE_STEP_FAST = 60;

const EDGE_STROKE = "#3f5878";
const EDGE_ACCENT = "#5cc8e8";
const EDGE_DIM = "#2a3a4d";
const EDGE_LABEL = "#b7c4d4";
const EDGE_LABEL_DIM = "#61748a";
const EDGE_LABEL_ACCENT = "#d3f1fb";
const EDGE_LABEL_BG = "#111823";

const MINIMAP_BG = "#0b1017";
const MINIMAP_MASK = "rgba(8, 12, 18, 0.74)";
const MINIMAP_MASK_STROKE = "rgba(148, 170, 200, 0.34)";
const MINIMAP_NODE = "#5f7899";
const MINIMAP_NODE_HEALTHY = "#4fd1a1";
const MINIMAP_NODE_DEGRADED = "#f27a85";
const MINIMAP_NODE_STROKE = "#0b1017";

const NUDGE_DIRECTIONS: Record<string, { dx: number; dy: number; label: string }> = {
  ArrowLeft: { dx: -1, dy: 0, label: "left" },
  ArrowRight: { dx: 1, dy: 0, label: "right" },
  ArrowUp: { dx: 0, dy: -1, label: "up" },
  ArrowDown: { dx: 0, dy: 1, label: "down" },
};

export default function ServiceMapPage({ refreshKey, onDataStatus }: Props) {
  const compact = useCompactLayout();
  const scope: LayoutScope = compact ? "mobile" : "desktop";
  const flowRef = useRef<ReactFlowInstance<Node<ServiceNodeData>, Edge> | null>(null);
  const canvasRef = useRef<HTMLElement | null>(null);
  const selectedIdRef = useRef<string | null>(null);
  const [nodes, setNodes] = useState<Node<ServiceNodeData>[]>([]);
  const [dependencyEdges, setDependencyEdges] = useState<DependencyEdge[]>([]);
  const [services, setServices] = useState<ServiceNode[]>([]);
  const [selected, setSelected] = useState<ServiceNode | null>(null);
  const [dataSource, setDataSource] = useState<"static" | "telemetry">("static");
  const [errorWindowSeconds, setErrorWindowSeconds] = useState(DEFAULT_ERROR_WINDOW_SECONDS);
  const [sourceMessage, setSourceMessage] = useState("");
  const [announcement, setAnnouncement] = useState("");
  const [customLayout, setCustomLayout] = useState(false);
  const [canvasWidth, setCanvasWidth] = useState(0);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  const selectService = useCallback((service: ServiceNode) => {
    setNodes((current) => current.map((item) => ({ ...item, selected: item.id === service.id })));
    setSelected(service);
    setAnnouncement(`Showing details for ${displayServiceName(service.name)}.`);
  }, []);

  const clearSelection = useCallback(() => {
    setSelected(null);
    setNodes((current) => current.map((item) => ({ ...item, selected: false })));
    setAnnouncement("Service details closed.");
  }, []);

  useEffect(() => { selectedIdRef.current = selected?.id ?? null; }, [selected]);

  const load = useCallback(async () => {
    setLoading(true);
    setError("");

    const applyTopology = (serviceNodes: ServiceNode[], edges: DependencyEdge[]) => {
      const currentSelected = selectedIdRef.current
        ? serviceNodes.find((service) => service.id === selectedIdRef.current) ?? null
        : null;
      const baseNodes = toFlowNodes(serviceNodes, compact).map((node) => ({
        ...node,
        selected: node.id === currentSelected?.id,
      }));
      const saved = readSavedLayout(compact ? "mobile" : "desktop");
      const positioned = applySavedLayout(baseNodes, saved);

      setServices(serviceNodes);
      setNodes(positioned.nodes);
      setDependencyEdges(edges);
      setSelected(currentSelected);
      setCustomLayout(positioned.applied);
    };

    try {
      const data = await api.dependencies();
      const serviceNodes = data.nodes?.length ? data.nodes : STATIC_NODES;
      const dependencyEdges = data.edges?.length ? data.edges : STATIC_EDGES;
      const errorWindow = data.errorWindowSeconds && data.errorWindowSeconds > 0
        ? data.errorWindowSeconds
        : DEFAULT_ERROR_WINDOW_SECONDS;
      setErrorWindowSeconds(errorWindow);
      setNodes(toFlowNodes(serviceNodes, compact, errorWindow).map((node) => ({
        ...node,
        selected: node.id === selectedIdRef.current,
      })));
      setEdges(toFlowEdges(dependencyEdges));
      setDataSource(data.dataSource || "static");
      setSourceMessage(data.message || "");
      onDataStatus("live");
    } catch (err) {
      applyTopology(STATIC_NODES, STATIC_EDGES);
      setDataSource("static");
      setErrorWindowSeconds(DEFAULT_ERROR_WINDOW_SECONDS);
      setSourceMessage("");
      setError(err instanceof Error ? err.message : "Could not reach the dependency API.");
      onDataStatus("unavailable");
    } finally {
      setLoading(false);
    }
  }, [compact, onDataStatus]);

  useEffect(() => { void load(); }, [load, refreshKey]);

  useEffect(() => {
    if (!nodes.length) return;
    const frame = window.requestAnimationFrame(() => {
      void flowRef.current?.fitView(FIT_VIEW_OPTIONS);
    });
    return () => window.cancelAnimationFrame(frame);
  }, [compact, nodes.length]);

  useEffect(() => {
    const element = canvasRef.current;
    if (!element) return;
    let frame = 0;
    const observer = new ResizeObserver((entries) => {
      setCanvasWidth(entries[0]?.contentRect.width ?? element.getBoundingClientRect().width);
      window.cancelAnimationFrame(frame);
      frame = window.requestAnimationFrame(() => {
        void flowRef.current?.fitView(FIT_VIEW_OPTIONS);
      });
    });
    observer.observe(element);
    return () => {
      observer.disconnect();
      window.cancelAnimationFrame(frame);
    };
  }, [loading]);

  const selectedId = selected?.id ?? null;

  const connectedIds = useMemo(() => {
    const ids = new Set<string>();
    if (!selectedId) return ids;
    ids.add(selectedId);
    dependencyEdges.forEach((edge) => {
      if (edge.source === selectedId) ids.add(edge.target);
      if (edge.target === selectedId) ids.add(edge.source);
    });
    return ids;
  }, [dependencyEdges, selectedId]);

  const displayNodes = useMemo(() => nodes.map((node) => {
    const dimmed = selectedId !== null && !connectedIds.has(node.id);
    return dimmed ? { ...node, className: "map-node-dimmed" } : node;
  }), [connectedIds, nodes, selectedId]);

  const displayEdges = useMemo(
    () => toFlowEdges(dependencyEdges, selectedId),
    [dependencyEdges, selectedId],
  );

  const connectedCalls = useMemo<ConnectedCall[]>(() => {
    if (!selectedId) return [];
    const serviceNames = new Map(nodes.map((node) => [node.id, node.data.rawName]));
    const calls: ConnectedCall[] = [];

    dependencyEdges.forEach((edge) => {
      const outbound = edge.source === selectedId;
      const inbound = edge.target === selectedId;
      if (!outbound && !inbound) return;
      const otherId = outbound ? edge.target : edge.source;
      calls.push({
        id: `${edge.id}:${outbound ? "out" : "in"}`,
        direction: outbound ? "out" : "in",
        serviceId: otherId,
        serviceName: serviceNames.get(otherId) ?? otherId,
        averageLatencyMs: edge.averageLatencyMs ?? null,
        callCount: edge.callCount ?? null,
      });
    });

    return calls;
  }, [dependencyEdges, nodes, selectedId]);

  const miniMapVisible = !compact && (canvasWidth === 0 || canvasWidth >= MINIMAP_MIN_CANVAS_WIDTH);

  function fitAll() {
    void flowRef.current?.fitView({ ...FIT_VIEW_OPTIONS, duration: 260 });
    setAnnouncement("Fitted the full service topology.");
  }

  function focusSelection() {
    if (!selected) return;
    const ids = new Set([selected.id]);
    dependencyEdges.forEach((edge) => {
      if (edge.source === selected.id) ids.add(edge.target);
      if (edge.target === selected.id) ids.add(edge.source);
    });
    const focusNodes = nodes.filter((node) => ids.has(node.id));
    if (!focusNodes.length) return;

    void flowRef.current?.fitView({
      duration: 260,
      maxZoom: 1.15,
      minZoom: 0.45,
      nodes: focusNodes,
      padding: 0.32,
    });
    const neighborCount = ids.size - 1;
    setAnnouncement(neighborCount > 0
      ? `Focused ${displayServiceName(selected.name)} and ${pluralize(neighborCount, "connected service")}.`
      : `Focused ${displayServiceName(selected.name)}.`);
  }

  function resetLayout() {
    clearSavedLayout(scope);
    setCustomLayout(false);
    const baseServices = services.length ? services : STATIC_NODES;
    setNodes(toFlowNodes(baseServices, compact).map((node) => ({
      ...node,
      selected: node.id === selectedId,
    })));
    setAnnouncement("Layout reset to the default arrangement.");
    window.requestAnimationFrame(() => {
      void flowRef.current?.fitView({ ...FIT_VIEW_OPTIONS, duration: 260 });
    });
  }

  function handleNodeDragStop(dragged: Node<ServiceNodeData>) {
    const nextNodes = nodes.map((node) => (
      node.id === dragged.id ? { ...node, position: { ...dragged.position } } : node
    ));
    setNodes(nextNodes);
    writeSavedLayout(scope, nextNodes);
    setCustomLayout(true);
    setAnnouncement(
      `${displayServiceName(dragged.data.rawName)} placed at ${Math.round(dragged.position.x)}, ${Math.round(dragged.position.y)}. Custom layout saved.`,
    );
  }

  function nudgeSelectedNode(dx: number, dy: number, step: number, label: string) {
    if (!selected) return;
    const node = nodes.find((item) => item.id === selected.id);
    if (!node) return;
    const position = {
      x: node.position.x + dx * step,
      y: node.position.y + dy * step,
    };
    const nextNodes = nodes.map((item) => (
      item.id === selected.id ? { ...item, position } : item
    ));

    setNodes(nextNodes);
    writeSavedLayout(scope, nextNodes);
    setCustomLayout(true);
    setAnnouncement(
      `${displayServiceName(selected.name)} moved ${step} pixels ${label}. Position ${Math.round(position.x)}, ${Math.round(position.y)}. Custom layout saved.`,
    );
  }

  function handleMapKeyDown(event: KeyboardEvent<HTMLDivElement>) {
    const target = event.target as HTMLElement;
    if (target.closest("input, textarea, select, [contenteditable='true']")) return;

    if (event.key === "Escape") {
      if (!selected) return;
      event.preventDefault();
      event.stopPropagation();
      clearSelection();
      return;
    }

    if (event.key === "Enter" || event.key === " ") {
      const nodeElement = target.closest<HTMLElement>(".react-flow__node");
      const node = nodeElement ? nodes.find((item) => item.id === nodeElement.dataset.id) : undefined;
      if (!node) return;
      event.preventDefault();
      event.stopPropagation();
      selectService(serviceFromFlowNode(node));
      return;
    }

    if (!selected) return;
    const direction = NUDGE_DIRECTIONS[event.key];
    if (!direction) return;
    event.preventDefault();
    event.stopPropagation();
    nudgeSelectedNode(
      direction.dx,
      direction.dy,
      event.shiftKey ? NUDGE_STEP_FAST : NUDGE_STEP,
      direction.label,
    );
  }

  if (loading) return <LoadingState label="Loading service topology" variant="map" />;

  return (
    <div className={`map-layout ${selected ? "has-selection" : ""}`} onKeyDownCapture={handleMapKeyDown}>
      <span className="sr-only" role="status">{announcement}</span>
      <section className="map-canvas" ref={canvasRef}>
        {error && (
          <div className="map-alert" role="alert">
            <span>{error}</span>
            <button onClick={() => void load()}>Retry</button>
          </div>
        )}
        <div
          className="map-source"
          title="Status is a TCP reachability probe. Edge timings and counts are sampled from the newest demo traces."
        >
          <i className={dataSource === "telemetry" ? "live" : "static"} />
          {sourceMessage || (dataSource === "telemetry" ? "Telemetry-derived topology" : "Static demo topology")}
        </div>
        <div className="map-hint map-arrange-hint">Drag a node to arrange the map</div>
        <div className="map-toolbar" role="group" aria-label="Map layout controls">
          {customLayout && (
            <span className="map-custom-flag" title="Custom layout saved in this browser">
              <span className={compact ? "sr-only" : undefined}>Custom layout</span>
            </span>
          )}
          <button type="button" className="map-tool-button" onClick={fitAll} title="Fit view">
            <Maximize2 size={12} /> <span className={compact ? "sr-only" : undefined}>Fit view</span>
          </button>
          <button type="button" className="map-tool-button" onClick={resetLayout} title="Reset layout">
            <RotateCcw size={12} /> <span className={compact ? "sr-only" : undefined}>Reset layout</span>
          </button>
        </div>
        {nodes.length === 0 ? (
          <EmptyState title="No service topology" message="The API has not returned nodes or edges." />
        ) : (
          <ReactFlow
            nodes={displayNodes}
            edges={displayEdges}
            nodeTypes={NODE_TYPES}
            fitView
            fitViewOptions={FIT_VIEW_OPTIONS}
            minZoom={0.3}
            nodesConnectable={false}
            nodesDraggable={true}
            edgesFocusable={false}
            onInit={(instance) => { flowRef.current = instance; }}
            onNodesChange={(changes) => {
              const layoutChanges = changes.filter(
                (change) => change.type === "position" || change.type === "dimensions",
              );
              if (!layoutChanges.length) return;
              setNodes((current) => applyNodeChanges(layoutChanges, current));
            }}
            onNodeClick={(_, node) => selectService(serviceFromFlowNode(node))}
            onNodeDragStop={(_, dragged) => handleNodeDragStop(dragged)}
            onPaneClick={clearSelection}
          >
            <Background gap={24} size={1} color="#1b2635" />
            {miniMapVisible && (
              <MiniMap
                position="bottom-left"
                className="map-minimap"
                style={{ width: 158, height: 98 }}
                pannable
                zoomable={false}
                ariaLabel="Service map minimap"
                bgColor={MINIMAP_BG}
                maskColor={MINIMAP_MASK}
                maskStrokeColor={MINIMAP_MASK_STROKE}
                maskStrokeWidth={1}
                nodeBorderRadius={4}
                nodeColor={(node) => minimapNodeColor((node.data as ServiceNodeData | undefined)?.status)}
                nodeStrokeColor={MINIMAP_NODE_STROKE}
                nodeStrokeWidth={1}
              />
            )}
            <Controls position="bottom-right" showInteractive={false} />
          </ReactFlow>
        )}
        <div className="map-legend">
          <span><i className="healthy" />Healthy</span>
          <span><i className="degraded" />Degraded</span>
          <span><i className="unknown" />No data</span>
          <span><i className="recent-errors" />Errors in last {formatErrorWindow(errorWindowSeconds)}</span>
        </div>
      </section>

      {selected && (
        <aside className="node-panel" aria-label="Service details">
          <button className="close-button" onClick={clearSelection} aria-label="Close service details"><X size={15} /></button>
          <h2>{displayServiceName(selected.name)}</h2>
          <div className={`detail-status ${selected.status}`}>
            <i /> {statusLabel(selected.status)}
          </div>
          <dl>
            <div><dt>Service ID</dt><dd className="mono">{selected.name}</dd></div>
            <div><dt>Avg inbound latency</dt><dd>{selected.averageLatencyMs != null ? formatLatency(selected.averageLatencyMs) : "Unavailable"}</dd></div>
            <div><dt>Checkout traces</dt><dd>{selected.requestCount != null ? pluralize(selected.requestCount, "checkout trace") : "Unavailable"}</dd></div>
            <div>
              <dt>Recent errors ({formatErrorWindow(errorWindowSeconds)})</dt>
              <dd className={(selected.recentErrorCount ?? 0) > 0 ? "has-recent-errors" : ""}>
                {selected.recentRequestCount != null
                  ? `${selected.recentErrorCount ?? 0} / ${selected.recentRequestCount} (${formatMs((selected.recentErrorRate ?? 0) * 100)}%)`
                  : "No recent checkout traces"}
              </dd>
            </div>
          </dl>
          <p>Health is TCP reachability; recent errors are measured from checkout traces. Latency is the average inbound span across sampled checkout traces.</p>
        </aside>
      )}
    </div>
  );
}

function ServiceFlowNode({ data, selected }: NodeProps<Node<ServiceNodeData>>) {
  const errorCount = data.recentErrorCount ?? 0;
  const windowLabel = formatErrorWindow(data.errorWindowSeconds);
  return (
    <div className={`flow-node ${data.status} ${errorCount > 0 ? "has-recent-errors" : ""} ${selected ? "selected" : ""}`}>
      <Handle type="target" position={Position.Top} className="flow-handle" />
      <span className={`flow-node-icon ${data.status}`}><Server size={14} /></span>
      <div className="flow-node-copy">
        <strong>{data.label}</strong>
        <small>{data.rawName}</small>
      </div>
      <i className={`flow-node-status ${data.status}`} aria-hidden="true" />
      {errorCount > 0 && (
        <span
          className="flow-node-error-badge"
          title={`${errorCount} failed checkout ${errorCount === 1 ? "trace" : "traces"} in the last ${windowLabel}`}
          aria-hidden="true"
        >
          ! {errorCount}
        </span>
      )}
      <Handle type="source" position={Position.Bottom} className="flow-handle" />
    </div>
  );
}

function toFlowNodes(
  services: ServiceNode[],
  compact: boolean,
  errorWindowSeconds = DEFAULT_ERROR_WINDOW_SECONDS,
): Node<ServiceNodeData>[] {
  const positions: Record<string, { x: number; y: number }> = compact ? {
    "traceflow-api": { x: 201, y: 0 },
    gateway: { x: 201, y: 125 },
    "auth-service": { x: -40, y: 250 },
    "order-service": { x: 201, y: 375 },
    "payment-service": { x: 60, y: 510 },
    "inventory-service": { x: 297, y: 510 },
  } : {
    "traceflow-api": { x: 300, y: 0 },
    gateway: { x: 300, y: 130 },
    "auth-service": { x: 60, y: 260 },
    "order-service": { x: 300, y: 390 },
    "payment-service": { x: 130, y: 530 },
    "inventory-service": { x: 470, y: 530 },
  };
  return services.map((service, index) => ({
    id: service.id,
    type: "service",
    ariaRole: "button",
    ariaLabel: `Inspect ${displayServiceName(service.name)} service. Status: ${statusLabel(service.status)}.${
      (service.recentErrorCount ?? 0) > 0
        ? ` ${service.recentErrorCount} failed checkout ${service.recentErrorCount === 1 ? "trace" : "traces"} in the last ${formatErrorWindow(errorWindowSeconds)}.`
        : ""
    }`,
    initialWidth: 176,
    initialHeight: 58,
    position: positions[service.id] || {
      x: 130 + (index % 3) * 170,
      y: 150 + Math.floor(index / 3) * 130,
    },
    data: {
      label: displayServiceName(service.name),
      rawName: service.name,
      status: service.status,
      averageLatencyMs: service.averageLatencyMs ?? null,
      requestCount: service.requestCount ?? null,
      recentRequestCount: service.recentRequestCount ?? null,
      recentErrorCount: service.recentErrorCount ?? null,
      recentErrorRate: service.recentErrorRate ?? null,
      errorWindowSeconds,
    },
  }));
}

function serviceFromFlowNode(node: Node<ServiceNodeData>): ServiceNode {
  const data = node.data;
  return {
    id: node.id,
    name: data.rawName,
    status: data.status,
    averageLatencyMs: data.averageLatencyMs,
    requestCount: data.requestCount,
    recentRequestCount: data.recentRequestCount,
    recentErrorCount: data.recentErrorCount,
    recentErrorRate: data.recentErrorRate,
  };
}

function formatErrorWindow(seconds: number) {
  return seconds % 60 === 0 ? `${seconds / 60}m` : `${seconds}s`;
}

function statusLabel(status: ServiceNode["status"]) {
  return status === "healthy" ? "Healthy" : status === "degraded" ? "Degraded" : "No data";
}

function minimapNodeColor(status: ServiceNode["status"] | undefined) {
  if (status === "healthy") return MINIMAP_NODE_HEALTHY;
  if (status === "degraded") return MINIMAP_NODE_DEGRADED;
  return MINIMAP_NODE;
}

function toFlowEdges(edges: DependencyEdge[], selectedId: string | null): Edge[] {
  return edges.map((edge) => {
    const connected = selectedId === null
      || edge.source === selectedId
      || edge.target === selectedId;
    const emphasized = selectedId !== null && connected;
    const dimmed = selectedId !== null && !connected;
    const stroke = emphasized ? EDGE_ACCENT : dimmed ? EDGE_DIM : EDGE_STROKE;

    return {
      id: edge.id,
      source: edge.source,
      target: edge.target,
      type: "smoothstep",
      label: edge.averageLatencyMs != null ? `${formatMs(edge.averageLatencyMs)} ms` : undefined,
      markerEnd: { type: MarkerType.ArrowClosed, color: stroke, width: 16, height: 16 },
      style: {
        stroke,
        strokeWidth: emphasized ? 2 : 1.5,
        opacity: dimmed ? 0.45 : 1,
      },
      labelStyle: {
        fill: dimmed ? EDGE_LABEL_DIM : emphasized ? EDGE_LABEL_ACCENT : EDGE_LABEL,
        fontSize: 10,
        fontWeight: 600,
      },
      labelBgStyle: {
        fill: EDGE_LABEL_BG,
        fillOpacity: dimmed ? 0.6 : 1,
        stroke: emphasized ? "rgba(92, 200, 232, 0.45)" : "#263241",
        strokeWidth: 1,
      },
      labelBgPadding: [6, 3],
      labelBgBorderRadius: 5,
      zIndex: emphasized ? 10 : 0,
    };
  });
}

function layoutKey(scope: LayoutScope) {
  return `${LAYOUT_STORAGE_PREFIX}.${scope}`;
}

function readSavedLayout(scope: LayoutScope): SavedLayout | null {
  try {
    const raw = window.localStorage.getItem(layoutKey(scope));
    if (!raw) return null;
    const parsed: unknown = JSON.parse(raw);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return null;

    const layout: SavedLayout = {};
    Object.entries(parsed as Record<string, unknown>).forEach(([id, value]) => {
      if (!value || typeof value !== "object") return;
      const { x, y } = value as { x?: unknown; y?: unknown };
      if (typeof x === "number" && Number.isFinite(x) && typeof y === "number" && Number.isFinite(y)) {
        layout[id] = { x, y };
      }
    });

    return Object.keys(layout).length ? layout : null;
  } catch {
    return null;
  }
}

function applySavedLayout(nodes: Node<ServiceNodeData>[], layout: SavedLayout | null) {
  if (!layout || nodes.length === 0) return { nodes, applied: false };
  const complete = nodes.every((node) => {
    const position = layout[node.id];
    return position != null && Number.isFinite(position.x) && Number.isFinite(position.y);
  });
  if (!complete) return { nodes, applied: false };

  return {
    nodes: nodes.map((node) => ({
      ...node,
      position: { x: layout[node.id].x, y: layout[node.id].y },
    })),
    applied: true,
  };
}

function writeSavedLayout(scope: LayoutScope, nodes: Node<ServiceNodeData>[]) {
  const layout: SavedLayout = {};
  nodes.forEach((node) => {
    const { x, y } = node.position;
    if (Number.isFinite(x) && Number.isFinite(y)) {
      layout[node.id] = { x, y };
    }
  });
  if (!Object.keys(layout).length) return;

  try {
    window.localStorage.setItem(layoutKey(scope), JSON.stringify(layout));
  } catch {
    // A full or disabled localStorage should not break the map.
  }
}

function clearSavedLayout(scope: LayoutScope) {
  try {
    window.localStorage.removeItem(layoutKey(scope));
  } catch {
    // Ignore storage failures; the in-memory reset still applies.
  }
}

function useCompactLayout() {
  const query = "(max-width: 760px)";
  const [compact, setCompact] = useState(() => window.matchMedia(query).matches);

  useEffect(() => {
    const media = window.matchMedia(query);
    const update = () => setCompact(media.matches);
    update();
    media.addEventListener("change", update);
    return () => media.removeEventListener("change", update);
  }, []);

  return compact;
}
