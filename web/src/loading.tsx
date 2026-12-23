// What a view shows while its data isn't there: a skeleton at once, an error
// with a retry when the call failed, and one bar for the whole page when the
// server is slow or a refresh fails. A page is never blank, and data that did
// load stays on screen.
import { useEffect, useRef, useState, type CSSProperties, type ReactNode } from "react";
import { useQueryClient, type Query } from "@tanstack/react-query";
import { ApiError } from "./api";
import type { Connection } from "./live";
import { ago, describeError } from "./ui";

// ---------- skeletons ----------
export function Skel({ w = "100%", h = 12, style }: { w?: number | string; h?: number; style?: CSSProperties }) {
  return <span className="skel" style={{ width: w, height: h, ...style }} />;
}

// Loading wraps skeletons for screen readers: they hear "Loading", once.
function Loading({ children, className }: { children: ReactNode; className?: string }) {
  return (
    <div className={"loading" + (className ? " " + className : "")} role="status" aria-busy="true">
      <span className="sr-only">Loading</span>
      {children}
    </div>
  );
}

const widths = ["42%", "58%", "35%", "50%", "46%", "62%"];

export function SkelRows({ rows = 4 }: { rows?: number }) {
  return (
    <Loading className="card skel-rows">
      {Array.from({ length: rows }, (_, i) => (
        <div key={i} className="skel-row">
          <Skel w={32} h={32} style={{ flex: "none" }} />
          <span className="skel-lines"><Skel w={widths[i % widths.length]} /><Skel w="24%" h={9} /></span>
          <Skel w={72} style={{ flex: "none" }} />
        </div>
      ))}
    </Loading>
  );
}

export function SkelCard({ lines = 3 }: { lines?: number }) {
  return (
    <Loading className="card card-pad">
      <Skel w={150} h={14} />
      {Array.from({ length: lines }, (_, i) => <Skel key={i} w={i % 2 ? "55%" : "80%"} />)}
    </Loading>
  );
}

export function SkelCards({ n = 6 }: { n?: number }) {
  return (
    <Loading className="grid-cards">
      {Array.from({ length: n }, (_, i) => (
        <div key={i} className="card project-card"><Skel w="55%" h={16} /><Skel w="75%" /><Skel w="40%" h={18} /></div>
      ))}
    </Loading>
  );
}

// SkelPage stands in for a whole page: its tabs, if it has them, and content.
export function SkelPage({ tabs = 0, children }: { tabs?: number; children?: ReactNode }) {
  return (
    <>
      {tabs > 0 && <div className="tabs skel-tabs" aria-hidden="true">{Array.from({ length: tabs }, (_, i) => <Skel key={i} w={68} />)}</div>}
      {children ?? <SkelRows />}
    </>
  );
}

// ---------- one query ----------
export type Waitable = { error: unknown; isFetching: boolean; refetch: () => unknown };

// Errors a view already shows, so the bar below doesn't repeat them.
const shown = new WeakSet<object>();

