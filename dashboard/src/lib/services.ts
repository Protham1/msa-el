export interface ServiceLine {
  code: string;
  color: string;
}

// Stable line identities for the dark workspace. The same service keeps the
// same colour and code on every page, so the waterfall, map and compare views
// can be read at a glance.
const SERVICE_LINES: Record<string, ServiceLine> = {
  "traceflow-api": { code: "API", color: "#e8eef6" },
  gateway: { code: "GW", color: "#5cc8e8" },
  "auth-service": { code: "AU", color: "#4fd1a1" },
  "order-service": { code: "OR", color: "#f0a66e" },
  "payment-service": { code: "PY", color: "#a78bfa" },
  "inventory-service": { code: "IV", color: "#f2c66d" },
};

const FALLBACK_COLORS = ["#7aa7ff", "#5bd6a2", "#f28b95", "#8dd6c2", "#f0a66e", "#a78bfa"];

function fallbackCode(name: string) {
  const words = name.split(/[-_\s]+/).filter(Boolean);
  if (words.length > 1) {
    return words.slice(0, 2).map((word) => word[0]).join("").toUpperCase();
  }
  return name.slice(0, 2).toUpperCase();
}

function fallbackColor(name: string) {
  let hash = 0;
  for (let index = 0; index < name.length; index += 1) {
    hash = (hash * 31 + name.charCodeAt(index)) >>> 0;
  }
  return FALLBACK_COLORS[hash % FALLBACK_COLORS.length];
}

export function serviceLine(name: string): ServiceLine {
  return SERVICE_LINES[name] || { code: fallbackCode(name), color: fallbackColor(name) };
}

export function serviceCode(name: string): string {
  return serviceLine(name).code;
}
