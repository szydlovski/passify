import { createContext, memo, useCallback, useContext, useEffect, useId, useRef, useState, type ReactNode, type RefObject } from "react";
import { Link } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { api, ApiError, type LogLine, type Operation, type Service, type Step } from "./api";
import { useOpLogs } from "./live";

// ---------- icons (stroke, 16px, inherit color) ----------
const paths: Record<string, string> = {
  overview: "M3 12l9-8 9 8M5 10v10h14V10",
  projects: "M3 7h7l2 2h9v11H3z",
  deployments: "M4 12h4l3-7 3 14 3-7h3",
  domains: "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18M3 12h18M12 3c3 3 3 15 0 18M12 3c-3 3-3 15 0 18",
  databases: "M4 6c0-1.7 3.6-3 8-3s8 1.3 8 3-3.6 3-8 3-8-1.3-8-3v12c0 1.7 3.6 3 8 3s8-1.3 8-3V6",
  backups: "M4 4h16v5H4zM4 9v11h16V9M10 13h4",
  agents: "M12 3l2 5 5 2-5 2-2 5-2-5-5-2 5-2z",
  search: "M11 4a7 7 0 1 0 0 14 7 7 0 0 0 0-14M20 20l-3.5-3.5",
  plus: "M12 5v14M5 12h14",
  x: "M7 7l10 10M17 7L7 17",
  eye: "M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12M12 9a3 3 0 1 0 0 6 3 3 0 0 0 0-6",
  eyeOff: "M3 3l18 18M10.6 5.1A10 10 0 0 1 12 5c6.5 0 10 7 10 7a17 17 0 0 1-3.2 4M6.6 6.6A17 17 0 0 0 2 12s3.5 7 10 7a10 10 0 0 0 5.4-1.6M9.9 9.9a3 3 0 0 0 4.2 4.2",
  terminal: "M4 5h16v14H4zM7 9l3 3-3 3M12 15h5",
  rebuild: "M4 4v6h6M20 20v-6h-6M5.5 15a8 8 0 0 0 13.5 3M18.5 9A8 8 0 0 0 5 6",
  lock: "M6 11h12v9H6zM8 11V8a4 4 0 0 1 8 0v3",
  cloud: "M7 18h10a4 4 0 0 0 .5-8A6 6 0 0 0 6 9a4.5 4.5 0 0 0 1 9",
  close: "M6 6l12 12M18 6L6 18",
  copy: "M9 9h11v11H9zM5 15H4V4h11v1",
  file: "M6 3h8l4 4v14H6zM14 3v4h4",
  trash: "M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13",
  external: "M14 4h6v6M20 4l-9 9M18 14v6H4V6h6",
  download: "M12 4v11M7 10l5 5 5-5M5 20h14",
  drop: "M12 3v10M8 9l4 4 4-4M4 13v6a1 1 0 0 0 1 1h14a1 1 0 0 0 1-1v-6M4 13h4l1 3h6l1-3h4",
  palette: "M12 3a9 9 0 0 0 0 18c1.1 0 1.6-.8 1.6-1.6 0-.9-.6-1.2-.6-2 0-.9.7-1.6 1.6-1.6H17a4 4 0 0 0 4-4c0-4.9-4-8.8-9-8.8zM7.5 12h.01M9.5 7.5h.01M14.5 7.5h.01M17 11h.01",
  bell: "M6 16V11a6 6 0 0 1 12 0v5l2 2H4zM10 20a2 2 0 0 0 4 0",
  "bell-off": "M6 16V11a6 6 0 0 1 9.5-4.9M18 11v5l2 2H4l2-2M10 20a2 2 0 0 0 4 0M3 3l18 18",
  send: "M4 12l16-8-6 16-3-6zM11 14l9-10",
  logout: "M15 4h4v16h-4M10 8l-4 4 4 4M6 12h10",
  menu: "M4 7h16M4 12h16M4 17h16",
  plug: "M9 3v5M15 3v5M7 8h10v4a5 5 0 0 1-10 0zM12 17v4",
  server: "M4 4h16v7H4zM4 13h16v7H4zM8 7.5h.01M8 16.5h.01",
  activity: "M4 12h4l3-7 3 14 3-7h3",
  help: "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18M9.5 9.5a2.5 2.5 0 1 1 3.5 2.3c-.6.3-1 .8-1 1.5v.7M12 17h.01",
  more: "M6.5 12a1.5 1.5 0 1 1-3 0 1.5 1.5 0 0 1 3 0M13.5 12a1.5 1.5 0 1 1-3 0 1.5 1.5 0 0 1 3 0M20.5 12a1.5 1.5 0 1 1-3 0 1.5 1.5 0 0 1 3 0",
  settings: "M12.22 2h-.44a2 2 0 0 0-2 2v.18a2 2 0 0 1-1 1.73l-.43.25a2 2 0 0 1-2 0l-.15-.08a2 2 0 0 0-2.73.73l-.22.38a2 2 0 0 0 .73 2.73l.15.1a2 2 0 0 1 1 1.72v.51a2 2 0 0 1-1 1.74l-.15.09a2 2 0 0 0-.73 2.73l.22.38a2 2 0 0 0 2.73.73l.15-.08a2 2 0 0 1 2 0l.43.25a2 2 0 0 1 1 1.73V20a2 2 0 0 0 2 2h.44a2 2 0 0 0 2-2v-.18a2 2 0 0 1 1-1.73l.43-.25a2 2 0 0 1 2 0l.15.08a2 2 0 0 0 2.73-.73l.22-.39a2 2 0 0 0-.73-2.73l-.15-.08a2 2 0 0 1-1-1.74v-.5a2 2 0 0 1 1-1.74l.15-.09a2 2 0 0 0 .73-2.73l-.22-.38a2 2 0 0 0-2.73-.73l-.15.08a2 2 0 0 1-2 0l-.43-.25a2 2 0 0 1-1-1.73V4a2 2 0 0 0-2-2zM12 9a3 3 0 1 0 0 6 3 3 0 0 0 0-6",
};
export function Icon({ name, size = 16 }: { name: keyof typeof paths | string; size?: number }) {
  return (
    <svg aria-hidden="true" width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
      <path d={paths[name] ?? ""} />
    </svg>
  );
}

