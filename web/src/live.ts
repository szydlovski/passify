// One event stream for the whole panel. Operation updates refresh the
// queries they affect; log lines go to a small in-memory store that the
// log views read from, merged with what was logged before they opened.
import { useEffect, useState, useSyncExternalStore } from "react";
import { useQueryClient, type QueryClient } from "@tanstack/react-query";
import { api, type LogLine, type Operation } from "./api";

type Listener = () => void;
const lines = new Map<string, LogLine[]>();
const listeners = new Map<string, Set<Listener>>();

function emit(opId: string) {
  listeners.get(opId)?.forEach((l) => l());
}

function merge(opId: string, incoming: LogLine[]) {
  const cur = lines.get(opId) ?? [];
  const seen = new Set(cur.map((l) => l.seq));
  const add = incoming.filter((l) => !seen.has(l.seq));
  if (!add.length) return;
  lines.set(opId, [...cur, ...add].sort((a, b) => a.seq - b.seq));
  emit(opId);
}

export function useOpLogs(opId: string | undefined): LogLine[] {
  useEffect(() => {
    if (!opId) return;
    let alive = true;
    api.operationLogs(opId).then((ls) => alive && merge(opId, ls)).catch(() => {});
    return () => {
      alive = false;
    };
  }, [opId]);
  return useSyncExternalStore(
    (cb) => {
      if (!opId) return () => {};
      const set = listeners.get(opId) ?? new Set();
      set.add(cb);
      listeners.set(opId, set);
      return () => set.delete(cb);
    },
    () => (opId ? lines.get(opId) ?? EMPTY : EMPTY),
  );
}
const EMPTY: LogLine[] = [];

function onOp(qc: QueryClient, op: Operation) {
  qc.setQueryData(["op", op.id], op);
  // A cron job run only changes its service's job list.
  if (op.kind.startsWith("job:")) {
    qc.invalidateQueries({ queryKey: ["service", op.serviceId, "jobs"] });
    return;
  }
  // Anything that shows status or activity may have changed.
  for (const key of ["services", "service", "project", "ops", "routes", "servers", "dns", "activity", "system"]) {
    qc.invalidateQueries({ queryKey: [key] });
  }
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
      for (const key of ["dns", "tunnel", "routes", "zone"]) qc.invalidateQueries({ queryKey: [key] });
    });
    es.addEventListener("activity", () => {
      for (const key of ["activity", "envvars", "service"]) qc.invalidateQueries({ queryKey: [key] });
    });
    es.addEventListener("log", (e) => {
      const ev = JSON.parse((e as MessageEvent).data);
      if (ev.opId && ev.log) merge(ev.opId, [ev.log]);
    });
    return () => es.close();
  }, [qc]);
  return state;
}
