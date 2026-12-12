import { useEffect, useRef, useState } from "react";
import { api, type ContainerStats, type Service } from "./api";
import { describeError } from "./ui";

type Sample = { t: number; cs: ContainerStats[] };
export type Point = { t: number; v: number };

const KEEP = 90; // samples (3 minutes at 2 s)

export function bytes(n: number, digits = 1): string {
  if (!isFinite(n) || n < 0) return "—";
  const u = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return `${n.toFixed(i === 0 ? 0 : digits)} ${u[i]}`;
}
export const rate = (n: number) => `${bytes(n)}/s`;

// Rates come from the difference between two samples of the same container.
function rates(prev: Sample | undefined, cur: Sample, pick: (c: ContainerStats) => number, only?: string) {
  if (!prev) return 0;
  const dt = (cur.t - prev.t) / 1000;
  if (dt <= 0) return 0;
  let sum = 0;
  for (const c of cur.cs) {
    if (only && c.name !== only) continue;
    const p = prev.cs.find((x) => x.name === c.name);
    if (p) sum += Math.max(0, pick(c) - pick(p));
  }
  return sum / dt;
}
const total = (s: Sample, pick: (c: ContainerStats) => number, only?: string) =>
  s.cs.filter((c) => !only || c.name === only).reduce((a, c) => a + pick(c), 0);