// ---------- brand ----------
// Two halves of a rounded square with a diagonal gap between them: the
// passage traffic goes through.
export function BrandMark({ size = 28 }: { size?: number }) {
  // Each copy needs its own gradient id: a hidden copy's gradient would
  // leave the others unpainted.
  const g = "pfy-mark-" + useId().replace(/:/g, "");
  return (
    <svg className="brand-mark" aria-hidden="true" width={size} height={size} viewBox="0 0 64 64">
      <defs>
        <linearGradient id={g} x1="0" y1="0" x2="1" y2="1">
          <stop offset="0" stopColor="#c3d0ff" />
          <stop offset="1" stopColor="#7d97ff" />
        </linearGradient>
      </defs>
      <rect width="64" height="64" rx="15" fill="#16181f" />
      <path d="M24 12h22L12 46V24a12 12 0 0 1 12-12z" fill={`url(#${g})`} />
      <path d="M40 52H18l34-34v22a12 12 0 0 1-12 12z" fill="#e6e7ea" />
    </svg>
  );
}

// ---------- time ----------
export function ago(iso?: string): string {
  if (!iso) return "";
  const s = Math.max(0, (Date.now() - new Date(iso).getTime()) / 1000);
  if (s < 10) return "just now";
  if (s < 60) return `${Math.floor(s)}s ago`;
  if (s < 3600) return `${Math.floor(s / 60)} min ago`;
  if (s < 86400) return `${Math.floor(s / 3600)} h ago`;
  return `${Math.floor(s / 86400)} d ago`;
}
export function duration(a?: string, b?: string): string {
  if (!a) return "";
  const ms = (b ? new Date(b).getTime() : Date.now()) - new Date(a).getTime();
  const s = Math.round(ms / 1000);
  return s < 60 ? `${s}s` : `${Math.floor(s / 60)}m ${s % 60}s`;
}
// Re-render every few seconds so "12s ago" stays true.
// useDomainHref builds a working link to a routed domain: it adds the proxy's
// port when Passify does not own 80/443 (as on a dev machine).
export function useDomainHref() {
  const servers = useQuery({ queryKey: ["servers"], queryFn: api.servers, staleTime: 60_000 });
  const srv = servers.data?.[0];
  return (host: string, path = "", https = true) => {
    const port = https ? srv?.httpsPort ?? 443 : srv?.httpPort ?? 80;
    const std = https ? 443 : 80;
    return `${https ? "https" : "http"}://${host}${port === std ? "" : ":" + port}${path === "/" ? "" : path}`;
  };
}

// Only *.localhost resolves without DNS; anything else needs a record
// pointing at the server before its link can work.
export const isLocalHost = (host: string) => host === "localhost" || host.endsWith(".localhost");

export function useTick(ms = 5000) {
  const [, set] = useState(0);
  useEffect(() => {
    const t = setInterval(() => set((n) => n + 1), ms);
    return () => clearInterval(t);
  }, [ms]);
}

// ---------- toasts ----------
type Toast = { id: number; title: string; body?: string; bad?: boolean };
const ToastCtx = createContext<(t: Omit<Toast, "id">) => void>(() => {});
export const useToast = () => useContext(ToastCtx);

export function ToastProvider({ children }: { children: ReactNode }) {
  const [items, setItems] = useState<Toast[]>([]);
  const n = useRef(0);
  const push = useCallback((t: Omit<Toast, "id">) => {
    const id = ++n.current;
    setItems((xs) => [...xs, { ...t, id }]);
    setTimeout(() => setItems((xs) => xs.filter((x) => x.id !== id)), 6000);
  }, []);
  return (
    <ToastCtx.Provider value={push}>
      {children}
      <div className="toast-stack" role="status" aria-live="polite">
        {items.map((t) => (
          <div key={t.id} className={"toast" + (t.bad ? " bad" : "")}>
            <b>{t.title}</b>
            {t.body}
          </div>
        ))}
      </div>
    </ToastCtx.Provider>
  );
}

