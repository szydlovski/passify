import { Link } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { HealthStrip } from "../../observe";
import { api, tailLogs, type Service } from "../../api";
import { Empty, Icon, OpCard, opTitle, Help, useDomainHref, useOperation, useToast } from "../../ui";
import { BucketConnection } from "../../serviceExtras";
import { DeployButton } from "./deployButton";
import { parseLine } from "./logs";
import { copyText } from "../../clipboard";

// The overview answers "is it healthy, and what is it doing": the last 24
// hours, recent output and the last operation. Configuration lives under
// Settings, where it is edited.
export function Overview({ s }: { s: Service }) {
  const ops = useQuery({ queryKey: ["ops", "service", s.id], queryFn: () => api.operations({ service: s.id, limit: 1 }) });
  const latest = useOperation(s.activeOperationId ?? ops.data?.[0]?.id).data;
  const toast = useToast();
  const href = useDomainHref();
  const hooks = useQuery({ queryKey: ["github"], queryFn: api.github }).data?.webhooks;
  const jobs = useQuery({ queryKey: ["service", s.id, "jobs"], queryFn: () => api.jobs(s.id), enabled: (s.spec?.cron?.length ?? 0) > 0 && s.deployedRevision > 0 });
  const sp = s.spec!;
  const copy = (text: string) => copyText(text).then(() => toast({ title: "Copied" }));
  const base = `/p/${s.project}/${s.environment}/${s.name}`;
  const deployed = s.deployedRevision > 0;
  const next = (jobs.data?.jobs ?? []).filter((j) => j.next && !j.paused).sort((a, b) => Date.parse(a.next!) - Date.parse(b.next!))[0];
  const hosts = sp.domains?.filter((d) => d.host).flatMap((d) => (d.paths?.length ? d.paths : ["/"]).map((p) => ({ d, p }))) ?? [];

  if (!deployed && ops.data?.length === 0) {
    return <Empty title="Not deployed yet" action={<DeployButton s={s} />}>Deploy it to see its health, output and traffic here.</Empty>;
  }

  return (
    <div className="columns">
      <div className="col-main">
        {s.kind === "bucket" && <BucketConnection s={s} />}
        {deployed && <HealthStrip s={s} />}
        {s.connection && (
          <div className="card card-pad">
            <div className="card-head">
              <div className="card-title">Connection</div>
              <button type="button" className="btn sm" onClick={() => copy(s.connection!)}>Copy</button>
            </div>
            <div className="diff" style={{ overflowWrap: "anywhere" }}>{s.connection.replace(/:[^:@/]+@/, ":••••••@")}</div>
            <div className="muted" style={{ fontSize: 12 }}>For services in {s.environment}. Copy includes the password.</div>
          </div>
        )}
        {deployed && s.kind !== "static" && s.desired !== "stopped" && <RecentLogs s={s} />}
      </div>

      <aside className="col-side">
        {s.kind !== "database" && (
          <div className="card card-pad" style={{ gap: 10 }}>
            <div className="card-head">
              <div className="card-title">{s.kind === "app" && !sp.domains?.length ? "Worker" : "Domains"}</div>
              <Link to={`${base}/domains`} className="muted" style={{ fontSize: 13 }}>Edit</Link>
            </div>
            {s.urls?.length ? s.urls.map((u) => (
              <a key={u} href={u} target="_blank" rel="noreferrer" style={{ display: "inline-flex", gap: 6, alignItems: "center", overflowWrap: "anywhere" }}>
                {u.replace(/^https?:\/\//, "")} <Icon name="external" size={12} />
              </a>
            )) : hosts.length ? hosts.map(({ d, p }, i) => (
              <a key={i} href={href(d.host, p, d.https !== false)} target="_blank" rel="noreferrer" style={{ display: "inline-flex", gap: 6, alignItems: "center", overflowWrap: "anywhere" }}>
                {d.host}{p === "/" ? "" : p} <Icon name="external" size={12} />
              </a>
            )) : (
              <div className="muted" style={{ fontSize: 13 }}>No public address. Other services in {s.environment} reach it at <span className="mono">{s.name}</span>.</div>
            )}
          </div>
        )}
        {latest && <OpCard op={latest} title={latest.state === "running" ? `${opTitle(latest)} in progress` : `Last: ${opTitle(latest)}`} />}
        {(sp.git || next || sp.server) && (
          <div className="card card-pad" style={{ gap: 8, fontSize: 13 }}>
            {sp.git && (
              <div><span className="muted">Auto-deploy </span>
                {sp.autoDeploy ? (hooks ? `on push to ${sp.git.branch}` : <>on push to {sp.git.branch} <Help>GitHub can't reach this Passify yet, so pushes don't arrive. Set a public URL under <Link to="/settings/integrations">Settings → Integrations</Link>.</Help></>) : <Link to={`${base}/settings`}>off</Link>}
              </div>
            )}
            {next && <div><span className="muted">Next cron run </span><Link to={`${base}/cron`}>{next.name}</Link> · {new Date(next.next!).toLocaleString([], { weekday: "short", hour: "2-digit", minute: "2-digit" })}</div>}
            {sp.server && <div><span className="muted">Runs on </span>{sp.server}</div>}
          </div>
        )}
      </aside>
    </div>
  );
}

// RecentLogs: the last lines of output, refreshed every few seconds.
function RecentLogs({ s }: { s: Service }) {
  const q = useQuery({ queryKey: ["service", s.id, "tail"], queryFn: () => tailLogs(s.id, 8), refetchInterval: 5000 });
  const lines = (q.data ?? "").split("\n").map(parseLine).filter((l) => l.text.trim()).slice(-8);
  const base = `/p/${s.project}/${s.environment}/${s.name}`;
  return (
    <div className="card card-pad" style={{ gap: 10 }}>
      <div className="card-head">
        <div className="card-title">Recent output</div>
        <Link to={`${base}/logs`} style={{ fontSize: 13 }}>Open logs →</Link>
      </div>
      <div className="log-body mono" style={{ fontSize: 12, lineHeight: 1.7, overflowX: "auto", whiteSpace: "nowrap" }}>
        {lines.length === 0 && <div className="faint">{q.isLoading ? "Loading…" : "Nothing printed yet."}</div>}
        {lines.map((l, i) => (
          <div key={i} className={"log-line " + l.level}>
            {l.ts && <span className="ts">{l.ts} </span>}
            {l.src && <span className="src c0">{l.src} </span>}
            <span className="msg">{l.text}</span>
          </div>
        ))}
      </div>
    </div>
  );
}