export function MetricsTab({ s }: { s: Service }) {
  const [samples, setSamples] = useState<Sample[]>([]);
  const [err, setErr] = useState<string | null>(null);
  const [only, setOnly] = useState<string>("");

  useEffect(() => {
    let alive = true;
    let timer: ReturnType<typeof setTimeout>;
    setSamples([]);
    const tick = async () => {
      try {
        const r = await api.stats(s.id);
        if (!alive) return;
        setErr(null);
        setSamples((xs) => [...xs, { t: Date.parse(r.at), cs: r.containers }].slice(-KEEP));
      } catch (e) {
        if (alive) setErr(describeError(e).title);
      }
      if (alive) timer = setTimeout(tick, 2000);
    };
    tick();
    return () => { alive = false; clearTimeout(timer); };
  }, [s.id]);

  const last = samples[samples.length - 1];
  if (err && !last) return <div className="error-box">{err}</div>;
  if (!last) return <div className="muted" style={{ padding: 20 }}><span className="spinner" /> Sampling…</div>;
  const running = last.cs.filter((c) => c.running);
  if (running.length === 0) {
    return <div className="card card-pad muted">Nothing is running, so there is nothing to measure. Start or deploy the service.</div>;
  }

  const series = (f: (prev: Sample | undefined, cur: Sample) => number): Point[] =>
    samples.map((x, i) => ({ t: x.t, v: f(samples[i - 1], x) }));
  const cpu = series((_, x) => total(x, (c) => c.cpu, only));
  const mem = series((_, x) => total(x, (c) => c.memory, only));
  const disk = series((p, x) => rates(p, x, (c) => c.blockRead + c.blockWrite, only));
  const net = series((p, x) => rates(p, x, (c) => c.netRx + c.netTx, only));
  const cur = (p: Point[]) => p[p.length - 1]?.v ?? 0;
  const prev = samples[samples.length - 2];
  const memLimit = Math.max(...last.cs.map((c) => c.memLimit));
  const cpus = Math.max(...last.cs.map((c) => c.cpus));
  const multi = last.cs.length > 1;

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
      <div style={{ display: "flex", alignItems: "center", gap: 12, flexWrap: "wrap" }}>
        <span className="muted" style={{ fontSize: 13 }}>
          <span style={{ color: "var(--ok)" }}>●</span> Live, every 2 seconds · the last {Math.round(KEEP * 2 / 60)} minutes while this tab is open
        </span>
        {multi && (
          <select className="select sm" value={only} onChange={(e) => setOnly(e.target.value)} aria-label="Container" style={{ marginLeft: "auto", width: "auto" }}>
            <option value="">All containers</option>
            {last.cs.map((c) => <option key={c.name} value={c.name}>{c.service || c.name}</option>)}
          </select>
        )}
      </div>
      <div className="metric-grid">
        <Metric title="CPU" value={`${cur(cpu).toFixed(1)}%`} sub={`of one core · ${cpus} available`} points={cpu} fmt={(v) => `${v.toFixed(1)}%`} />
        <Metric title="Memory" value={bytes(cur(mem))} sub={memLimit ? `limit ${bytes(memLimit, 0)}${memLimit > 16 * 2 ** 30 ? " (the whole machine)" : ""}` : ""} points={mem} fmt={(v) => bytes(v)} />
        <Metric title="Disk I/O" value={rate(cur(disk))} sub={`${bytes(total(last, (c) => c.blockRead, only))} read · ${bytes(total(last, (c) => c.blockWrite, only))} written`} points={disk} fmt={rate} />
        <Metric title="Network I/O" value={rate(cur(net))} sub={`${bytes(total(last, (c) => c.netRx, only))} in · ${bytes(total(last, (c) => c.netTx, only))} out`} points={net} fmt={rate} />
      </div>
      {multi && (
        <div className="card table-wrap">
          <table className="t">
            <thead><tr><th>Container</th><th className="num">CPU</th><th className="num">Memory</th><th className="num">Disk I/O</th><th className="num">Network I/O</th><th className="num">Processes</th></tr></thead>
            <tbody>
              {last.cs.map((c) => (
                <tr key={c.name}>
                  <td><b style={{ color: "var(--text-strong)" }}>{c.service || c.name}</b>{c.service && <div className="mono faint" style={{ fontSize: 11 }}>{c.name}</div>}</td>
                  {c.running ? (
                    <>
                      <td className="num mono">{c.cpu.toFixed(1)}%</td>
                      <td className="num mono">{bytes(c.memory)}</td>
                      <td className="num mono">{rate(rates(prev, last, (x) => x.blockRead + x.blockWrite, c.name))}</td>
                      <td className="num mono">{rate(rates(prev, last, (x) => x.netRx + x.netTx, c.name))}</td>
                      <td className="num mono">{c.pids}</td>
                    </>
                  ) : <td colSpan={5} className="muted">not running</td>}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <small className="muted" style={{ fontSize: 12 }}>
        Memory leaves out the file cache, like <span className="mono">docker stats</span>. These charts are live; the Server page keeps 30 days of CPU and memory per service.
      </small>
    </div>
  );
}

export function Metric({ title, value, sub, points, fmt, when }: { title: string; value: string; sub: string; points: Point[]; fmt: (v: number) => string; when?: (t: number) => string }) {
  return (
    <div className="card card-pad metric">
      <div className="metric-title">{title}</div>
      <div className="metric-value">{value}</div>
      <Spark points={points} fmt={fmt} label={title} when={when} />
      <div className="muted" style={{ fontSize: 12 }}>{sub}</div>
    </div>
  );
}

// Spark is a small area chart with a hover readout. One series, one hue.
function Spark({ points, fmt, label, when }: { points: Point[]; fmt: (v: number) => string; label: string; when?: (t: number) => string }) {
  const W = 300, H = 64;
  const ref = useRef<SVGSVGElement>(null);
  const [hover, setHover] = useState<number | null>(null);
  if (points.length < 2) return <div className="spark-empty" style={{ height: H }}>Collecting…</div>;
  const t0 = points[0].t, t1 = points[points.length - 1].t;
  const span = Math.max(t1 - t0, 1);
  const max = Math.max(...points.map((p) => p.v)) || 1;
  const x = (t: number) => ((t - t0) / span) * W;
  const y = (v: number) => H - 2 - (v / max) * (H - 8);
  const line = points.map((p, i) => `${i ? "L" : "M"}${x(p.t).toFixed(1)},${y(p.v).toFixed(1)}`).join("");
  const area = `${line}L${W},${H}L0,${H}Z`;
  const h = hover !== null ? points[hover] : null;
  const move = (e: React.MouseEvent) => {
    const r = ref.current!.getBoundingClientRect();
    const t = t0 + ((e.clientX - r.left) / r.width) * span;
    let best = 0;
    points.forEach((p, i) => { if (Math.abs(p.t - t) < Math.abs(points[best].t - t)) best = i; });
    setHover(best);
  };
  return (
    <div className="spark">
      <svg ref={ref} viewBox={`0 0 ${W} ${H}`} preserveAspectRatio="none" role="img"
        aria-label={`${label}, peak ${fmt(max)}`}
        onMouseMove={move} onMouseLeave={() => setHover(null)}>
        <path d={area} className="spark-area" />
        <path d={line} className="spark-line" vectorEffect="non-scaling-stroke" />
        {h && <line x1={x(h.t)} x2={x(h.t)} y1={0} y2={H} className="spark-cross" vectorEffect="non-scaling-stroke" />}
      </svg>
      {h && (
        <div className="spark-tip" style={{ left: `${(x(h.t) / W) * 100}%` }}>
          <b>{fmt(h.v)}</b> <span className="muted">{when ? when(h.t) : `${Math.round((t1 - h.t) / 1000)}s ago`}</span>
        </div>
      )}
      <div className="spark-peak faint">peak {fmt(max)}</div>
    </div>
  );
}