// The API writes messages and hints in lower case so they read well inside
// CLI and agent output; the panel shows them as sentences.
const sentence = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

export function describeError(e: unknown): { title: string; body?: string } {
  if (e instanceof ApiError) return { title: sentence(e.message), body: e.hint ? sentence(e.hint) : undefined };
  return { title: sentence(e instanceof Error ? e.message : String(e)) };
}

// isStale: someone else saved the same thing since it was read.
export const isStale = (e: unknown) => e instanceof ApiError && e.code === "stale_revision";

// ---------- status ----------
export function statusOf(s: Service): { label: string; tone: "ok" | "warn" | "bad" | "info" | "idle" } {
  if (s.activeOperationId) return { label: "Working", tone: "info" };
  switch (s.status.state) {
    case "running":
      if (s.desired === "stopped") return { label: "Running", tone: "warn" };
      return { label: s.status.health === "unhealthy" ? "Unhealthy" : "Running", tone: s.status.health === "unhealthy" ? "bad" : "ok" };
    case "stopped":
      return { label: "Stopped", tone: "idle" };
    case "restarting":
      return { label: "Crash-looping", tone: "bad" };
    case "partial":
      return { label: `${s.status.running}/${s.status.total} running`, tone: "warn" };
    case "new":
      return { label: "Not deployed", tone: "idle" };
    case "unreachable":
      return { label: "Server unreachable", tone: "bad" };
    default:
      return { label: "Missing", tone: "bad" };
  }
}
const toneColor = { ok: "var(--ok)", warn: "var(--warn)", bad: "var(--bad)", info: "var(--accent)", idle: "var(--faint)" };

export function StatusDot({ s }: { s: Service }) {
  const st = statusOf(s);
  return (
    <span className="status">
      <span className="dot" style={{ background: toneColor[st.tone] }} />
      {st.label}
    </span>
  );
}
export function StatusPill({ s }: { s: Service }) {
  const st = statusOf(s);
  return (
    <span className={"pill " + st.tone}>
      <span className="dot" style={{ background: "currentColor", width: 6, height: 6 }} />
      {st.label}
    </span>
  );
}
export function OpState({ op }: { op: Operation }) {
  const map = { running: ["info", "Running"], queued: ["idle", "Queued"], succeeded: ["ok", "Succeeded"], failed: ["bad", op.error === "cancelled" ? "Cancelled" : "Failed"] } as const;
  const [tone, label] = map[op.state];
  return (
    <span style={{ fontSize: 12, color: toneColor[tone] }}>
      {label}
      {op.state !== "running" && op.finishedAt ? ` · ${duration(op.startedAt, op.finishedAt)}` : ""}
    </span>
  );
}

export const ENGINE: Record<string, string> = { postgres: "Postgres", mysql: "MySQL", mariadb: "MariaDB", mongo: "MongoDB", redis: "Redis" };
export const ENGINE_PORT: Record<string, number> = { postgres: 5432, mysql: 3306, mariadb: 3306, mongo: 27017, redis: 6379 };
const ENGINE_BADGE: Record<string, string> = { postgres: "PG", mysql: "MY", mariadb: "MDB", mongo: "MG", redis: "RDS" };

