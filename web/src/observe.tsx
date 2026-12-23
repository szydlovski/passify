import { useState } from "react";
import { Link } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { api, type MetricSample, type ServerInfo, type Service } from "./api";
import { bytes, Metric, MetricsTab, type Point } from "./metrics";
import { count, ms, ProjectTraffic, TrafficView, type TrafficRange } from "./traffic";
import { describeError, Help } from "./ui";
import { UptimeView } from "./uptime";

// Observe is one place for how a service behaves: requests from the proxy's
// access log and CPU and memory from the server's samples, under one range.
// "Live" switches to two-second samples while the tab is open.
const RANGES = ["live", "1h", "24h", "7d", "30d"] as const;
type Range = (typeof RANGES)[number];

export function routed(s: Service) {
  return s.kind === "static" || (s.spec?.domains?.length ?? 0) > 0;
}

export function RangePicker<T extends string>({ value, set, options }: { value: T; set: (r: T) => void; options: readonly T[] }) {
  return (
    <div className="seg sm" role="tablist" aria-label="Range">
      {options.map((r) => (
        <button key={r} type="button" role="tab" aria-selected={r === value} className={r === value ? "on" : ""} onClick={() => set(r)}>
          {r === "live" ? "Live" : r}
        </button>
      ))}
    </div>
  );
}

const when = (range: string) => (t: number) => {
  const d = new Date(t);
  return range === "7d" || range === "30d"
    ? d.toLocaleString([], { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" })
    : d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
};

// serverOf picks the server a service runs on: its spec's server by name,
// else the main one.
export function serverOf(s: Service, servers?: ServerInfo[]): ServerInfo | undefined {
  if (!servers?.length) return undefined;
  const name = s.spec?.server;
  return (name && servers.find((x) => x.name === name)) || servers.find((x) => !x.remote) || servers[0];
}

// useResourceHistory reads one service's CPU and memory from its server's
// stored samples (kept a day at 15 s, then 30 days as 5-minute averages).
export function useResourceHistory(s: Service, range: string, enabled = true) {
  const servers = useQuery({ queryKey: ["servers"], queryFn: api.servers, staleTime: 30_000 });
  const srv = serverOf(s, servers.data);
  const q = useQuery({
    queryKey: ["server-metrics", srv?.id, range], queryFn: () => api.serverMetrics(srv!.id, range),
    enabled: enabled && !!srv && range !== "live", refetchInterval: 30_000,
  });
  const pts = (q.data?.points ?? []).filter((p) => p.services?.[s.id]);
  const pick = (f: (x: { cpu: number; memory: number }) => number): Point[] => pts.map((p) => ({ t: p.t * 1000, v: f(p.services![s.id]) }));
  const last: MetricSample | undefined = pts[pts.length - 1];
  return {
    loading: q.isLoading, error: q.error,
    cpu: pick((x) => x.cpu), memory: pick((x) => x.memory),
    now: last?.services?.[s.id],
  };
}

export function ObserveTab({ s }: { s: Service }) {
  const [range, setRange] = useState<Range>(() => (new URLSearchParams(location.search).get("range") as Range) || "24h");
  const web = routed(s);
  const containers = s.kind !== "static";
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
      <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
        <span className="lead">
          {range === "live" ? "Sampled every 2 seconds while this tab is open." : web && containers ? "Requests, CPU and memory." : web ? "Requests to the site." : "CPU and memory."}
        </span>
        <Help>
          Requests are counted from the proxy's access log; nothing leaves this server. CPU is a share of one core and memory leaves
          out the file cache, like <span className="mono">docker stats</span>. Samples are kept a day at 15 seconds, then 30 days as 5-minute averages.
        </Help>
        <div style={{ marginLeft: "auto" }}>
          <RangePicker value={range} set={setRange} options={containers ? RANGES : RANGES.filter((r) => r !== "live")} />
        </div>
      </div>
      {range === "live" ? <MetricsTab s={s} /> : (
        <>
          <UptimeView s={s} range={range} />
          {containers && <Resources s={s} range={range} />}
          {web && <ServiceTraffic s={s} range={range} />}
        </>
      )}
    </div>
  );
}

function Resources({ s, range }: { s: Service; range: string }) {
  const h = useResourceHistory(s, range);
  const limit = s.spec?.limits;
  if (h.error) return <div className="error-box">{describeError(h.error).title}</div>;
  if (h.loading) return <div className="muted"><span className="spinner" /> Loading…</div>;
  if (!h.cpu.length) return <div className="card card-pad muted" style={{ fontSize: 13 }}>No samples in this range yet. They start within a minute of the service running.</div>;
  const fmtT = when(range);
  const peak = (p: Point[]) => Math.max(0, ...p.map((x) => x.v));
  return (
    <div className="metric-grid" style={{ gridTemplateColumns: "repeat(auto-fill, minmax(260px, 1fr))" }}>
      <Metric title="CPU" value={`${(h.now?.cpu ?? 0).toFixed(1)}%`} sub={`peak ${peak(h.cpu).toFixed(1)}% of one core${limit?.cpus ? ` · limit ${limit.cpus}` : ""}`}
        points={h.cpu} fmt={(v) => `${v.toFixed(1)}%`} when={fmtT} />
      <Metric title="Memory" value={bytes(h.now?.memory ?? 0)} sub={`peak ${bytes(peak(h.memory))}${limit?.memory ? ` · limit ${limit.memory} MiB` : ""}`}
        points={h.memory} fmt={(v) => bytes(v)} when={fmtT} />
    </div>
  );
}

function ServiceTraffic({ s, range }: { s: Service; range: string }) {
  const r = range as TrafficRange;
  const q = useQuery({ queryKey: ["traffic", s.id, r], queryFn: () => api.traffic(s.id, r), refetchInterval: 30_000 });
  return <TrafficView bare range={r} setRange={() => {}} data={q.data} error={q.error}
    empty="No requests in this range yet. They show up within half a minute of reaching the service's domains." />;
}

// ProjectObserve: an environment's traffic, and each service's share of
// requests, CPU and memory.
export function ProjectObserve({ project, env, services }: { project: string; env: string; services: Service[] }) {
  const mine = services.filter((s) => s.environment === env && s.deployedRevision > 0);
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
      <ProjectTraffic project={project} env={env} services={services} />
      <ProjectResources services={mine} />
    </div>
  );
}

