import { useState } from "react";
import { Link } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { api, type MetricSample } from "./api";
import { bytes, Metric, rate, type Point } from "./metrics";
import { describeError } from "./ui";

const RANGES = ["1h", "6h", "24h", "7d", "30d"] as const;

const pct = (v: number) => `${v.toFixed(0)}%`;

// ServerHistory shows the server's stored metrics: host charts over a range,
// disk use, and which services use the most.
export function ServerHistory({ id, sharedHost }: { id: string; sharedHost?: string }) {
  const [range, setRange] = useState<(typeof RANGES)[number]>("1h");
  const q = useQuery({ queryKey: ["server-metrics", id, range], queryFn: () => api.serverMetrics(id, range), refetchInterval: 15_000 });
  const when = (t: number) => {
    const d = new Date(t);
    return range === "7d" || range === "30d" ? d.toLocaleString([], { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" })
      : d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  };
  const head = (
    <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
      <h2 style={{ margin: 0, fontSize: 16 }}>Metrics</h2>
      <div className="seg sm" role="tablist" style={{ marginLeft: "auto" }}>
        {RANGES.map((r) => (
          <button key={r} type="button" role="tab" aria-selected={r === range} className={r === range ? "on" : ""} onClick={() => setRange(r)}>{r}</button>
        ))}
      </div>
    </div>
  );
  if (q.error) return <>{head}<div className="error-box">{describeError(q.error).title}</div></>;
  if (!q.data) return head;
  const { points, latest, services } = q.data;
  const series = (pick: (s: MetricSample) => number): Point[] => points.map((p) => ({ t: p.t * 1000, v: pick(p) }));
  const last = latest ?? points[points.length - 1];
  if (!last) {
    return <>{head}<div className="card card-pad muted">Collecting. The first samples appear within a minute.</div></>;
  }
  const memPct = (s: MetricSample) => (s.memTotal ? (s.memUsed / s.memTotal) * 100 : 0);
  const avg = (xs: number[]) => (xs.length ? xs.reduce((a, b) => a + b, 0) / xs.length : 0);

  const rows = Object.keys({ ...last.services, ...Object.assign({}, ...points.map((p) => p.services ?? {})) }).map((sid) => {
    const cpu = points.map((p) => p.services?.[sid]?.cpu).filter((v): v is number => v !== undefined);
    const mem = points.map((p) => p.services?.[sid]?.memory).filter((v): v is number => v !== undefined);
    return { sid, name: services[sid] ?? sid, cpu: last.services?.[sid]?.cpu ?? 0, mem: last.services?.[sid]?.memory ?? 0,
      avgCpu: avg(cpu), peakMem: Math.max(0, ...mem) };
  }).sort((a, b) => b.avgCpu - a.avgCpu);

  return (
    <>
      {head}
      {sharedHost && (
        <div className="muted" style={{ fontSize: 12 }}>
          Shared host ({sharedHost === "openvz" ? "OpenVZ" : sharedHost.toUpperCase()}): load, CPU and disk activity may include other customers' servers.
        </div>
      )}
      <div className="metric-grid">
        <Metric title="CPU" value={pct(last.cpu)} sub={`load ${last.load.toFixed(2)}`} points={series((p) => p.cpu)} fmt={pct} when={when} />
        <Metric title="Memory" value={bytes(last.memUsed)} sub={`of ${bytes(last.memTotal)} · ${pct(memPct(last))}`} points={series(memPct)} fmt={pct} when={when} />
        <Metric title="Disk I/O" value={rate(last.diskRead + last.diskWrite)} sub={`read ${rate(last.diskRead)} · write ${rate(last.diskWrite)}`}
          points={series((p) => p.diskRead + p.diskWrite)} fmt={rate} when={when} />
        <Metric title="Network" value={rate(last.netRx + last.netTx)} sub={`in ${rate(last.netRx)} · out ${rate(last.netTx)}`}
          points={series((p) => p.netRx + p.netTx)} fmt={rate} when={when} />
      </div>
      {last.disks && Object.keys(last.disks).length > 0 && (
        <div className="card card-pad" style={{ gap: 10 }}>
          <div className="card-title">Disks</div>
          {Object.entries(last.disks).map(([path, d]) => {
            const p = d.total ? (d.used / d.total) * 100 : 0;
            return (
              <div key={path} style={{ display: "grid", gridTemplateColumns: "minmax(120px, 1fr) 2fr auto", gap: 12, alignItems: "center", fontSize: 13 }}>
                <span className="mono" style={{ overflowWrap: "anywhere" }}>{path}</span>
                <div className="meter" style={{ height: 6 }}><span style={{ width: `${p}%`, background: p > 90 ? "var(--bad)" : p > 80 ? "var(--warn)" : undefined }} /></div>
                <span className="muted">{bytes(d.used)} of {bytes(d.total)}</span>
              </div>
            );
          })}
        </div>
      )}
      {rows.length > 0 && (
        <div className="card table-wrap">
          <table className="t stackable">
            <thead><tr><th>Service</th><th className="num">CPU now</th><th className="num">CPU avg ({range})</th><th className="num">Memory now</th><th className="num">Memory peak</th></tr></thead>
            <tbody>
              {rows.map((r) => {
                const [p, e, n] = r.name.split(".");
                return (
                  <tr key={r.sid}>
                    <td>{n ? <Link to={`/p/${p}/${e}/${n}/observe`}>{r.name}</Link> : r.name}</td>
                    <td className="num mono">{r.cpu.toFixed(1)}%</td>
                    <td className="num mono">{r.avgCpu.toFixed(1)}%</td>
                    <td className="num mono">{bytes(r.mem)}</td>
                    <td className="num mono">{bytes(r.peakMem)}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      <small className="faint" style={{ fontSize: 12 }}>CPU is a share of all cores for the server and of one core for a service. Samples every 15 s, kept a day, then as 5-minute averages for 30 days.</small>
    </>
  );
}