// Waiting is what to render when a query has no data: its skeleton, or why
// the call failed and a way to try again.
//   if (!q.data) return <Waiting q={q} />;
export function Waiting({ q, skel, what }: { q: Waitable; skel?: ReactNode; what?: string }) {
  // Trying again clears the query's error: keep showing it until there is an
  // answer, so the page doesn't jump between the error and the skeleton.
  const last = useRef<unknown>(null);
  if (q.error) last.current = q.error;
  const error = q.error ?? last.current;
  if (!error) return <>{skel ?? <SkelCard />}</>;
  if (typeof error === "object") shown.add(error);
  const e = describeError(error);
  return (
    <div className="error-box load-error" role="alert">
      <div>
        {what && <b>Couldn't load {what}. </b>}
        {e.title}{e.body && <div>{e.body}</div>}
      </div>
      <button type="button" className="btn sm ro-keep" disabled={q.isFetching} onClick={() => void q.refetch()}>
        {q.isFetching ? <><span className="spinner" /> Trying…</> : "Try again"}
      </button>
    </div>
  );
}

export const isGone = (e: unknown) => e instanceof ApiError && e.status === 404;

// ---------- the whole page ----------
const SLOW_MS = 4000;
// Asked again after 15 seconds, then half a minute, a minute, two.
const RETRY_MS = [15_000, 30_000, 60_000, 120_000];

type Health = { kind: "ok" } | { kind: "slow" } | { kind: "stale"; since: number; why: string } | { kind: "failed"; why: string };

// worth says whether a failed query may succeed if asked again: the server
// didn't answer or broke, rather than refused.
const worth = (e: unknown) => !(e instanceof ApiError) || e.status === 0 || e.status >= 500;

// Queries on screen; the ones marked quiet only decorate the page.
const visible = (q: Query) => q.isActive() && !q.meta?.quiet;

// HealthBar says when what's on screen is late, old or incomplete, and keeps
// asking again until it isn't. Views don't have to handle a failed refresh.
export function HealthBar({ conn }: { conn: Connection }) {
  const qc = useQueryClient();
  const [health, setHealth] = useState<Health>({ kind: "ok" });
  useEffect(() => {
    const started = new Map<string, number>();
    let lastRetry = Date.now(), tries = 0;
    const check = () => {
      const now = Date.now();
      const qs = qc.getQueryCache().getAll().filter(visible);
      const waiting = new Set<string>();
      let next: Health = { kind: "ok" };
      for (const q of qs) {
        if (q.state.data !== undefined || q.state.fetchStatus === "idle") continue;
        waiting.add(q.queryHash);
        if (!started.has(q.queryHash)) started.set(q.queryHash, now);
        if (now - started.get(q.queryHash)! >= SLOW_MS) next = { kind: "slow" };
      }
      for (const k of started.keys()) if (!waiting.has(k)) started.delete(k);

      const failed = qs.filter((q) => q.state.status === "error" && worth(q.state.error));
      const stale = failed.filter((q) => q.state.data !== undefined);
      const missing = failed.filter((q) => q.state.data === undefined && !shown.has(q.state.error as object));
      if (missing.length) next = { kind: "failed", why: describeError(missing[0].state.error).title };
      else if (stale.length) {
        const oldest = stale.reduce((a, b) => (a.state.dataUpdatedAt < b.state.dataUpdatedAt ? a : b));
        next = { kind: "stale", since: oldest.state.dataUpdatedAt, why: describeError(oldest.state.error).title };
      }
      setHealth((h) => (JSON.stringify(h) === JSON.stringify(next) ? h : next));

      if (!failed.length && !qs.some((q) => q.state.fetchStatus === "fetching")) tries = 0;
      if (failed.length && now - lastRetry >= RETRY_MS[Math.min(tries, RETRY_MS.length - 1)] && !document.hidden) {
        lastRetry = now;
        tries++;
        for (const q of failed) if (q.state.fetchStatus === "idle") void qc.refetchQueries({ queryKey: q.queryKey, exact: true });
      }
    };
    const t = setInterval(check, 1000);
    return () => clearInterval(t);
  }, [qc]);

  if (health.kind === "ok") return null;
  const again = () => void qc.refetchQueries({ type: "active", predicate: (q) => q.state.status === "error" });
  const text = health.kind === "slow" ? "Passify is taking longer than usual to answer."
    : conn === "offline" ? "Can't reach Passify. Trying again by itself."
    : health.kind === "stale" ? `Couldn't refresh this page. Showing what loaded ${ago(new Date(health.since).toISOString())}.`
    : "Part of this page couldn't be loaded.";
  return (
    <div className={"health-bar " + health.kind} role="status">
      {health.kind === "slow" ? <span className="spinner" /> : <span className="dot" style={{ background: "currentColor" }} />}
      <span className="health-text" title={"why" in health ? health.why : undefined}>{text}{"why" in health && conn !== "offline" && <span className="health-why"> {health.why}</span>}</span>
      {health.kind !== "slow" && <button type="button" className="btn sm ro-keep" onClick={again}>Try again</button>}
    </div>
  );
}