export function kindBadge(s: Pick<Service, "kind"> & { spec?: Service["spec"] }) {
  if (s.kind === "database") return ENGINE_BADGE[s.spec?.database?.engine ?? "postgres"] ?? "DB";
  if (s.kind === "bucket") return "S3";
  if (s.kind === "app" && s.spec && !(s.spec.domains ?? []).length) return "WRK";
  return s.kind === "compose" ? "YML" : s.kind === "static" ? "WEB" : "APP";
}
export function sourceLine(s: Service): string {
  const sp = s.spec;
  if (!sp) return s.kind === "database" ? "Database" : s.kind === "compose" ? "Compose" : s.kind === "static" ? "Static site" : s.kind === "bucket" ? "Bucket" : "App";
  if (sp.kind === "bucket") return sp.bucket?.shared ? "S3 bucket · shared" : `S3 bucket · ${sp.bucket?.name ?? s.name}`;
  if (sp.kind === "database" && sp.database?.shared) return `${ENGINE.postgres} ${sp.database.version.replace(/-alpine$/, "")} · shared`;
  if (sp.kind === "database") return `${ENGINE[sp.database?.engine ?? "postgres"]} ${sp.database?.version}`;
  if (sp.kind === "compose") return sp.compose?.inline ? "Compose · inline file" : `Compose · ${repoName(sp.git?.repo)} · ${sp.compose?.path}`;
  const how = sp.build?.builder === "railpack" ? "Railpack" : sp.build?.builder === "dockerfile" ? "Dockerfile" : "Git";
  const from = (g: { repo: string; branch: string }) => g.repo.startsWith("upload:") ? `uploaded folder ${g.repo.slice(7, 14)}` : `${repoName(g.repo)}@${g.branch}`;
  if (sp.kind === "static" && sp.build?.builder === "none" && sp.git?.repo.startsWith("upload:"))
    return sp.git.repo === "upload:waiting" ? "Dropped files · waiting for a folder" : `Dropped files · ${sp.git.repo.slice(7, 14)}`;
  if (sp.kind === "static") return `Static site · ${sp.git ? from(sp.git) : ""}`;
  const worker = (sp.domains ?? []).length ? "" : "Worker · ";
  if (sp.git) return `${worker}${how === "Git" && sp.git.repo.startsWith("upload:") ? "Folder" : how} · ${from(sp.git)}`;
  return `${worker}Image · ${sp.image}`;
}
export function repoName(r?: string) {
  if (!r) return "";
  return r.replace(/^https:\/\/github\.com\//, "").replace(/\.git$/, "").split(/[\\/]/).slice(-2).join("/");
}
export function opTitle(op: Operation): string {
  if (op.kind.startsWith("job:")) return `Cron job ${op.kind.slice(4)}`;
  const verb = op.kind.charAt(0).toUpperCase() + op.kind.slice(1);
  return op.revision && op.kind === "deploy" ? `${verb} r${op.revision}` : verb;
}

// ---------- operation pieces ----------
export function useOperation(id?: string) {
  return useQuery({ queryKey: ["op", id], queryFn: () => api.operation(id!), enabled: !!id });
}

export function progress(op?: Operation): string {
  if (!op) return "";
  const i = op.steps.findIndex((s) => s.state === "running");
  return i >= 0 ? `${i + 1}/${op.steps.length}` : "";
}

const stepLook: Record<Step["state"], { mark: string; bg: string; fg: string; text: string }> = {
  done: { mark: "✓", bg: "var(--ok-bg)", fg: "var(--ok)", text: "var(--text)" },
  running: { mark: "•", bg: "var(--accent-bg)", fg: "var(--accent)", text: "var(--text)" },
  failed: { mark: "✕", bg: "var(--bad-bg)", fg: "var(--bad)", text: "var(--text)" },
  pending: { mark: "", bg: "var(--surface-3)", fg: "var(--muted)", text: "var(--faint)" },
  skipped: { mark: "–", bg: "var(--surface-3)", fg: "var(--muted)", text: "var(--faint)" },
};

// Steps lays an operation's steps out left to right, joined by a line that
// fills in as they finish; on a phone it falls back to a list.
export function Steps({ op }: { op: Operation }) {
  useTick(1000);
  return (
    <ol className="op-steps">
      {op.steps.map((st, i) => {
        const l = stepLook[st.state];
        return (
          <li key={i} className={`st-${st.state}`} style={{ color: l.text }}>
            <span className="step-mark" style={{ background: l.bg, color: l.fg }}>
              {st.state === "running" ? <span className="spinner" style={{ width: 10, height: 10 }} /> : l.mark}
            </span>
            <span className="step-name">{st.name}</span>
            <span className="step-time mono faint">
              {st.startedAt && st.state !== "pending" ? duration(st.startedAt, st.finishedAt) : "\u00a0"}
            </span>
          </li>
        );
      })}
    </ol>
  );
}

// OpProgress is the one-line form of an operation: the step running now (or the
// step it failed on, or the last one done) with a thin bar for how far it got.
export function OpProgress({ op }: { op: Operation }) {
  useTick(1000);
  const [p, e, s] = op.target.split(".");
  const n = op.steps.length;
  const done = op.steps.filter((st) => st.state === "done" || st.state === "skipped").length;
  const idx = (() => {
    const at = op.steps.findIndex((st) => st.state === "running" || st.state === "failed");
    if (at >= 0) return at;
    for (let i = n - 1; i >= 0; i--) if (op.steps[i].state === "done") return i;
    return -1;
  })();
  const cur = idx >= 0 ? op.steps[idx] : undefined;
  const look = cur ? stepLook[cur.state] : stepLook.pending;
  const to = s ? `/p/${p}/${e}/${s}/deployments?op=${op.id}` : "#";
  const tone = op.state === "failed" ? "var(--bad)" : op.state === "succeeded" ? "var(--ok)" : "var(--accent)";
  return (
    <Link to={to} className="op-progress">
      <div className="top">
        <span style={{ fontWeight: 500, minWidth: 0, overflow: "hidden", textOverflow: "ellipsis" }}>
          {s && <span className="muted">{s} · </span>}{opTitle(op)}
        </span>
        <span className="mono faint" style={{ fontSize: 11 }}>{duration(op.startedAt, op.finishedAt)}</span>
      </div>
      <div className="step-now">
        <span className="step-mark" style={{ background: look.bg, color: look.fg }}>
          {cur?.state === "running" ? <span className="spinner" style={{ width: 10, height: 10 }} /> : look.mark}
        </span>
        <span>{op.state === "queued" ? "Queued" : cur?.name ?? "Starting"}</span>
        {n > 0 && <span className="faint" style={{ marginLeft: "auto", fontSize: 12 }}>{Math.min(idx + 1, n) || 0} of {n}</span>}
      </div>
      <div className="op-bar"><span style={{ width: `${n ? (done / n) * 100 : 0}%`, background: tone }} /></div>
    </Link>
  );
}

// useReadOnly says whether this sign-in can only look (role viewer). The
// server refuses every change anyway; the panel hides the buttons for them.
export function useReadOnly() {
  const s = useQuery({ queryKey: ["session"], queryFn: api.session, staleTime: 60_000 }).data;
  return s?.role === "viewer";
}

// useWho shows the signed-in person as "you" in lists of who did what.
export function useWho() {
  const s = useQuery({ queryKey: ["session"], queryFn: api.session, staleTime: 60_000 }).data;
  return (actor: string) => (s?.user && actor === s.user ? "you" : actor);
}

export function OpCard({ op, title }: { op: Operation; title?: string }) {
  const who = useWho();
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div className="card-title" title={op.id}>{title ?? opTitle(op)}</div>
      </div>
      <Steps op={op} />
      {op.error && (
        <div className="error-box">
          <b>Failed:</b> {op.error}
        </div>
      )}
      <div className="faint" style={{ fontSize: 12 }}>
        {who(op.actor)} · {ago(op.createdAt)}
      </div>
    </div>
  );
}

