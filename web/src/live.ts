// One event stream for the whole panel. Operation updates refresh the
// queries they affect; log lines go to a small in-memory store that the
// log views read from, merged with what was logged before they opened.
import { useCallback, useEffect, useState, useSyncExternalStore } from "react";
import { useQueryClient, type QueryClient, type QueryKey } from "@tanstack/react-query";
import { api, type LogLine, type Operation } from "./api";

type Listener = () => void;
// Only operations on screen keep their lines: a view loads what was logged
// before it opened, so nothing has to be collected for the others.
const lines = new Map<string, LogLine[]>();
const listeners = new Map<string, Set<Listener>>();

function merge(opId: string, incoming: LogLine[]) {
  const watching = listeners.get(opId);
  if (!watching?.size || !incoming.length) return;
  const cur = lines.get(opId) ?? [];
  const last = cur.length ? cur[cur.length - 1].seq : -1;
  let next: LogLine[];
  if (incoming.every((l, i) => l.seq > (i ? incoming[i - 1].seq : last))) {
    next = [...cur, ...incoming];
  } else {
    const bySeq = new Map(cur.map((l) => [l.seq, l]));
    for (const l of incoming) bySeq.set(l.seq, l);
    if (bySeq.size === cur.length) return;
    next = [...bySeq.values()].sort((a, b) => a.seq - b.seq);
  }
  lines.set(opId, next);
  watching.forEach((l) => l());
}

// A busy build logs hundreds of lines a second; draw them a few times a second.
const waiting = new Map<string, LogLine[]>();
let drawing: ReturnType<typeof setTimeout> | undefined;
function addLine(opId: string, line: LogLine) {
  if (!listeners.get(opId)?.size) return;
  const w = waiting.get(opId);
  if (w) w.push(line);
  else waiting.set(opId, [line]);
  drawing ??= setTimeout(() => {
    drawing = undefined;
    for (const [id, ls] of waiting) merge(id, ls);
    waiting.clear();
  }, 100);
}

export function useOpLogs(opId: string | undefined): LogLine[] {
  const subscribe = useCallback((cb: Listener) => {
    if (!opId) return () => {};
    const set = listeners.get(opId) ?? new Set();
    set.add(cb);
    listeners.set(opId, set);
    return () => {
      set.delete(cb);
      if (!set.size && listeners.get(opId) === set) {
        listeners.delete(opId);
        lines.delete(opId);
      }
    };
  }, [opId]);
  const out = useSyncExternalStore(subscribe, () => (opId ? lines.get(opId) ?? EMPTY : EMPTY));
  useEffect(() => {
    if (!opId) return;
    let alive = true;
    api.operationLogs(opId).then((ls) => alive && merge(opId, ls)).catch(() => {});
    return () => {
      alive = false;
    };
  }, [opId]);
  return out;
}
const EMPTY: LogLine[] = [];

// refresh asks again for what an event may have changed. Events come in
// bursts (every step of every deploy), so they are answered together, and a
// request already on its way is left to finish: restarting it each time would
// keep a slow server from ever answering. What it brings may predate the
// event, so that one request, and only it, is made once more afterwards.
const due = new Map<string, QueryKey>();
const again = new Set<string>();
let flushing: ReturnType<typeof setTimeout> | undefined;
export function refresh(qc: QueryClient, keys: QueryKey[]) {
  for (const k of keys) due.set(JSON.stringify(k), k);
  flushing ??= setTimeout(() => {
    flushing = undefined;
    const now = [...due.values()];
    due.clear();
    for (const queryKey of now) {
      for (const q of qc.getQueryCache().findAll({ queryKey, type: "active", fetchStatus: "fetching" })) {
        if (again.has(q.queryHash)) continue;
        again.add(q.queryHash);
        const settled = () => setTimeout(() => {
          again.delete(q.queryHash);
          void qc.invalidateQueries({ queryKey: q.queryKey, exact: true }, { cancelRefetch: false });
        });
        (q.promise ?? Promise.resolve()).then(settled, settled);
      }
    }
    for (const queryKey of now) void qc.invalidateQueries({ queryKey }, { cancelRefetch: false });
  }, 250);
}

function onOp(qc: QueryClient, op: Operation) {
  qc.setQueryData(["op", op.id], op);
  // A cron job run only changes its service's job list.
  if (op.kind.startsWith("job:")) {
    refresh(qc, [["service", op.serviceId, "jobs"]]);
    return;
  }
  // Anything that shows status or activity may have changed.
  refresh(qc, [["services"], ["service"], ["project"], ["ops"], ["routes"], ["servers"], ["dns"], ["activity"], ["system"]]);
}

export type Connection = "connecting" | "live" | "offline";

export function useLiveEvents(): Connection {
  const qc = useQueryClient();
  const [state, setState] = useState<Connection>("connecting");
  useEffect(() => {
    const es = new EventSource("/api/v1/events");
    let wasDown = false;
    es.onopen = () => {
      setState("live");
      // Events may have been missed while disconnected: refetch everything.
      if (wasDown) qc.invalidateQueries();
      wasDown = false;
    };
    es.onerror = () => {
      wasDown = true;
      setState("offline");
    };
    es.addEventListener("op", (e) => {
      const ev = JSON.parse((e as MessageEvent).data);
      if (ev.op) onOp(qc, ev.op);
    });
    // Changes that aren't operations: DNS, tunnel, shared variables.
    es.addEventListener("dns", () => {
      refresh(qc, [["dns"], ["tunnel"], ["routes"], ["zone"]]);
    });
    es.addEventListener("activity", () => {
      refresh(qc, [["activity"], ["envvars"], ["service"]]);
    });
    es.addEventListener("log", (e) => {
      const ev = JSON.parse((e as MessageEvent).data);
      if (ev.opId && ev.log) addLine(ev.opId, ev.log);
    });
    return () => es.close();
  }, [qc]);
  return state;
}
