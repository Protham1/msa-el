import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { Link } from "react-router-dom";
import { X } from "lucide-react";

export type ToastTone = "success" | "error" | "info";

export interface ToastLink {
  label: string;
  to: string;
}

export interface ToastInput {
  title: string;
  detail?: string;
  tone?: ToastTone;
  link?: ToastLink;
  durationMs?: number;
}

interface ToastRecord extends ToastInput {
  id: number;
  tone: ToastTone;
  durationMs: number;
}

interface ToastContextValue {
  notify: (toast: ToastInput) => number;
  dismiss: (id: number) => void;
}

const TOAST_LIMIT = 4;
const DEFAULT_DURATION_MS = 6000;

const ToastContext = createContext<ToastContextValue | null>(null);

export function useToast(): ToastContextValue {
  const value = useContext(ToastContext);
  if (!value) throw new Error("useToast must be called inside a ToastProvider.");
  return value;
}

export function ToastProvider({ children }: { children: ReactNode }) {
  const [toasts, setToasts] = useState<ToastRecord[]>([]);
  const nextId = useRef(0);

  const dismiss = useCallback((id: number) => {
    setToasts((current) => current.filter((toast) => toast.id !== id));
  }, []);

  const notify = useCallback((input: ToastInput) => {
    const id = nextId.current++;
    const toast: ToastRecord = {
      ...input,
      id,
      tone: input.tone ?? "info",
      durationMs: input.durationMs ?? DEFAULT_DURATION_MS,
    };
    // A fourth notification is kept; older ones fold away so the stack never
    // grows past the corner of the sheet.
    setToasts((current) => [...current, toast].slice(-TOAST_LIMIT));
    return id;
  }, []);

  const value = useMemo(() => ({ notify, dismiss }), [notify, dismiss]);

  return (
    <ToastContext.Provider value={value}>
      {children}
      <div className="ws-toast-stack" role="region" aria-label="Notifications">
        {toasts.map((toast) => (
          <ToastItem key={toast.id} toast={toast} onDismiss={dismiss} />
        ))}
      </div>
    </ToastContext.Provider>
  );
}

function ToastItem({ toast, onDismiss }: { toast: ToastRecord; onDismiss: (id: number) => void }) {
  const { id, title, detail, tone, link, durationMs } = toast;
  const remainingRef = useRef(durationMs);
  const startedAtRef = useRef(0);
  const timerRef = useRef<number | null>(null);
  const pauseReasons = useRef(new Set<string>());

  const clearTimer = useCallback(() => {
    if (timerRef.current != null) {
      window.clearTimeout(timerRef.current);
      timerRef.current = null;
    }
  }, []);

  const schedule = useCallback((ms: number) => {
    clearTimer();
    if (ms <= 0) {
      onDismiss(id);
      return;
    }
    startedAtRef.current = Date.now();
    timerRef.current = window.setTimeout(() => {
      timerRef.current = null;
      onDismiss(id);
    }, ms);
  }, [clearTimer, id, onDismiss]);

  useEffect(() => {
    remainingRef.current = durationMs;
    if (pauseReasons.current.size === 0) schedule(durationMs);
    return clearTimer;
  }, [durationMs, schedule, clearTimer]);

  function pause(reason: string) {
    if (durationMs <= 0 || pauseReasons.current.has(reason)) return;
    pauseReasons.current.add(reason);
    if (timerRef.current == null) return;
    window.clearTimeout(timerRef.current);
    timerRef.current = null;
    remainingRef.current = Math.max(0, remainingRef.current - (Date.now() - startedAtRef.current));
  }

  function resume(reason: string) {
    pauseReasons.current.delete(reason);
    if (durationMs <= 0 || pauseReasons.current.size > 0 || timerRef.current != null) return;
    if (remainingRef.current <= 0) {
      onDismiss(id);
      return;
    }
    schedule(remainingRef.current);
  }

  const isError = tone === "error";

  return (
    <div
      className="ws-toast"
      onPointerEnter={(event) => {
        if (event.pointerType !== "touch") pause("pointer");
      }}
      onPointerLeave={(event) => {
        if (event.pointerType !== "touch") resume("pointer");
      }}
      onFocusCapture={() => pause("focus")}
      onBlurCapture={(event) => {
        const next = event.relatedTarget;
        if (!(next instanceof Node) || !event.currentTarget.contains(next)) resume("focus");
      }}
    >
      <span className={`ws-toast-tone ${tone}`} aria-hidden="true" />
      <div className="ws-toast-body">
        <div
          className="ws-toast-message"
          role={isError ? "alert" : "status"}
          aria-live={isError ? "assertive" : "polite"}
          aria-atomic="true"
        >
          <p className="ws-toast-title">{title}</p>
          {detail && <p className="ws-toast-detail">{detail}</p>}
        </div>
        {link && (
          <Link className="ws-toast-link" to={link.to} onClick={() => onDismiss(id)}>
            {link.label}
          </Link>
        )}
      </div>
      <button
        type="button"
        className="ws-toast-dismiss"
        aria-label={`Dismiss ${title}`}
        onClick={() => onDismiss(id)}
      >
        <X size={13} aria-hidden="true" />
      </button>
    </div>
  );
}