export function OpRow({ op, showTarget }: { op: Operation; showTarget?: boolean }) {
  const [p, e, s] = op.target.split(".");
  const to = s ? `/p/${p}/${e}/${s}/deployments?op=${op.id}` : "#";
  const who = useWho();
  return (
    <Link to={to} className="op-row">
      <div className="top">
        <span style={{ fontWeight: 500 }}>
          {showTarget && s ? <span className="muted">{s} · </span> : null}
          {opTitle(op)}
        </span>
        <OpState op={op} />
      </div>
      <div className="meta">
        {who(op.actor)} · {ago(op.createdAt)}
      </div>
    </Link>
  );
}

const LOG_TAIL = 1500;

const LogRow = memo(function LogRow({ l }: { l: LogLine }) {
  const cls = l.line.startsWith("▸") ? "step" : l.line.startsWith("✗") ? "err" : l.line.startsWith("✓") ? "ok" : "";
  return (
    <div className={cls}>
      <span className="ts">{l.ts.slice(11, 19)} </span>
      {l.line}
    </div>
  );
});

export function LogView({ opId, live }: { opId: string; live?: boolean }) {
  const lines = useOpLogs(opId);
  const box = useRef<HTMLDivElement>(null);
  const stick = useRef(true);
  // A long build logs tens of thousands of lines; draw the end of it first.
  const [all, setAll] = useState(false);
  const hidden = all ? 0 : Math.max(0, lines.length - LOG_TAIL);
  useEffect(() => {
    const el = box.current;
    if (el && stick.current) el.scrollTop = el.scrollHeight;
  }, [lines.length]);
  return (
    <div className="terminal">
      <div className="terminal-head">
        <span>{live ? <><span style={{ color: "var(--ok)" }}>●</span> Streaming</> : "Log"} · <span className="mono">{opId}</span></span>
        <span className="mono">{lines.length} lines</span>
      </div>
      <div
        className="terminal-body"
        ref={box}
        onScroll={(e) => {
          const el = e.currentTarget;
          stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 40;
        }}
      >
        {lines.length === 0 && <span className="faint">Waiting for output…</span>}
        {hidden > 0 && <button type="button" className="linkish" onClick={() => { stick.current = false; setAll(true); }}>Show {hidden.toLocaleString()} earlier lines</button>}
        {(hidden > 0 ? lines.slice(hidden) : lines).map((l) => <LogRow key={l.seq} l={l} />)}
      </div>
    </div>
  );
}

// ---------- action buttons ----------
// An action button is either ready, sending, or showing the operation it
// started. It cannot start a second operation while one is running.
export function ActionButton({
  label, busyLabel, kind, service, run, variant = "", onStarted, confirm,
}: {
  label: string;
  busyLabel: string;
  kind: string; // operation kind this button starts, to show progress on the right button
  service: Service;
  run: () => Promise<Operation>;
  variant?: string;
  onStarted?: (op: Operation) => void;
  confirm?: Omit<ConfirmOptions, "run">;
}) {
  const toast = useToast();
  const ask = useConfirm();
  const readOnly = useReadOnly();
  const [sending, setSending] = useState(false);
  const active = useOperation(service.activeOperationId).data;
  const mine = active && active.state === "running" && active.kind.startsWith(kind);
  const busy = sending || !!service.activeOperationId;

  const click = async () => {
    if (busy) return;
    if (confirm && !(await ask({ confirmLabel: label, ...confirm }))) return;
    setSending(true);
    try {
      const op = await run();
      onStarted?.(op);
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    } finally {
      setSending(false);
    }
  };

  if (readOnly && !mine) return null;
  if (sending || mine) {
    return (
      <button type="button" className={"btn busy"} disabled aria-busy="true">
        <span className="spinner" />
        {busyLabel}
        {mine && progress(active) ? ` · ${progress(active)}` : "…"}
      </button>
    );
  }
  return (
    <button type="button" className={"btn " + variant} disabled={busy} onClick={click} title={busy ? "Another operation is running" : undefined}>
      {label}
    </button>
  );
}

