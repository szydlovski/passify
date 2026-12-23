import { useState } from "react";
import { Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Operation } from "../api";
import { GetStarted } from "../onboarding";
import { ago, Crumbs, describeError, OpProgress, OpRow, statusOf, useOperation, useReadOnly, useTick, useToast } from "../ui";
import { SkelCard, SkelRows, Waiting } from "../loading";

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
  let pending = svcs.filter((s) => s.pendingChanges && !s.activeOperationId);
  const dayAgo = Date.now() - 86_400_000;
  // A failure counts while it is the service's latest operation.
  const latest = new Map<string, NonNullable<typeof ops.data>[number]>();
  for (const o of ops.data ?? []) if (!latest.has(o.target)) latest.set(o.target, o);
  const failedAll = [...latest.values()].filter((o) => o.state === "failed" && o.error !== "cancelled" && Date.parse(o.createdAt) > dayAgo);
  const failed = failedAll.filter((o) => !o.dismissedAt);
  // A dismissed failed deploy also hides the "changes not deployed" it left.
  const dismissed = new Set(failedAll.filter((o) => o.dismissedAt).map((o) => o.serviceId));
  const offline = (servers.data ?? []).filter((s) => s.remote && s.status !== "online" && s.status !== "waiting");
  const warnings = [backups.data?.system.warning, backups.data?.apps.warning].filter((w, i, a): w is string => !!w && a.indexOf(w) === i);
  const live = svcs.filter((s) => s.activeOperationId);
  const liveIds = new Set(live.map((s) => s.activeOperationId));
  pending = pending.filter((s) => !dismissed.has(s.id));
  const byId = new Map(svcs.map((s) => [s.id, s]));
  const downIds = new Set(down.map((s) => s.id));
  const failedFor = new Map(failed.map((o) => [o.serviceId, o]));
  // tries counts the failed deploys (of any commit) or failures of this
  // kind in a row, newest first, up to the service's last operation that
  // didn't fail.
  const tries = (o: Operation) => {
    let n = 0;
    for (const x of ops.data ?? []) {
      if (x.target !== o.target) continue;
      if (x.state !== "failed") break;
      if (isDeploy(x) ? isDeploy(o) : x.kind === o.kind) n++;
    }
    return n;
  };
  const rejected = failed.filter((o) => !downIds.has(o.serviceId)).length;
  const pendingOnly = pending.filter((s) => !failedFor.has(s.id)).length;
  const issues = down.length + rejected + pendingOnly + offline.length + warnings.length;
  const summary = [
    down.length && `${down.length} down`,
    rejected && `${rejected} ${rejected === 1 ? "change" : "changes"} rejected`,
    pendingOnly && `${pendingOnly} not deployed`,
  ].filter(Boolean).join(" · ");
  // Without the services and the operations there is no telling whether all is well.
  const unknown = !services.data ? services : !ops.data ? ops : undefined;
  const hosts = routes.data ? new Set(routes.data.map((r) => r.host)).size : 0;

  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Overview" }]} /></div>
      <div className="page-head">
        <div>
          <h1>Overview</h1>
          <div className="muted" style={{ fontSize: 13, marginTop: 6 }}>
            <Link to="/projects" className="muted">{projects.data?.length ?? "–"} {projects.data?.length === 1 ? "project" : "projects"}</Link> ·{" "}
            {services.data ? `${running}/${deployed.length}` : "–"} services running · {routes.data ? hosts : "–"} {hosts === 1 ? "domain" : "domains"}
          </div>
        </div>
      </div>
      <GetStarted />
      {unknown && issues === 0 ? <Waiting q={unknown} what="what needs attention" skel={<SkelCard lines={1} />} /> : issues === 0 ? (
        <div className="card card-pad" style={{ flexDirection: "row", alignItems: "center", gap: 10, paddingTop: 14, paddingBottom: 14 }}>
          <span style={{ color: "var(--ok)" }}>●</span> <span>All good: everything that should run is running, and nothing failed today.</span>
        </div>
      ) : (
        <div className="card card-pad" style={{ gap: 0, paddingBottom: 6 }}>
          <div className="card-head" style={{ paddingBottom: 12 }}>
            <span className="card-title">Needs attention</span>
            <span className="muted" style={{ fontSize: 13 }}>{summary}</span>
          </div>
          {down.map((s) => {
            const o = failedFor.get(s.id);
            return (
              <Attention key={"d" + s.id} tone="bad" to={`/p/${s.project}/${s.environment}/${s.name}`} what={<><span className="muted">{s.project} / </span>{s.name}</>}
                label={`Down · ${statusOf(s).label.toLowerCase()}`}>
                <div style={{ color: "var(--bad-text)" }}>Nothing is serving.{o ? ` Last ${verb(o).toLowerCase()} failed: ${o.error ?? "unknown error"}.` : ""}</div>
                {o && <Output op={o} />}
                {o && <Actions op={o} />}
              </Attention>
            );
          })}
          {failed.filter((o) => !downIds.has(o.serviceId)).map((o) => {
            const [p, e, n] = o.target.split(".");
            const s = byId.get(o.serviceId);
            const deploy = isDeploy(o);
            const what = o.kind.startsWith("deploy ") ? o.kind.slice(7) : o.revision ? `Revision ${o.revision}` : "The new version";
            const n2 = tries(o);
            const serving = s && s.deployedRevision > 0 && s.status.state === "running" && s.status.health !== "unhealthy";
            return (
              <Attention key={"f" + o.id} tone="warn" to={`/p/${p}/${e}/${n}`} what={<><span className="muted">{p} / </span>{n}</>}
                label={deploy ? "New version rejected" : `${verb(o)} failed`}>
                <div style={{ color: "var(--text-2)" }}>
                  {deploy ? <><span className="mono" style={{ fontSize: 12 }}>{what}</span> didn't go live: </> : null}
                  {o.error ?? "unknown error"}{n2 > 1 ? ` · ${n2} tries` : ""} · {ago(o.createdAt)}
                </div>
                {deploy && serving && (
                  <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap", color: "var(--ok)" }}>
                    <span className="dot" style={{ background: "var(--ok)" }} />
                    <span>Still serving rev {s.deployedRevision}<span style={{ color: "var(--text-3)" }}> · healthy, no downtime</span></span>
                    {s.liveImage && <span className="mono" style={{ fontSize: 12, color: "var(--text-3)" }}>{shortImage(s.liveImage)}</span>}
                  </div>
                )}
                <Output op={o} />
                <Actions op={o} dismiss />
              </Attention>
            );
          })}
          {pending.filter((s) => !failedFor.has(s.id)).map((s) => (
            <Attention key={"p" + s.id} tone="warn" to={`/p/${s.project}/${s.environment}/${s.name}`} what={<><span className="muted">{s.project} / </span>{s.name}</>}
              label="Changes not deployed" />
          ))}
          {offline.map((s) => (
            <Attention key={"s" + s.id} tone="bad" to={`/servers/${s.id}`} what={<>Server {s.name}</>} label={s.status} />
          ))}
          {warnings.map((w) => (
            <Attention key={w} tone="warn" to="/settings/backups" what={<>Backups</>} label="Not safe yet"><div style={{ color: "var(--text-2)" }}>{w}</div></Attention>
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
          {!ops.data && !ops.error && <SkelRows rows={3} />}
          {ops.data?.length === 0 && <div className="muted" style={{ fontSize: 13 }}>Nothing yet. Create a project to get started.</div>}
        </div>
      </div>
    </>
  );
}

// Attention is one thing to look at. Red means users are affected right
// now (nothing serving, a server gone); amber means something didn't
// happen (a rejected deploy, undeployed changes) while the service keeps
// running as before.
function Attention({ tone, to, what, label, children }: { tone: "bad" | "warn"; to: string; what: React.ReactNode; label: string; children?: React.ReactNode }) {
  return (
    <div style={{ display: "flex", gap: 12, alignItems: "flex-start", padding: "12px 0", borderTop: "1px solid var(--line)" }}>
      <span className="dot" style={{ background: `var(--${tone})`, marginTop: 7 }} />
      <div style={{ flex: 1, minWidth: 0, overflowWrap: "anywhere", display: "flex", flexDirection: "column", gap: 4, fontSize: 13 }}>
        <div style={{ display: "flex", justifyContent: "space-between", gap: 12, flexWrap: "wrap", alignItems: "baseline" }}>
          <Link to={to} style={{ color: "var(--text)", fontWeight: 600, fontSize: 14 }}>{what}</Link>
          <span style={{ color: `var(--${tone})`, fontWeight: 500 }}>{label}</span>
        </div>
        {children}
      </div>
    </div>
  );
}

function Actions({ op, dismiss }: { op: Operation; dismiss?: boolean }) {
  const [p, e, n] = op.target.split(".");
  const qc = useQueryClient();
  const toast = useToast();
  const readOnly = useReadOnly();
  const [busy, setBusy] = useState(false);
  const run = async () => {
    setBusy(true);
    try {
      await api.dismiss(op.id);
      await qc.invalidateQueries({ queryKey: ["ops"] });
    } catch (err) {
      toast({ title: describeError(err).title, body: describeError(err).body, bad: true });
    } finally {
      setBusy(false);
    }
  };
  return (
    <div style={{ display: "flex", gap: 8, marginTop: 6, flexWrap: "wrap" }}>
      <Link className="btn sm" to={`/p/${p}/${e}/${n}/deployments?op=${op.id}`}>Full log</Link>
      {dismiss && !readOnly && (
        <button type="button" className={"btn sm" + (busy ? " busy" : "")} style={{ color: "var(--text-3)" }} disabled={busy} onClick={() => void run()}
          title="Stop listing this failure here. Its history and logs stay.">{busy ? "Dismissing…" : "Dismiss"}</button>
      )}
    </div>
  );
}

// Output is what the failed container printed last, kept on the
// operation because the container itself is gone.
function Output({ op }: { op: Operation }) {
  const lines = op.output ?? [];
  if (lines.length === 0) return null;
  const shown = lines.slice(-6);
  return (
    <div className="terminal" style={{ marginTop: 4 }}>
      <div className="terminal-head" style={{ padding: "7px 12px" }}>
        <span>Last {shown.length === lines.length ? "" : `${shown.length} of ${lines.length} `}lines from the failed container</span>
      </div>
      <div className="terminal-body" style={{ minHeight: 0, maxHeight: 160, padding: "8px 12px" }}>
        {shown.map((l, i) => <div key={i}>{l}</div>)}
      </div>
    </div>
  );
}

const isDeploy = (o: Operation) => o.kind === "deploy" || o.kind.startsWith("deploy ");

function verb(o: Operation) {
  const k = o.kind.startsWith("job:") ? "cron job " + o.kind.slice(4) : o.kind.split(/[: ]/)[0];
  return k.charAt(0).toUpperCase() + k.slice(1);
}

// shortImage is the tag (or digest) of an image reference.
function shortImage(image: string) {
  const at = image.indexOf("@sha256:");
  if (at >= 0) return image.slice(at + 8, at + 20);
  const i = image.lastIndexOf(":");
  return i > image.lastIndexOf("/") ? image.slice(i + 1) : image;
}

function LiveOp({ id }: { id: string }) {
  const op = useOperation(id).data;
  if (!op) return null;
  return <OpProgress op={op} />;
}
