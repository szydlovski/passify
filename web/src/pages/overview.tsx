import { Link } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { api } from "../api";
import { Crumbs, OpProgress, OpRow, StatusDot, useOperation, useTick } from "../ui";

export function Overview() {
  useTick();
  const services = useQuery({ queryKey: ["services"], queryFn: api.services });
  const projects = useQuery({ queryKey: ["projects"], queryFn: api.projects });
  const routes = useQuery({ queryKey: ["routes"], queryFn: api.routes });
  const ops = useQuery({ queryKey: ["ops", "all"], queryFn: () => api.operations({ limit: 30 }) });

  const svcs = services.data ?? [];
  const deployed = svcs.filter((s) => s.deployedRevision > 0);
  const running = deployed.filter((s) => s.status.state === "running").length;
  const attention = deployed.filter((s) => s.desired === "running" && s.status.state !== "running" && !s.activeOperationId);
  const dayAgo = Date.now() - 86_400_000;
  const recent = (ops.data ?? []).filter((o) => new Date(o.createdAt).getTime() > dayAgo);
  const failed = recent.filter((o) => o.state === "failed").length;
  const live = svcs.filter((s) => s.activeOperationId);
  const liveIds = new Set(live.map((s) => s.activeOperationId));

  const stats = [
    { n: projects.data?.length ?? "–", label: "Projects", to: "/projects" },
    { n: `${running}/${deployed.length}`, label: "Services running", to: "/projects" },
    { n: routes.data ? new Set(routes.data.map((r) => r.host)).size : "–", label: "Domains", to: "/domains" },
    { n: recent.length, label: failed ? `Operations today · ${failed} failed` : "Operations today", to: "/deployments" },
  ];

  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Overview" }]} /></div>
      <div className="page-head"><h1>Overview</h1></div>
      <div className="grid-cards" style={{ gridTemplateColumns: "repeat(auto-fill, minmax(200px, 1fr))" }}>
        {stats.map((s) => (
          <Link key={s.label} to={s.to} className="card stat" style={{ color: "inherit" }}>
            <span className="n">{s.n}</span>
            <span className="muted" style={{ fontSize: 13 }}>{s.label}</span>
          </Link>
        ))}
      </div>
      <div className="columns">
        <div className="col-main">
          <div className="card card-pad">
            <div className="card-title">Needs attention</div>
            {attention.length === 0 ? (
              <div className="muted" style={{ fontSize: 13 }}>Everything that should be running is running.</div>
            ) : (
              attention.map((s) => (
                <div key={s.id} style={{ display: "flex", justifyContent: "space-between", gap: 12 }}>
                  <Link to={`/p/${s.project}/${s.environment}/${s.name}`} style={{ color: "var(--text)", fontWeight: 600 }}>
                    <span className="muted" style={{ fontWeight: 400 }}>{s.project} / </span>{s.name}
                  </Link>
                  <StatusDot s={s} />
                </div>
              ))
            )}
          </div>
        </div>
        <aside className="col-side">
          <div className="list-head">
            <div className="section-label">Recent deployments</div>
            <Link to="/deployments">View all →</Link>
          </div>
          {live.map((s) => <LiveOp key={s.id} id={s.activeOperationId!} />)}
          {(ops.data ?? []).filter((o) => !liveIds.has(o.id)).slice(0, Math.max(3, 8 - live.length)).map((o) => <OpRow key={o.id} op={o} showTarget />)}
          {ops.data?.length === 0 && <div className="muted" style={{ fontSize: 13 }}>Nothing yet. Create a project to get started.</div>}
        </aside>
      </div>
    </>
  );
}

function LiveOp({ id }: { id: string }) {
  const op = useOperation(id).data;
  if (!op) return null;
  return <OpProgress op={op} />;
}