// ---------- menus and help ----------
// Menu is the "⋯" button: secondary actions live here instead of a row of
// equal buttons. Closes on outside click, Escape and after a choice.
// readSafe items only look (copy, open, download) and stay for read-only
// sign-ins; the rest are hidden for them.
export type MenuItem = { label: ReactNode; onSelect: () => void; danger?: boolean; disabled?: boolean; title?: string; readSafe?: boolean } | "sep";

export function Menu({ items: all, label = "More actions", align = "right" }: { items: MenuItem[]; label?: string; align?: "left" | "right" }) {
  const readOnly = useReadOnly();
  const items = readOnly ? all.filter((it) => it !== "sep" && it.readSafe) : all;
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    const click = (e: MouseEvent) => { if (!ref.current?.contains(e.target as Node)) setOpen(false); };
    const key = (e: KeyboardEvent) => e.key === "Escape" && setOpen(false);
    document.addEventListener("mousedown", click);
    window.addEventListener("keydown", key);
    return () => { document.removeEventListener("mousedown", click); window.removeEventListener("keydown", key); };
  }, [open]);
  if (!items.length) return null;
  return (
    <div className="menu-wrap" ref={ref}>
      <button type="button" className="btn icon-only" aria-haspopup="menu" aria-expanded={open} aria-label={label} title={label} onClick={() => setOpen((o) => !o)}>
        <Icon name="more" size={16} />
      </button>
      {open && (
        <div className={"menu-pop " + align} role="menu">
          {items.map((it, i) => it === "sep" ? <div key={i} className="menu-sep" role="separator" /> : (
            <button key={i} type="button" role="menuitem" className={"menu-item" + (it.danger ? " danger" : "")} disabled={it.disabled} title={it.title}
              onClick={() => { setOpen(false); it.onSelect(); }}>{it.label}</button>
          ))}
        </div>
      )}
    </div>
  );
}

// Help keeps longer explanations one click away: a small "?" that opens a
// note. Pages show one line of text; the why and how live here.
export function Help({ children, label = "More about this" }: { children: ReactNode; label?: string }) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLSpanElement>(null);
  useEffect(() => {
    if (!open) return;
    const click = (e: MouseEvent) => { if (!ref.current?.contains(e.target as Node)) setOpen(false); };
    const key = (e: KeyboardEvent) => e.key === "Escape" && setOpen(false);
    document.addEventListener("mousedown", click);
    window.addEventListener("keydown", key);
    return () => { document.removeEventListener("mousedown", click); window.removeEventListener("keydown", key); };
  }, [open]);
  return (
    <span className="help-wrap" ref={ref}>
      <button type="button" className="help-btn" aria-label={label} aria-expanded={open} title={label} onClick={() => setOpen((o) => !o)}>
        <Icon name="help" size={14} />
      </button>
      {open && <span className="help-pop" role="note">{children}</span>}
    </span>
  );
}

// useServiceAction runs a service operation from a menu item: the same
// confirm and error toast as ActionButton, without a button of its own.
export function useServiceAction() {
  const toast = useToast();
  const ask = useConfirm();
  return async (s: Service, o: { label: string; run: () => Promise<Operation>; confirm?: Omit<ConfirmOptions, "run">; onStarted?: (op: Operation) => void }) => {
    if (s.activeOperationId) return;
    if (o.confirm && !(await ask({ confirmLabel: o.label, ...o.confirm }))) return;
    try {
      const op = await o.run();
      o.onStarted?.(op);
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    }
  };
}

// BusyPill shows an operation that's running on a service, whatever started it.
export function BusyPill({ s }: { s: Service }) {
  const op = useOperation(s.activeOperationId).data;
  if (!op || op.state !== "running") return null;
  const p = progress(op);
  return <span className="pill info"><span className="spinner" style={{ width: 9, height: 9 }} /> {opTitle(op)}{p ? ` · ${p}` : "…"}</span>;
}

// ---------- confirm ----------
// useConfirm asks in an in-app modal instead of the browser's confirm().
// With run, the modal stays open with a spinner until the action is done
// and shows its error in place; it resolves true once the action succeeded.
export type ConfirmOptions = {
  title: string;
  body?: ReactNode;
  confirmLabel?: string;
  busyLabel?: string;
  danger?: boolean;
  run?: () => Promise<unknown>;
};
let asked = 0; // a question right after another is a dialog of its own
type Pending = ConfirmOptions & { id: number; resolve: (ok: boolean) => void };
const ConfirmCtx = createContext<(o: ConfirmOptions) => Promise<boolean>>(async () => false);
export const useConfirm = () => useContext(ConfirmCtx);

