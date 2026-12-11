// Backups where the service lives: its job (what, when), its runs and
// restores on the service page, and a summary per project.
import { useState } from "react";
import { Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Service } from "./api";
import { PolicyRow, Runs } from "./pages/backups";
import { ago, describeError, Empty, useToast } from "./ui";

const hh = (h: number) => String(h).padStart(2, "0") + ":00";

function useBackups() {
  return useQuery({
    queryKey: ["backups"], queryFn: api.backups,
    refetchInterval: (q) => (q.state.data?.apps.running ? 3000 : 30_000),
  });
}

export function ServiceBackups({ s }: { s: Service }) {
  const q = useBackups();
  const qc = useQueryClient();
  const toast = useToast();
  const [starting, setStarting] = useState(false);
  if (q.error) return <div className="error-box">{describeError(q.error).title}</div>;
  if (!q.data) return <div className="muted"><span className="spinner" /> Loading…</div>;
  const info = q.data;
  const svc = info.apps.services.find((x) => x.serviceId === s.id);
  if (!svc) {
    return (
      <Empty title="Nothing to back up">
        {s.deployedRevision ? "This service has no database and no named volume. Add a volume under Volumes & files to keep data across deploys." : "Deploy the service first; its databases and volumes show up here."}
      </Empty>
    );
  }
  const p = svc.policy;
  const picked = (p?.databases?.length ?? 0) + (p?.volumes?.length ?? 0) > 0;
  const run = async () => {
    setStarting(true);
    try {
      await api.runBackup("apps", [s.id]);
      toast({ title: `Backing up ${s.name}` });
      await qc.invalidateQueries({ queryKey: ["backups"] });
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    } finally {
      setStarting(false);
    }
  };
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16, maxWidth: 900 }}>
      {info.apps.warning && <div className="notice quiet"><span className="muted" style={{ fontSize: 13 }}>{info.apps.warning.charAt(0).toUpperCase() + info.apps.warning.slice(1)}. <Link to="/backups">Storage</Link></span></div>}
      <div className="card card-pad">
        <div className="card-head">
          <div>
            <div className="card-title">Backup job</div>
            <div className="muted" style={{ fontSize: 13 }}>
              {picked ? (p!.enabled ? `Daily at ${hh(p!.hour)}, server time.` : "Paused.") : "Off: pick what to back up."}
              {" "}{s.spec?.database?.engine === "redis" ? "Redis is saved as its data volume." : s.kind === "database" ? "Databases are saved with the engine's own dump tool." : "Volumes are copied file by file; pick a quiet hour."}
            </div>
          </div>
          <button type="button" className="btn" disabled={!picked || starting || !!info.apps.running} onClick={run}>
            {starting || info.apps.running ? <><span className="spinner" /> Backing up…</> : "Back up now"}
          </button>
        </div>
        <PolicyRow key={JSON.stringify(p ?? null)} svc={svc} />
      </div>
      <Runs kind="apps" info={info} serviceId={s.id} />
    </div>
  );
}

// ProjectBackups summarizes the jobs of a project's services.
export function ProjectBackups({ project, services }: { project: string; services: Service[] }) {
  const q = useBackups();
  const qc = useQueryClient();
  const toast = useToast();
  const [starting, setStarting] = useState(false);
  if (q.error) return <div className="error-box">{describeError(q.error).title}</div>;
  if (!q.data) return <div className="muted"><span className="spinner" /> Loading…</div>;
  const info = q.data;
  const ids = new Set(services.map((s) => s.id));
  const jobs = info.apps.services.filter((x) => ids.has(x.serviceId));
  const active = jobs.filter((j) => j.policy?.enabled && (j.policy.databases?.length ?? 0) + (j.policy.volumes?.length ?? 0) > 0);
  const lastFor = (id: string) => info.apps.runs.find((r) => r.items.some((it) => it.serviceId === id));
  const runAll = async () => {
    setStarting(true);
    try {
      await api.runBackup("apps", active.map((j) => j.serviceId));
      toast({ title: `Backing up ${project}` });
      await qc.invalidateQueries({ queryKey: ["backups"] });
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    } finally {
      setStarting(false);
    }
  };
  if (!jobs.length) return <Empty title="Nothing to back up">No service in this project has a database or a named volume yet.</Empty>;
  return (
    <div className="card table-wrap">
      <div className="card-pad" style={{ paddingBottom: 8 }}>
        <div className="card-head">
          <div>
            <div className="card-title">Backups</div>
            <div className="muted" style={{ fontSize: 13 }}>{active.length} of {jobs.length} service{jobs.length > 1 ? "s" : ""} backed up. Each is configured on its own Backups tab.</div>
          </div>
          <button type="button" className="btn" disabled={!active.length || starting || !!info.apps.running} onClick={runAll}>
            {starting || info.apps.running ? <><span className="spinner" /> Backing up…</> : "Back up this project now"}
          </button>
        </div>
      </div>
      <table className="t">
        <thead><tr><th>Service</th><th>Job</th><th>Last run</th></tr></thead>
        <tbody>
          {jobs.map((j) => {
            const [, env, name] = j.service.split(".");
            const p = j.policy;
            const on = active.includes(j);
            const last = lastFor(j.serviceId);
            const bad = last?.items.some((it) => it.serviceId === j.serviceId && it.error && !it.error.endsWith("not backed up"));
            return (
              <tr key={j.serviceId}>
                <td><Link to={`/p/${project}/${env}/${name}/backups`} className="svc-name">{name}</Link><div className="svc-sub">{env}</div></td>
                <td>{on ? <>Daily {hh(p!.hour)} <span className="faint">· {[...(p!.databases ?? []), ...(p!.volumes ?? [])].join(", ")}</span></> : <span className="faint">{p && !p.enabled ? "Paused" : "Off"}</span>}</td>
                <td>{last ? <><span className={"pill " + (bad || last.state === "failed" ? "bad" : last.state === "running" ? "info" : "ok")}>{bad || last.state === "failed" ? "failed" : last.state === "running" ? "running" : "ok"}</span> <span className="muted">{ago(last.startedAt)}</span></> : <span className="faint">—</span>}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}
