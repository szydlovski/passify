import { memo, useEffect, useMemo, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, streamLogs, type Service } from "../../api";
import { describeError } from "../../ui";

type Level = "error" | "warn" | "info" | "debug" | "";

const LEVEL_WORD = /\b(FATAL|PANIC|CRIT(?:ICAL)?|ERROR|ERR|WARN(?:ING)?|INFO|NOTICE|DEBUG|TRACE)\b/i;

function levelOf(text: string): Level {
  const json = text.match(/"(?:level|severity|lvl)"\s*:\s*"?(\w+)/i);
  const w = (json?.[1] ?? text.match(LEVEL_WORD)?.[1] ?? "").toUpperCase();
  if (/^(FATAL|PANIC|CRIT|CRITICAL|ERROR|ERR|50|60)$/.test(w)) return "error";
  if (/^(WARN|WARNING|40)$/.test(w)) return "warn";
  if (/^(DEBUG|TRACE|10|20)$/.test(w)) return "debug";
  if (/^(INFO|NOTICE|30)$/.test(w)) return "info";
  return "";
}

type LogLine = { ts?: string; src?: string; text: string; level: Level };

export function parseLine(l: string): LogLine {
  let src: string | undefined;
  // compose: "web-1  | 2026-…Z message"
  const c = l.match(/^([\w.-]+)\s+\|\s?(.*)$/);
  if (c) { src = c[1]; l = c[2]; }
  const m = l.match(/^(\d{4}-\d\d-\d\dT(\d\d:\d\d:\d\d)\S*) (.*)$/);
  const text = m ? m[3] : l;
  return { ts: m?.[2], src, text, level: levelOf(text) };
}

export function LogsTab({ s }: { s: Service }) {
  const integ = useQuery({ queryKey: ["logs-integration"], queryFn: api.logsIntegration, staleTime: 60_000 });
  const [mode, setMode] = useState<"live" | "history">("live");
  const switcher = integ.data?.configured ? (
    <div className="seg sm" role="tablist" aria-label="Logs">
      <button type="button" className={mode === "live" ? "on" : ""} onClick={() => setMode("live")}>Live</button>
      <button type="button" className={mode === "history" ? "on" : ""} onClick={() => setMode("history")}>History</button>
    </div>
  ) : null;
  return mode === "history" && switcher ? <LogHistory s={s} switcher={switcher} /> : <LiveLogs s={s} switcher={switcher} />;
}

// LogHistory searches the log store set up under Integrations.
function LogHistory({ s, switcher }: { s: Service; switcher: React.ReactNode }) {
  const [since, setSince] = useState("24h");
  const [input, setInput] = useState("");
  const [q, setQ] = useState("");
  const res = useQuery({ queryKey: ["log-history", s.id, q, since], queryFn: () => api.logHistory(s.id, q, since) });
  const lines = res.data?.lines ?? [];
  const parts = [...new Set(lines.map((l) => l.part).filter(Boolean))] as string[];
  return (
    <div className="terminal">
      <div className="terminal-head">
        <span style={{ display: "flex", gap: 10, alignItems: "center" }}>{switcher}
          {res.error ? <span style={{ color: "var(--bad)" }}>● {describeError(res.error).title}</span> : res.isFetching ? <span className="muted"><span className="spinner" /> Searching…</span> : <span className="muted">{lines.length} line{lines.length === 1 ? "" : "s"}{lines.length >= 1000 ? " (newest 1000)" : ""}</span>}
        </span>
        <span style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
          <div className="seg sm" role="tablist" aria-label="Range">
            {["1h", "24h", "7d", "30d"].map((x) => <button key={x} type="button" className={since === x ? "on" : ""} onClick={() => setSince(x)}>{x}</button>)}
          </div>
          <form onSubmit={(e) => { e.preventDefault(); setQ(input.trim()); }}>
            <input className="input sm" placeholder="Search, then Enter" value={input} onChange={(e) => setInput(e.target.value)} style={{ width: 200 }} aria-label="Search log history" />
          </form>
          <button type="button" className="btn sm" onClick={() => res.refetch()}>Refresh</button>
        </span>
      </div>
      <div className="terminal-body log-body" style={{ maxHeight: "calc(100vh - 330px)", minHeight: 360 }}>
        {[...lines].reverse().map((l, i) => {
          const level = levelOf(l.message);
          return (
            <div key={i} className={"log-line " + level}>
              <span className="ts" title={l.time}>{new Date(l.time).toLocaleString([], { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", second: "2-digit" })} </span>
              {l.part && <span className={"src c" + (parts.indexOf(l.part) % 4)}>{l.part} </span>}
              {level && <span className={"lvl " + level}>{level === "error" ? "ERR" : level === "warn" ? "WRN" : level === "debug" ? "DBG" : "INF"}</span>}
              <span className="msg">{l.message}</span>
            </div>
          );
        })}
        {!res.isFetching && !res.error && lines.length === 0 && <div className="faint">{q ? "No lines match." : "Nothing stored for this range yet. History starts when log history was set up."}</div>}
      </div>
    </div>
  );
}

const KEEP = 3000;
const STAMPED = /^(?:([\w.-]+)\s+\|\s?)?(\d{4}-\d\d-\d\dT\S+)/; // docker's times sort as text
type Numbered = LogLine & { n: number };

const LiveLine = memo(function LiveLine({ l, color }: { l: LogLine; color: number }) {
  return (
    <div className={"log-line " + l.level}>
      {l.ts && <span className="ts">{l.ts} </span>}
      {l.src && <span className={"src c" + color}>{l.src} </span>}
      {l.level && <span className={"lvl " + l.level}>{l.level === "error" ? "ERR" : l.level === "warn" ? "WRN" : l.level === "debug" ? "DBG" : "INF"}</span>}
      <span className="msg">{l.text}</span>
    </div>
  );
});

function LiveLogs({ s, switcher }: { s: Service; switcher: React.ReactNode }) {
  const [lines, setLines] = useState<Numbered[]>([]);
  const [err, setErr] = useState<string | null>(null);
  const [ended, setEnded] = useState(false);
  const [paused, setPaused] = useState(false);
  const [min, setMin] = useState<"all" | "warn" | "error">("all");
  const [find, setFind] = useState("");
  const box = useRef<HTMLDivElement>(null);
  const got = useRef<Numbered[]>([]);
  const pausedRef = useRef(paused);
  pausedRef.current = paused;

  // Each line is read once, and a chatty service redraws a few times a
  // second however fast it writes.
  useEffect(() => {
    const ac = new AbortController();
    let rest = "", n = 0;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let again: ReturnType<typeof setTimeout> | undefined, open: ReturnType<typeof setTimeout> | undefined;
    got.current = [];
    setLines([]);
    setErr(null);
    setEnded(false);
    // The newest line of each part of a stack. A stream opened again repeats
    // old lines first: those up to here are known.
    const newest = new Map<string, string>();
    let known = new Map<string, string>(), repeating = false;
    const isNew = (l: string) => {
      const m = STAMPED.exec(l);
      if (!m) return !repeating;
      const [, part = "", at] = m;
      if (at <= (known.get(part) ?? "")) return false;
      repeating = false;
      if (at > (newest.get(part) ?? "")) newest.set(part, at);
      return true;
    };
    const take = (parts: string[]) => {
      const add = parts.filter(isNew).map(parseLine).filter((l) => l.text.trim()).map((l) => ({ ...l, n: n++ }));
      if (!add.length) return;
      got.current = [...got.current, ...add].slice(-KEEP);
      timer ??= setTimeout(() => {
        timer = undefined;
        if (!pausedRef.current) setLines(got.current);
      }, 150);
    };
    // The stream ends with the container, also when it only restarts, and
    // when Passify does: it is opened again until the page is left.
    let wait = 1000;
    const follow = () => {
      rest = "";
      const before = n;
      streamLogs(s.id, 500, (chunk) => {
        // A stopped container repeats its last lines and ends at once.
        open ??= setTimeout(() => { setErr(null); setEnded(false); }, 500);
        const parts = (rest + chunk).split("\n");
        rest = parts.pop()!;
        take(parts);
      }, ac.signal).catch((e) => {
        if (!ac.signal.aborted) setErr(describeError(e).title);
      }).finally(() => {
        clearTimeout(open);
        open = undefined;
        if (ac.signal.aborted) return;
        // A program that crashes often stops in the middle of a line.
        if (rest) take([rest]);
        setEnded(true);
        known = new Map(newest);
        repeating = true;
        wait = n > before ? 1000 : Math.min(wait * 2, 15_000);
        again = setTimeout(follow, wait);
      });
    };
    follow();
    return () => { ac.abort(); clearTimeout(timer); clearTimeout(again); clearTimeout(open); };
  }, [s.id, s.status.container]);

  useEffect(() => {
    if (!paused && box.current) box.current.scrollTop = box.current.scrollHeight;
  }, [lines, paused, min, find]);

  const counts = useMemo(() => ({ error: lines.filter((l) => l.level === "error").length, warn: lines.filter((l) => l.level === "warn").length }), [lines]);
  const shown = lines.filter((l) =>
    (min === "all" || l.level === "error" || (min === "warn" && l.level === "warn")) &&
    (!find || l.text.toLowerCase().includes(find.toLowerCase())));
  const srcs = useMemo(() => [...new Set(lines.map((l) => l.src).filter(Boolean))] as string[], [lines]);

  return (
    <div className="terminal">
      <div className="terminal-head">
        <span style={{ display: "flex", gap: 10, alignItems: "center" }}>{switcher}{err ? <span style={{ color: "var(--bad)" }}>● {err}</span> : paused ? "Paused" : ended ? <span className="muted">● Ended · looking for new output</span> : <><span style={{ color: "var(--ok)" }}>●</span> Streaming · {s.status.container ?? s.name}</>}</span>
        <span style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
          <div className="seg sm" role="tablist" aria-label="Level">
            <button type="button" className={min === "all" ? "on" : ""} onClick={() => setMin("all")}>All</button>
            <button type="button" className={min === "warn" ? "on" : ""} onClick={() => setMin("warn")}>Warnings{counts.warn + counts.error ? ` · ${counts.warn + counts.error}` : ""}</button>
            <button type="button" className={min === "error" ? "on" : ""} onClick={() => setMin("error")}>Errors{counts.error ? ` · ${counts.error}` : ""}</button>
          </div>
          <input className="input sm" placeholder="Find" value={find} onChange={(e) => setFind(e.target.value)} style={{ width: 160 }} aria-label="Find in logs" />
          <button type="button" className="btn sm" onClick={() => { setPaused((p) => !p); if (paused) setLines(got.current); }}>{paused ? "Resume" : "Pause"}</button>
          <button type="button" className="btn sm" onClick={() => { got.current = []; setLines([]); }}>Clear</button>
        </span>
      </div>
      <div className="terminal-body log-body" ref={box} style={{ maxHeight: "calc(100vh - 330px)", minHeight: 360 }}>
        {shown.map((l) => <LiveLine key={l.n} l={l} color={l.src ? srcs.indexOf(l.src) % 4 : 0} />)}
        {lines.length > 0 && shown.length === 0 && <div className="faint">No lines match.</div>}
        {lines.length === 0 && !err && <div className="faint">Waiting for output…</div>}
      </div>
    </div>
  );
}