export function ConfirmProvider({ children }: { children: ReactNode }) {
  const [pending, setPending] = useState<Pending | null>(null);
  const ask = useCallback((o: ConfirmOptions) => new Promise<boolean>((resolve) => setPending({ ...o, id: ++asked, resolve })), []);
  return (
    <ConfirmCtx.Provider value={ask}>
      {children}
      {pending && <ConfirmDialog key={pending.id} p={pending} onDone={(ok) => { pending.resolve(ok); setPending(null); }} />}
    </ConfirmCtx.Provider>
  );
}

function ConfirmDialog({ p, onDone }: { p: Pending; onDone: (ok: boolean) => void }) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<{ title: string; body?: string } | null>(null);
  const ok = useRef<HTMLButtonElement>(null);
  useEffect(() => ok.current?.focus(), []);
  const cancel = useCallback(() => { if (!busy) onDone(false); }, [busy, onDone]);
  const go = async () => {
    if (busy) return;
    if (!p.run) return onDone(true);
    setBusy(true);
    setErr(null);
    try {
      await p.run();
      onDone(true);
    } catch (e) {
      setErr(describeError(e));
      setBusy(false);
    }
  };
  return (
    <Dialog title={p.title} onClose={cancel} size="sm" footer={
      <>
        <button type="button" className="btn" onClick={cancel} disabled={busy}>Cancel</button>
        <button type="button" ref={ok} className={"btn " + (p.danger ? "danger-solid" : "primary")} onClick={go} disabled={busy}>
          {busy ? <><span className="spinner" /> {p.busyLabel ?? "Working"}…</> : p.confirmLabel ?? "Continue"}
        </button>
      </>
    }>
      {p.body && <div className="confirm-body">{p.body}</div>}
      {err && <div className="error-box"><b>{err.title}</b>{err.body && <div>{err.body}</div>}</div>}
    </Dialog>
  );
}

// ---------- dialog ----------
// Open dialogs and sheets, the topmost last: keys go to that one only.
const modals: object[] = [];
const FOCUSABLE = "a[href], button, input, select, textarea, summary, [tabindex]";
const TYPED = "textarea, input:not([type=checkbox], [type=radio], [type=file], [type=search])";

// useModal keeps the keyboard inside a dialog while it is open and gives the
// focus back afterwards. Escape and a click beside it close it, but ask
// first once something was typed.
function useModal(onClose: () => void) {
  const box = useRef<HTMLDivElement>(null);
  const typed = useRef(false);
  const ask = useConfirm();
  const [opener] = useState(() => document.activeElement);
  const dismiss = () => {
    if (!typed.current) return onClose();
    void ask({ title: "Close this window?", body: "What you typed in it is lost unless you saved it.", confirmLabel: "Close", danger: true }).then((ok) => ok && onClose());
  };
  const latest = useRef(dismiss);
  latest.current = dismiss;
  useEffect(() => {
    const me = {};
    modals.push(me);
    const el = box.current!;
    if (!el.contains(document.activeElement)) el.focus({ preventScroll: true });
    const onKey = (e: KeyboardEvent) => {
      // A field that used a key itself (closing a list) marks it handled.
      if (modals.at(-1) !== me || e.defaultPrevented) return;
      if (e.key === "Escape") return latest.current();
      if (e.key !== "Tab") return;
      const all = [...el.querySelectorAll<HTMLElement>(FOCUSABLE)].filter((x) => x.tabIndex >= 0 && !x.matches(":disabled") && x.getClientRects().length > 0);
      const at = document.activeElement, first = all[0], last = all.at(-1);
      const out = !el.contains(at) || at === el;
      const to = e.shiftKey ? (out || at === first ? last : null) : !el.contains(at) || at === last ? first : null;
      if (to || !all.length) e.preventDefault();
      to?.focus();
    };
    window.addEventListener("keydown", onKey);
    return () => {
      window.removeEventListener("keydown", onKey);
      modals.splice(modals.indexOf(me), 1);
      // Not when something else has taken the focus since.
      const at = document.activeElement;
      if (opener instanceof HTMLElement && (!at || at === document.body || el.contains(at))) opener.focus({ preventScroll: true });
    };
  }, [opener]);
  return {
    box,
    overlay: {
      onInput: (e: React.FormEvent) => { if ((e.target as Element).matches(TYPED)) typed.current = true; },
      onMouseDown: (e: React.MouseEvent) => { if (e.target === e.currentTarget) dismiss(); },
    },
  };
}

export function Dialog({ title, onClose, children, footer, size }: { title: string; onClose: () => void; children: ReactNode; footer: ReactNode; size?: "sm" }) {
  const { box, overlay } = useModal(onClose);
  return (
    <div className="overlay" {...overlay}>
      <div ref={box} tabIndex={-1} className={"dialog" + (size ? " " + size : "")} role="dialog" aria-modal="true" aria-label={title}>
        <div className="dialog-head">
          <h2>{title}</h2>
          <button type="button" className="btn sm" onClick={onClose} aria-label="Close">
            <Icon name="close" />
          </button>
        </div>
        <div className="dialog-body">{children}</div>
        <div className="dialog-foot">{footer}</div>
      </div>
    </div>
  );
}

