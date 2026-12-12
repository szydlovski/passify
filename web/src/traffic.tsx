import { useRef, useState } from "react";
import { Link } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { api, type Service, type TrafficPoint, type TrafficReport } from "./api";
import { bytes, Metric, type Point } from "./metrics";
import { describeError } from "./ui";

export const TRAFFIC_RANGES = ["1h", "24h", "7d", "30d"] as const;
export type TrafficRange = (typeof TRAFFIC_RANGES)[number];

export const count = (n: number) =>
  n >= 1e6 ? `${(n / 1e6).toFixed(n >= 1e7 ? 0 : 1)}M` : n >= 1e4 ? `${(n / 1e3).toFixed(n >= 1e5 ? 0 : 1)}k` : n.toLocaleString();
export const ms = (v: number) => (v >= 1000 ? `${(v / 1000).toFixed(v >= 10000 ? 0 : 1)} s` : v < 10 ? `${v.toFixed(1)} ms` : `${Math.round(v)} ms`);
const pct = (v: number) => (v === 0 ? "0%" : v < 0.001 ? "<0.1%" : `${(v * 100).toFixed(v < 0.1 ? 1 : 0)}%`);

// Status classes are states, so they wear the status inks, always with a
// label in the legend and the tooltip.
const CLASSES = [
  { key: "s2xx", label: "2xx", color: "var(--ok)" },
  { key: "s3xx", label: "3xx", color: "var(--faint)" },
  { key: "s4xx", label: "4xx", color: "var(--warn)" },
  { key: "s5xx", label: "5xx", color: "var(--bad)" },
] as const;

function RangeTabs({ range, set }: { range: TrafficRange; set: (r: TrafficRange) => void }) {
  return (
    <div className="seg sm" role="tablist" aria-label="Range">
      {TRAFFIC_RANGES.map((r) => (
        <button key={r} type="button" role="tab" aria-selected={r === range} className={r === range ? "on" : ""} onClick={() => set(r)}>{r}</button>
      ))}
    </div>
  );
}

