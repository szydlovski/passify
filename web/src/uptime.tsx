import { useQuery } from "@tanstack/react-query";
import { api, type Service, type UptimeReport } from "./api";
import { describeError } from "./ui";
import "./domainOptions.css";

const time = (iso: string) => new Date(iso).toLocaleString([], { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });

function lasted(from: string, to?: string): string {
  const min = Math.max(1, Math.round(((to ? Date.parse(to) : Date.now()) - Date.parse(from)) / 60_000));
  if (min < 60) return `${min} min`;
  const h = Math.floor(min / 60);
  return h < 48 ? `${h} h${min % 60 ? ` ${min % 60} min` : ""}` : `${Math.round(h / 24)} days`;
}

// percent never rounds an outage away: 99.996 is 99.99, not 100.
const percent = (p: number | null) => (p === null ? "—" : p === 100 ? "100%" : `${(Math.floor(p * 100) / 100).toFixed(2)}%`);

// UptimeView: how the service's checked domains did. Nothing is shown for a
// service without a check.
export function UptimeView({ s, range }: { s: Service; range: string }) {
  const on = (s.spec?.domains ?? []).some((d) => d.uptime);
  const span = range === "1h" ? "24h" : range;
  const q = useQuery({ queryKey: ["uptime", s.id, span], queryFn: () => api.uptime(s.id, span), enabled: on, refetchInterval: 60_000 });
  if (!on) return null;
  if (q.error) return <div className="error-box">{describeError(q.error).title}</div>;
  if (!q.data) return <div className="muted"><span className="spinner" /> Loading…</div>;
  return <>{q.data.targets.map((t) => <Target key={t.target} t={t} span={span} />)}</>;
}

function Target({ t, span }: { t: UptimeReport; span: string }) {
  return (
    <div className="card card-pad">
      <div className="uptime-head">
        <span className="card-title">Uptime</span>
        <span className="mono muted" style={{ fontSize: 13 }}>{t.target}</span>
        <span className={"pill " + (t.state === "up" ? "ok" : t.state === "down" ? "bad" : "idle")}>{t.state === "up" ? "Up" : t.state === "down" ? "Down" : t.checks ? "Not sure yet" : "Not checked yet"}</span>
        <span className="muted" style={{ marginLeft: "auto", fontSize: 13 }}><b style={{ color: "var(--text-strong)" }}>{percent(t.percent)}</b>{t.checks > 0 && <> · {t.averageMs} ms average</>}</span>
      </div>
      <div className="uptime-bars" role="img" aria-label={`${percent(t.percent)} up over ${span}, ${t.incidents.length} incidents`}>
        {t.buckets.map((b) => (
          <span key={b.at} className={!b.checks ? "" : !b.failed ? "ok" : b.failed * 2 >= b.checks ? "bad" : "some"}
            title={`${time(b.at)}: ${!b.checks ? "not checked" : b.failed ? `${b.failed} of ${b.checks} checks failed` : `up, ${b.ms} ms`}`} />
        ))}
      </div>
      <div className="uptime-foot faint"><span>{span} ago</span><span>now</span></div>
      {!t.checks && <div className="muted" style={{ fontSize: 13 }}>No checks in this range yet. They start within a minute of the service running.</div>}
      {t.state !== "up" && t.lastError && <div style={{ fontSize: 13 }} className={t.state === "down" ? "bad-text" : "muted"}>Last check: {t.lastError}</div>}
      {t.incidents.length > 0 && (
        <div className="table-wrap">
          <table className="t stackable">
            <thead><tr><th>Down Since</th><th>For</th><th>Why</th></tr></thead>
            <tbody>
              {t.incidents.map((i) => (
                <tr key={i.from}><td>{time(i.from)}</td><td>{lasted(i.from, i.to)}{!i.to && " so far"}</td><td>{i.error}</td></tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}