// ---------- side sheet ----------
// A secondary surface that slides in from the right (full screen on phones),
// for details that should not crowd the page they open from.
export function Sheet({ title, onClose, children, footer, wide }: { title: ReactNode; onClose: () => void; children: ReactNode; footer?: ReactNode; wide?: boolean }) {
  const { box, overlay } = useModal(onClose);
  useEffect(() => {
    const prev = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    return () => { document.body.style.overflow = prev; };
  }, []);
  return (
    <div className="sheet-overlay" {...overlay}>
      <aside ref={box} tabIndex={-1} className={"sheet" + (wide ? " wide" : "")} role="dialog" aria-modal="true" aria-label={typeof title === "string" ? title : undefined}>
        <div className="sheet-head">
          <h2>{title}</h2>
          <button type="button" className="icon-btn" onClick={onClose} aria-label="Close"><Icon name="close" /></button>
        </div>
        <div className="sheet-body">{children}</div>
        {footer && <div className="sheet-foot">{footer}</div>}
      </aside>
    </div>
  );
}

// useActiveInView scrolls a strip of tabs so that the open one shows; on a
// phone it may start outside the screen. Only the strip moves, not the page.
export function useActiveInView(active: string) {
  const ref = useRef<HTMLElement>(null);
  useEffect(() => {
    const strip = ref.current, on = strip?.querySelector<HTMLElement>(".active");
    if (!strip || !on || strip.scrollWidth <= strip.clientWidth) return;
    const s = strip.getBoundingClientRect(), a = on.getBoundingClientRect();
    if (a.left < s.left || a.right > s.right) strip.scrollLeft += a.left - s.left - (s.width - a.width) / 2;
  }, [active]);
  return ref;
}

// ---------- section nav ----------
// A secondary sidebar for pages with several sections (Settings). On phones
// it turns into a horizontal strip above the content.
export function SectionLayout({ sections, active, onSelect, children }: {
  sections: { id: string; label: string; icon?: string; to?: string }[];
  active: string;
  onSelect?: (id: string) => void;
  children: ReactNode;
}) {
  // Some sections only show once more has loaded: look again then.
  const strip = useActiveInView(`${active}/${sections.length}`);
  return (
    <div className="section-layout">
      <nav ref={strip} className="section-nav" aria-label="Sections">
        {sections.map((s) => s.to ? (
          <Link key={s.id} to={s.to} className={"section-item" + (s.id === active ? " active" : "")} aria-current={s.id === active ? "page" : undefined}>
            {s.icon && <Icon name={s.icon} />}<span>{s.label}</span>
          </Link>
        ) : (
          <button key={s.id} type="button" className={"section-item" + (s.id === active ? " active" : "")} aria-current={s.id === active ? "page" : undefined} onClick={() => onSelect?.(s.id)}>
            {s.icon && <Icon name={s.icon} />}<span>{s.label}</span>
          </button>
        ))}
      </nav>
      <div className="section-body">{children}</div>
    </div>
  );
}

// ---------- stacked tables ----------
// On phones a table row becomes a card, with each cell labelled by its column
// header. Labels are copied from <th> onto <td data-label> here so that no
// table has to repeat them.
export function useTableLabels(root: RefObject<HTMLElement | null>) {
  useEffect(() => {
    const el = root.current;
    if (!el) return;
    let queued = false;
    const label = () => {
      queued = false;
      el.querySelectorAll<HTMLTableElement>("table.t").forEach((t) => {
        const heads = Array.from(t.tHead?.rows[0]?.cells ?? []).map((th) => th.textContent?.trim() ?? "");
        if (!heads.length) return;
        t.classList.add("stackable");
        Array.from(t.tBodies).forEach((b) => Array.from(b.rows).forEach((r) => {
          let col = 0;
          Array.from(r.cells).forEach((c) => {
            const h = heads[col] ?? "";
            if (c.getAttribute("data-label") !== h) c.setAttribute("data-label", h);
            col += c.colSpan || 1;
          });
        }));
      });
    };
    const mo = new MutationObserver(() => { if (!queued) { queued = true; requestAnimationFrame(label); } });
    mo.observe(el, { childList: true, subtree: true });
    label();
    return () => mo.disconnect();
  }, [root]);
}

export function Empty({ title, children, action }: { title: string; children?: ReactNode; action?: ReactNode }) {
  return (
    <div className="empty">
      <h2>{title}</h2>
      {children && <div style={{ maxWidth: 460 }}>{children}</div>}
      {action}
    </div>
  );
}

export function Crumbs({ items }: { items: { label: string; to?: string }[] }) {
  return (
    <nav aria-label="Breadcrumb" className="crumbs">
      {items.map((it, i) => (
        <span key={i} style={{ display: "contents" }}>
          {i > 0 && <span className="sep" aria-hidden="true">/</span>}
          {it.to ? <Link to={it.to}>{it.label}</Link> : <span className="here" aria-current="page">{it.label}</span>}
        </span>
      ))}
    </nav>
  );
}