function ProjectResources({ services }: { services: Service[] }) {
  const servers = useQuery({ queryKey: ["servers"], queryFn: api.servers, staleTime: 30_000 }).data ?? [];
  const ids = [...new Set(services.filter((s) => s.kind !== "static").map((s) => serverOf(s, servers)?.id).filter(Boolean))] as string[];
  const q = useQuery({
    queryKey: ["server-metrics-many", ids], enabled: ids.length > 0, refetchInterval: 30_000,
    queryFn: () => Promise.all(ids.map((id) => api.serverMetrics(id, "24h"))),
  });
  const rows = services.filter((s) => s.kind !== "static").map((s) => {
    const pts = (q.data ?? []).flatMap((m) => m.points).filter((p) => p.services?.[s.id]);
    const cpu = pts.map((p) => p.services![s.id].cpu), mem = pts.map((p) => p.services![s.id].memory);
    return { s, cpu: cpu.length ? cpu.reduce((a, b) => a + b, 0) / cpu.length : 0, mem: mem.length ? mem[mem.length - 1] : 0, peak: Math.max(0, ...mem) };
  }).filter((r) => r.mem > 0).sort((a, b) => b.cpu - a.cpu);
  if (!rows.length) return null;
  return (
    <div className="card table-wrap">
      <table className="t stackable">
        <thead><tr><th>Service</th><th className="num">CPU avg (24h)</th><th className="num">Memory now</th><th className="num">Memory peak</th></tr></thead>
        <tbody>
          {rows.map((r) => (
            <tr key={r.s.id}>
              <td><Link to={`/p/${r.s.project}/${r.s.environment}/${r.s.name}/observe`}>{r.s.name}</Link></td>
              <td className="num mono">{r.cpu.toFixed(1)}%</td>
              <td className="num mono">{bytes(r.mem)}</td>
              <td className="num mono">{bytes(r.peak)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

// HealthStrip: the service overview's glance at the last 24 hours.
export function HealthStrip({ s }: { s: Service }) {
  const web = routed(s);
  const containers = s.kind !== "static";
  const h = useResourceHistory(s, "24h", containers);
  const t = useQuery({ queryKey: ["traffic", s.id, "24h"], queryFn: () => api.traffic(s.id, "24h"), refetchInterval: 60_000, enabled: web });
  const fmtT = when("24h");
  const tr = t.data;
  const series = (pick: (p: NonNullable<typeof tr>["series"][number]) => number): Point[] => (tr?.series ?? []).map((p) => ({ t: p.t * 1000, v: pick(p) }));
  const cards = [];
  if (web) {
    cards.push(<Metric key="req" title="Requests · 24h" value={tr ? count(tr.totals.requests) : "–"}
      sub={tr ? (tr.totals.requests ? `${(tr.totals.errorRate * 100).toFixed(tr.totals.errorRate < 0.1 ? 1 : 0)}% errors · p95 ${ms(tr.totals.p95Ms)}` : "no requests yet") : ""}
      points={series((p) => p.requests)} fmt={count} when={fmtT} />);
  }
  if (containers) {
    cards.push(<Metric key="cpu" title="CPU · 24h" value={h.now ? `${h.now.cpu.toFixed(1)}%` : "–"} sub={s.spec?.limits?.cpus ? `limit ${s.spec.limits.cpus} ${s.spec.limits.cpus === 1 ? "core" : "cores"}` : "of one core"}
      points={h.cpu} fmt={(v) => `${v.toFixed(1)}%`} when={fmtT} />);
    cards.push(<Metric key="mem" title="Memory · 24h" value={h.now ? bytes(h.now.memory) : "–"} sub={s.spec?.limits?.memory ? `limit ${s.spec.limits.memory} MiB` : "no limit"}
      points={h.memory} fmt={(v) => bytes(v)} when={fmtT} />);
  }
  if (!cards.length) return null;
  return <div className="metric-grid" style={{ gridTemplateColumns: `repeat(auto-fill, minmax(${cards.length > 2 ? 200 : 260}px, 1fr))` }}>{cards}</div>;
}
