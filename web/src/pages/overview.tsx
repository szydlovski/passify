import { Link } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { api } from "../api";
import { GetStarted } from "../onboarding";
import { Crumbs, OpProgress, OpRow, StatusDot, useOperation, useTick } from "../ui";

// Overview answers "is anything wrong, and what is happening now".
export function Overview() {
  useTick();
  const services = useQuery({ queryKey: ["services"], queryFn: api.services });
  const projects = useQuery({ queryKey: ["projects"], queryFn: api.projects });
  const routes = useQuery({ queryKey: ["routes"], queryFn: api.routes });
  const servers = useQuery({ queryKey: ["servers"], queryFn: api.servers });
  const backups = useQuery({ queryKey: ["backups"], queryFn: api.backups, staleTime: 60_000 });
  const ops = useQuery({ queryKey: ["ops", "all"], queryFn: () => api.operations({ limit: 30 }) });

  const svcs = services.data ?? [];
  const deployed = svcs.filter((s) => s.deployedRevision > 0);
  const running = deployed.filter((s) => s.status.state === "running").length;
  const down = deployed.filter((s) => s.desired === "running" && s.status.state !== "running" && !s.activeOperationId);
  const pending = svcs.filter((s) => s.pendingChanges && !s.activeOperationId);
  const dayAgo = Date.now() - 86_400_000;
  // A failure counts while it is the service's latest operation.
  const latest = new Map<string, NonNullable<typeof ops.data>[number]>();
  for (const o of ops.data ?? []) if (!latest.has(o.target)) latest.set(o.target, o);
  const failed = [...latest.values()].filter((o) => o.state === "failed" && o.error !== "cancelled" && Date.parse(o.createdAt) > dayAgo);
  const offline = (servers.data ?? []).filter((s) => s.remote && s.status !== "online" && s.status !== "waiting");
  const warnings = [backups.data?.system.warning, backups.data?.apps.warning].filter((w, i, a): w is string => !!w && a.indexOf(w) === i);
  const live = svcs.filter((s) => s.activeOperationId);
  const liveIds = new Set(live.map((s) => s.activeOperationId));
  const issues = down.length + failed.length + pending.length + offline.length + warnings.length;
  const hosts = routes.data ? new Set(routes.data.map((r) => r.host)).size : 0;

  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Overview" }]} /></div>
      <div className="page-head">
        <div>
          <h1>Overview</h1>
          <div className="muted" style={{ fontSize: 13, marginTop: 6 }}>
            <Link to="/projects" className="muted">{projects.data?.length ?? "–"} projects</Link> ·{" "}
            {running}/{deployed.length} services running · {hosts} {hosts === 1 ? "domain" : "domains"}
          </div>
        </div>
      </div>
      <GetStarted />
      {issues === 0 ? (
        <div className="card card-pad" style={{ flexDirection: "row", alignItems: "center", gap: 10, paddingTop: 14, paddingBottom: 14 }}>
          <span style={{ color: "var(--ok)" }}>●</span> <span>All good: everything that should run is running, and nothing failed today.</span>
        </div>
      ) : (
        <div className="card card-pad" style={{ gap: 10 }}>
          <div className="card-title">Needs attention</div>
          {down.map((s) => (
            <AttentionRow key={"d" + s.id} to={`/p/${s.project}/${s.environment}/${s.name}`} what={<><span className="muted">{s.project} / </span>{s.name}</>}><StatusDot s={s} /></AttentionRow>
          ))}
          {failed.map((o) => {
            const [p, e, n] = o.target.split(".");
            return <AttentionRow key={"f" + o.id} to={`/p/${p}/${e}/${n}/deployments?op=${o.id}`} what={<><span className="muted">{p} / </span>{n}</>}>
              <span style={{ fontSize: 13, color: "var(--bad)" }}>{o.kind.split(":")[0]} failed</span></AttentionRow>;
          })}
          {pending.map((s) => (
            <AttentionRow key={"p" + s.id} to={`/p/${s.project}/${s.environment}/${s.name}`} what={<><span className="muted">{s.project} / </span>{s.name}</>}>
              <span style={{ fontSize: 13, color: "var(--warn)" }}>changes not deployed</span></AttentionRow>
          ))}
          {offline.map((s) => (
            <AttentionRow key={"s" + s.id} to={`/servers/${s.id}`} what={<>Server {s.name}</>}><span style={{ fontSize: 13, color: "var(--bad)" }}>{s.status}</span></AttentionRow>
          ))}
          {warnings.map((w) => (
            <AttentionRow key={w} to="/settings/backups" what={<>Backups</>}><span style={{ fontSize: 13, color: "var(--warn)" }}>{w}</span></AttentionRow>
          ))}
        </div>
      )}
      <div>
        <div className="list-head">
          <div className="section-label">Recent activity</div>
          <Link to="/activity">View all →</Link>
        </div>
        <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
          {live.map((s) => <LiveOp key={s.id} id={s.activeOperationId!} />)}
          {(ops.data ?? []).filter((o) => !liveIds.has(o.id)).slice(0, Math.max(3, 6 - live.length)).map((o) => <OpRow key={o.id} op={o} showTarget />)}
          {ops.data?.length === 0 && <div className="muted" style={{ fontSize: 13 }}>Nothing yet. Create a project to get started.</div>}
        </div>
      </div>
    </>
  );
}

function AttentionRow({ to, what, children }: { to: string; what: React.ReactNode; children: React.ReactNode }) {
  return (
    <div style={{ display: "flex", justifyContent: "space-between", gap: 12, alignItems: "center" }}>
      <Link to={to} style={{ color: "var(--text)", fontWeight: 600 }}>{what}</Link>
      {children}
    </div>
  );
}

function LiveOp({ id }: { id: string }) {
  const op = useOperation(id).data;
  if (!op) return null;
  return <OpProgress op={op} />;
}