function when(range: string) {
  return (t: number) => {
    const d = new Date(t);
    return range === "7d" || range === "30d"
      ? d.toLocaleString([], { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" })
      : d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  };
}

export function TrafficTab({ s }: { s: Service }) {
  const [range, setRange] = useState<TrafficRange>(() => (new URLSearchParams(location.search).get("range") as TrafficRange) || "24h");
  const q = useQuery({ queryKey: ["traffic", s.id, range], queryFn: () => api.traffic(s.id, range), refetchInterval: 30_000 });
  const routed = (s.spec?.domains?.length ?? 0) > 0 || s.kind === "static";
  return (
    <TrafficView range={range} setRange={setRange} data={q.data} error={q.error}
      empty={routed ? "No requests in this range yet. Traffic shows up here within half a minute of reaching the service's domains."
        : "This service has no domain, so the proxy sends it no requests. Workers, databases and TCP ports aren't counted."} />
  );
}

export function TrafficView({ range, setRange, data, error, empty, title, bare }: {
  range: TrafficRange; setRange: (r: TrafficRange) => void; data?: TrafficReport; error: unknown; empty: string; title?: string;
  // bare leaves out the range picker, for pages that have their own.
  bare?: boolean;
}) {
  const head = bare ? (title ? <h2 style={{ margin: 0, fontSize: 16 }}>{title}</h2> : null) : (
    <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
      {title && <h2 style={{ margin: 0, fontSize: 16 }}>{title}</h2>}
      <div style={{ marginLeft: "auto" }}><RangeTabs range={range} set={setRange} /></div>
    </div>
  );
  if (error) return <div className="stack-16">{head}<div className="error-box">{describeError(error).title}</div></div>;
  if (!data) return <div className="stack-16">{head}<div className="muted"><span className="spinner" /> Loading traffic…</div></div>;
  const t = data.totals;
  const fmtT = when(range);
  const series = (pick: (p: TrafficPoint) => number): Point[] => data.series.map((p) => ({ t: p.t * 1000, v: pick(p) }));
  const perStep = range === "1h" ? "a minute" : range === "24h" ? "15 minutes" : range === "7d" ? "an hour" : "6 hours";
  const off = !data.enabled && (
    <div className="card card-pad muted" style={{ fontSize: 13 }}>
      Traffic analytics are off, so new requests aren't counted. Turn them on in <Link to="/settings/network">Settings → Network</Link>.
    </div>
  );
  if (t.requests === 0) {
    return <div className="stack-16" style={{ display: "flex", flexDirection: "column", gap: 16 }}>{head}{off}<div className="card card-pad muted">{empty}</div></div>;
  }
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
      {head}
      {off}
      <div className="metric-grid" style={{ gridTemplateColumns: "repeat(auto-fill, minmax(180px, 1fr))" }}>
        <Metric title="Requests" value={count(t.requests)} sub={`${count(t.bots)} from bots and scripts · per ${perStep}`} points={series((p) => p.requests)} fmt={count} when={fmtT} />
        <Metric title="Server errors" value={pct(t.errorRate)} sub={`${count(t.s5xx)} 5xx · ${count(t.s4xx)} 4xx`} points={series((p) => p.s5xx)} fmt={(v) => `${count(v)} 5xx`} when={fmtT} />
        <Metric title="Latency p95" value={ms(t.p95Ms)} sub={`p50 ${ms(t.p50Ms)} · p99 ${ms(t.p99Ms)} · avg ${ms(t.avgMs)}`} points={series((p) => p.p95Ms)} fmt={ms} when={fmtT} />
        <Metric title="Bandwidth" value={bytes(t.bytes)} sub="sent to visitors" points={series((p) => p.bytes)} fmt={(v) => bytes(v)} when={fmtT} />
        <div className="card card-pad metric">
          <div className="metric-title">Visitors</div>
          <div className="metric-value">{count(t.visitors)}</div>
          <div className="muted" style={{ fontSize: 12, marginTop: "auto" }}>
            Distinct people by day, bots left out. No addresses are kept: each day gets a fresh random salt.
          </div>
        </div>
      </div>
      <StatusChart data={data} fmtT={fmtT} />
      <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(320px, 1fr))", gap: 16, alignItems: "start" }}>
        <div className="card table-wrap">
          <table className="t">
            <thead><tr><th>Path</th><th className="num">Requests</th><th className="num">5xx</th><th className="num">Avg</th></tr></thead>
            <tbody>
              {data.paths.slice(0, 15).map((p) => (
                <tr key={p.path}>
                  <td className="mono" style={{ overflowWrap: "anywhere" }}>{p.path}</td>
                  <td className="num mono">{count(p.requests)}</td>
                  <td className="num mono" style={{ color: p.errors ? "var(--bad-text)" : undefined }}>{p.errors ? count(p.errors) : "—"}</td>
                  <td className="num mono">{ms(p.avgMs)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        <div className="card table-wrap">
          <table className="t">
            <thead><tr><th>Referring site</th><th className="num">Requests</th></tr></thead>
            <tbody>
              {data.referrers.length === 0 && <tr><td colSpan={2} className="muted">Nobody arrived from another site.</td></tr>}
              {data.referrers.slice(0, 15).map((r) => (
                <tr key={r.host}><td className="mono">{r.host}</td><td className="num mono">{count(r.requests)}</td></tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
      <small className="faint" style={{ fontSize: 12 }}>
        Counted from the proxy's access log; nothing leaves this server. Ids in paths are grouped as <span className="mono">:id</span>.
        {(range === "1h" || range === "24h") && ` Paths, referrers and visitors are kept per hour and day, so they cover since ${new Date(data.pathsSince * 1000).toLocaleString([], { hour: "2-digit", minute: "2-digit", day: "numeric", month: "short" })}.`}
        {" "}Minutes are kept 48 hours, hours 90 days.
      </small>
    </div>
  );
}

// StatusChart: requests per step, stacked by status class, with a hover
// readout per bar.
function StatusChart({ data, fmtT }: { data: TrafficReport; fmtT: (t: number) => string }) {
  const W = 800, H = 160, GAP = 2;
  const ref = useRef<SVGSVGElement>(null);
  const [hover, setHover] = useState<number | null>(null);
  const pts = data.series;
  const max = Math.max(1, ...pts.map((p) => p.requests));
  const bw = W / pts.length;
  const y = (v: number) => (v / max) * (H - 4);
  const move = (e: React.MouseEvent) => {
    const r = ref.current!.getBoundingClientRect();
    const i = Math.floor(((e.clientX - r.left) / r.width) * pts.length);
    setHover(Math.max(0, Math.min(pts.length - 1, i)));
  };
  const h = hover !== null ? pts[hover] : null;
  return (
    <div className="card card-pad" style={{ gap: 10 }}>
      <div style={{ display: "flex", alignItems: "center", gap: 14, flexWrap: "wrap" }}>
        <div className="card-title" style={{ margin: 0 }}>Requests by status</div>
        <div style={{ display: "flex", gap: 12, marginLeft: "auto", fontSize: 12 }} className="muted" aria-label="Legend">
          {CLASSES.map((c) => (
            <span key={c.key} style={{ display: "inline-flex", alignItems: "center", gap: 5 }}>
              <span style={{ width: 10, height: 10, borderRadius: 3, background: c.color }} />{c.label} {count(data.totals[c.key])}
            </span>
          ))}
        </div>
      </div>
      <div className="spark" style={{ height: H }}>
        <svg ref={ref} viewBox={`0 0 ${W} ${H}`} preserveAspectRatio="none" style={{ height: H }} role="img"
          aria-label={`Requests per step by status class, peak ${count(max)}`} onMouseMove={move} onMouseLeave={() => setHover(null)}>
          {pts.map((p, i) => {
            let base = H;
            const x = i * bw + Math.min(1, bw * 0.15);
            const w = Math.max(1, bw - Math.min(2, bw * 0.3));
            return (
              <g key={p.t} opacity={hover === null || hover === i ? 1 : 0.55}>
                {CLASSES.map((c) => {
                  const v = p[c.key];
                  if (!v) return null;
                  const hh = Math.max(1, y(v) - GAP);
                  base -= hh + GAP;
                  return <rect key={c.key} x={x} y={base + GAP} width={w} height={hh} fill={c.color} />;
                })}
              </g>
            );
          })}
        </svg>
        {h && (
          <div className="spark-tip" style={{ left: `${((hover! + 0.5) / pts.length) * 100}%`, top: -8, whiteSpace: "nowrap" }}>
            <b>{count(h.requests)}</b> <span className="muted">{fmtT(h.t * 1000)}</span>
            {CLASSES.filter((c) => h[c.key]).map((c) => <span key={c.key}> · {c.label} {count(h[c.key])}</span>)}
          </div>
        )}
      </div>
      <div style={{ display: "flex", justifyContent: "space-between", fontSize: 11 }} className="faint">
        <span>{fmtT(data.from * 1000)}</span><span>peak {count(max)} per step</span><span>now</span>
      </div>
    </div>
  );
}

// ProjectTraffic: an environment's traffic added up, and each service's
// share with a sparkline.
export function ProjectTraffic({ project, env, services }: { project: string; env: string; services: Service[] }) {
  const [range, setRange] = useState<TrafficRange>("24h");
  const q = useQuery({ queryKey: ["project-traffic", project, env, range], queryFn: () => api.projectTraffic(project, range, env), refetchInterval: 30_000 });
  const rows = services.filter((s) => s.environment === env)
    .map((s) => ({ s, o: q.data?.services[s.id] }))
    .filter((r) => r.o && r.o.totals.requests > 0)
    .sort((a, b) => b.o!.totals.requests - a.o!.totals.requests);
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
      <TrafficView range={range} setRange={setRange} data={q.data?.report} error={q.error}
        empty={`No requests reached ${env} in this range yet.`} />
      {rows.length > 0 && (
        <div className="card table-wrap">
          <table className="t stackable">
            <thead><tr><th>Service</th><th>Requests</th><th className="num">5xx</th><th className="num">p95</th><th className="num">Sent</th><th className="num">Visitors</th></tr></thead>
            <tbody>
              {rows.map(({ s, o }) => (
                <tr key={s.id}>
                  <td><Link to={`/p/${s.project}/${s.environment}/${s.name}/observe`}>{s.name}</Link></td>
                  <td><span style={{ display: "inline-flex", alignItems: "center", gap: 10 }}><MiniBars v={o!.spark} /><span className="mono">{count(o!.totals.requests)}</span></span></td>
                  <td className="num mono">{pct(o!.totals.errorRate)}</td>
                  <td className="num mono">{ms(o!.totals.p95Ms)}</td>
                  <td className="num mono">{bytes(o!.totals.bytes)}</td>
                  <td className="num mono">{count(o!.totals.visitors)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}

function MiniBars({ v }: { v: number[] }) {
  const W = 96, H = 20;
  const max = Math.max(1, ...v);
  const bw = W / Math.max(1, v.length);
  return (
    <svg width={W} height={H} viewBox={`0 0 ${W} ${H}`} aria-hidden="true">
      {v.map((n, i) => n > 0 && <rect key={i} x={i * bw} y={H - Math.max(1, (n / max) * H)} width={Math.max(1, bw - 1)} height={Math.max(1, (n / max) * H)} fill="var(--accent)" />)}
    </svg>
  );
}
