import { useState } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Environment, type Service } from "../api";
import { PreviewPill, ProjectPreviews } from "../previews";
import { NewServiceDialog } from "../newService";
import {
  ActionButton, ago, Crumbs, describeError, Dialog, Empty, Icon, kindBadge,
  sourceLine, StatusDot, useConfirm, useTick, useToast,
} from "../ui";
import { OpsTable } from "./deployments";
import { ChangeList } from "../changes";
import { NeededInputs, ProjectVariables } from "../variables";
import { ProjectBackups } from "../serviceBackups";
import { StackBar, TemplateDialog } from "../stack";
import { ProjectTraffic } from "../traffic";

export function versionOf(s: Service): string {
  if (s.kind === "compose") return s.deployedRevision ? `r${s.deployedRevision}` : "—";
  if (s.kind === "database") return s.spec?.database?.version ?? "—";
  const site = s.liveImage?.match(/^site:r\d+-([0-9a-f]{7})/);
  if (site) return site[1];
  const img = s.liveImage || s.spec?.image || "";
  const tag = img.includes(":") ? img.slice(img.lastIndexOf(":") + 1) : img;
  return tag.replace(/^([0-9a-f]{7})[0-9a-f]*-r\d+$/, "$1") || "—";
}

export function domainOf(s: Service): { text: string; host?: string; path?: string; https?: boolean } {
  const ds = s.spec?.domains ?? [];
  if (s.urls?.length) {
    const u = new URL(s.urls[0]);
    const path = u.pathname === "/" ? "" : u.pathname;
    return { text: u.host + path + (s.urls.length > 1 ? ` +${s.urls.length - 1}` : ""), host: u.host, path, https: u.protocol === "https:" };
  }
  if (!ds.length) return { text: s.kind === "database" ? "internal" : "—" };
  const d = ds[0];
  const hosts = new Set(ds.map((x) => x.host));
  const path = d.paths?.length ? d.paths[0] : "";
  return {
    text: d.host + path + (hosts.size > 1 ? ` +${hosts.size - 1}` : ""),
    host: d.host, path, https: d.https !== false,
  };
}

export function ProjectPage() {
  useTick();
  const { project = "", env } = useParams();
  const nav = useNavigate();
  const [params, setParams] = useSearchParams();
  const tab = params.get("tab") ?? "services";
  const [q, setQ] = useState("");
  const [creating, setCreating] = useState(false);
  const [addingEnv, setAddingEnv] = useState(false);
  const [fromTemplate, setFromTemplate] = useState(false);
  const data = useQuery({ queryKey: ["project", project], queryFn: () => api.project(project) });
  const ops = useQuery({ queryKey: ["ops", "project", project], queryFn: () => api.operations({ project, limit: 100 }), enabled: tab === "deployments" });
  const activity = useQuery({ queryKey: ["activity", project], queryFn: () => api.activity(project), enabled: tab === "activity" });

  if (data.error) return <Empty title="Project not found" action={<Link to="/projects">Back to projects</Link>} />;
  if (!data.data) return null;
  const p = data.data.project;
  const envName = env ?? p.environments[0]?.name ?? "production";
  const all = data.data.services.filter((s) => s.environment === envName);
  const services = all.filter((s) => !q || (s.name + " " + sourceLine(s)).toLowerCase().includes(q.toLowerCase()));
  const running = all.filter((s) => s.status.state === "running").length;
  const pending = all.filter((s) => s.pendingChanges && !s.activeOperationId);
  const envOps = (ops.data ?? []).filter((o) => o.target.split(".")[1] === envName);
  const envActivity = (activity.data ?? []).filter((a) => a.environment === envName);
  const tabTo = (t: string) => (t === "services" ? "" : `?tab=${t}`);
  const current = p.environments.find((e) => e.name === envName);
  // Previews live under their own tab; the switcher shows one only while it's open.
  const envTabs = p.environments.filter((e) => !e.preview || e.name === envName);
  const previewCount = p.environments.filter((e) => e.preview).length;

  return (
    <>
      <div className="topbar">
        <Crumbs items={[{ label: "Projects", to: "/projects" }, { label: p.name, to: `/p/${p.name}` }, { label: envName }]} />
        {tab === "services" && (
          <label className="search">
            <Icon name="search" size={14} />
            <span className="sr-only">Search services</span>
            <input placeholder="Search services" value={q} onChange={(e) => setQ(e.target.value)} />
          </label>
        )}
      </div>

      <div className="page-head">
        <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
          <div className="title-row">
            <h1>{p.name}</h1>
            {all.length > 0 && (
              <span className={"pill " + (running === all.length ? "ok" : "warn")}>
                <span className="dot" style={{ background: "currentColor", width: 6, height: 6 }} />
                {running} of {all.length} running
              </span>
            )}
          </div>
          <div className="seg" role="tablist" aria-label="Environment">
            {envTabs.map((e) => (
              <Link key={e.id} role="tab" aria-selected={e.name === envName} className={e.name === envName ? "on" : ""} to={`/p/${p.name}/${e.name}${tabTo(tab)}`}>
                {e.name}
              </Link>
            ))}
            <button type="button" onClick={() => setAddingEnv(true)} aria-label="Add environment" title="Add environment">
              <Icon name="plus" size={14} />
            </button>
          </div>
        </div>
        <div className="actions">
          {current && p.environments.length > 1 && <DeleteEnvironment project={p.name} env={current} all={p.environments} />}
          <button type="button" className="btn" onClick={() => setFromTemplate(true)}>From template</button>
          <button type="button" className="btn primary" onClick={() => setCreating(true)}>
            New service
          </button>
        </div>
      </div>

      <nav className="tabs" aria-label="Project sections" style={{ marginBottom: 20 }}>
        {[["services", "Services"], ["variables", "Variables"], ["traffic", "Traffic"], ["backups", "Backups"], ["deployments", "Deployments"], ["activity", "Activity"], ["previews", previewCount ? `Previews (${previewCount})` : "Previews"]].map(([t, label]) => (
          <a key={t} href={`/p/${p.name}/${envName}${tabTo(t)}`} className={tab === t ? "active" : ""}
            onClick={(e) => { e.preventDefault(); setParams(t === "services" ? {} : { tab: t }); }}>{label}</a>
        ))}
      </nav>

      {tab !== "previews" && current?.preview && (
        <div className="notice" style={{ marginBottom: 16 }}>
          <div className="notice-title" style={{ display: "flex", gap: 10, alignItems: "center" }}>
            Preview of {current.preview.url ? <a href={current.preview.url} target="_blank" rel="noreferrer">#{current.preview.number}</a> : `#${current.preview.number}`}
            {current.preview.title ? ` · ${current.preview.title}` : ""} <PreviewPill p={current.preview} />
          </div>
          <span>
            A copy of {p.environments.find((e) => e.id === current.baseEnvironmentId)?.name ?? "the base environment"} running <span className="mono">{current.preview.branch}</span>.
            It's updated on every push and removed when the pull request closes. <Link to={`/p/${p.name}/${envName}?tab=previews`}>All previews</Link>
          </span>
        </div>
      )}

      {tab === "previews" && <ProjectPreviews project={p.name} envs={p.environments} services={data.data.services} />}

      {tab === "services" && (
        <section aria-label="Services" style={{ display: "flex", flexDirection: "column", gap: 16 }}>
          {current && <StackBar project={p.name} env={current} />}
          <NeededInputs project={p.name} onFill={() => setParams({ tab: "variables", fill: "1" })} />
          {pending.length > 0 && (
            <div className="notice">
              <div className="notice-title">
                {pending.length === 1 ? "1 service has changes waiting to deploy" : `${pending.length} services have changes waiting to deploy`}
              </div>
              {pending.map((s) => (
                <div key={s.id} style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 12, flexWrap: "wrap" }}>
                  <span>
                    <Link to={`/p/${s.project}/${s.environment}/${s.name}/settings`} style={{ color: "var(--text)", fontWeight: 600 }}>{s.name}</Link>{" "}
                    <span className="muted">r{s.deployedRevision} → r{s.revision}</span>
                  </span>
                  <ActionButton label="Deploy" busyLabel="Deploying" kind="deploy" variant="warn sm" service={s} run={() => api.action(s.id, "deploy")} />
                </div>
              ))}
            </div>
          )}
          {all.length === 0 ? (
            <Empty
              title={`No services in ${envName} yet`}
              action={<button type="button" className="btn primary" onClick={() => setCreating(true)}>New service</button>}
            >
              Deploy an app from GitHub, a Docker image, a Compose stack or a database.
            </Empty>
          ) : (
            <div className="card table-wrap">
              <table className="t">
                <thead>
                  <tr><th>Service</th><th>Status</th><th>Version</th><th>Updated</th></tr>
                </thead>
                <tbody>
                  {services.map((s) => {
                    const to = `/p/${s.project}/${s.environment}/${s.name}`;
                    return (
                      <tr key={s.id} className="row-link" onClick={(e) => { if (!(e.target as HTMLElement).closest("a")) nav(to); }}>
                        <td>
                          <div className="svc-cell">
                            <span className="svc-badge">{kindBadge(s)}</span>
                            <div>
                              <Link to={to} className="svc-name">{s.name}</Link>
                              <div className="svc-sub">{sourceLine(s)}</div>
                            </div>
                          </div>
                        </td>
                        <td><StatusDot s={s} /></td>
                        <td className="mono" style={{ fontSize: 12, color: "var(--text-2)" }}>{versionOf(s)}</td>
                        <td className="muted" style={{ fontSize: 13 }}>{ago(s.updatedAt)}</td>
                      </tr>
                    );
                  })}
                  {services.length === 0 && (
                    <tr><td colSpan={4} className="muted">No service matches “{q}”.</td></tr>
                  )}
                </tbody>
              </table>
            </div>
          )}
        </section>
      )}

      {tab === "traffic" && <ProjectTraffic project={p.name} env={envName} services={data.data.services} />}
      {tab === "backups" && <ProjectBackups project={p.name} services={data.data.services} />}
      {tab === "variables" && <ProjectVariables project={p.name} env={envName} services={data.data.services} startFill={params.get("fill") === "1"} />}

      {tab === "deployments" && (
        ops.data && envOps.length === 0
          ? <Empty title={`Nothing deployed in ${envName} yet`}>Every deploy, restart, stop and rollback in this environment shows up here.</Empty>
          : <OpsTable ops={envOps} inProject />
      )}

      {tab === "activity" && (
        activity.data && envActivity.length === 0
          ? <Empty title="No changes yet">Every saved change to a service's settings shows up here, with what changed.</Empty>
          : (
            <div className="card" style={{ padding: 0 }}>
              {envActivity.map((a) => (
                <div key={(a.kind ?? "") + a.serviceId + a.environment + a.revision} className="activity-row">
                  <div className="activity-head">
                    <span>
                      <Link to={a.kind === "variables" ? `/p/${p.name}/${a.environment}?tab=variables` : `/p/${p.name}/${a.environment}/${a.service}`} style={{ color: "var(--text-strong)", fontWeight: 600 }}>{a.service}</Link>
                      <span className="muted"> · {a.summary}</span>
                    </span>
                    <span className="muted" style={{ fontSize: 12, display: "flex", gap: 10, alignItems: "center" }}>
                      <span className="mono">r{a.revision}</span>
                      {!a.deployed && <span className="pill warn" style={{ height: 20 }}>not deployed</span>}
                      {a.actor} · {ago(a.createdAt)}
                    </span>
                  </div>
                  {a.changes.length > 0 && <ChangeList changes={a.changes} compact />}
                </div>
              ))}
            </div>
          )
      )}

      {creating && (
        <NewServiceDialog
          project={p.name}
          environment={envName}
          onClose={() => setCreating(false)}
          onCreated={(s) => nav(`/p/${s.project}/${s.environment}/${s.name}/deployments`)}
        />
      )}
      {fromTemplate && <TemplateDialog project={p.name} env={envName} onClose={() => setFromTemplate(false)} />}
      {addingEnv && <NewEnvironmentDialog project={p.name} envs={p.environments.filter((e) => !e.preview)} current={envName} onClose={() => setAddingEnv(false)} />}
    </>
  );
}

function DeleteEnvironment({ project, env, all }: { project: string; env: Environment; all: Environment[] }) {
  const ask = useConfirm();
  const qc = useQueryClient();
  const nav = useNavigate();
  const toast = useToast();
  const based = all.filter((e) => e.baseEnvironmentId === env.id && e.preview);
  const go = async () => {
    const ok = await ask({
      title: `Delete ${env.name}?`, confirmLabel: "Delete environment", busyLabel: "Deleting", danger: true,
      body: env.preview
        ? <>Removes this preview's services, data and addresses. Pushing to the pull request again brings it back.</>
        : <>Stops and removes every service in {env.name} with its volumes and data, and its shared variables. This can't be undone.</>,
      run: async () => {
        if (env.preview) await api.deletePreview(project, env.preview.number);
        else await api.deleteEnvironment(project, env.name, true);
        await qc.invalidateQueries({ queryKey: ["project", project] });
      },
    });
    if (ok) {
      toast({ title: env.preview ? `Removing ${env.name}` : `${env.name} deleted` });
      nav(`/p/${project}`);
    }
  };
  if (based.length) return null;
  return <button type="button" className="btn" onClick={go}>{env.preview ? "Remove preview…" : "Delete environment…"}</button>;
}

function NewEnvironmentDialog({ project, envs, current, onClose }: { project: string; envs: Environment[]; current: string; onClose: () => void }) {
  const [name, setName] = useState("");
  const [from, setFrom] = useState(envs.some((e) => e.name === current) ? current : "");
  const [deploy, setDeploy] = useState(true);
  const [sending, setSending] = useState(false);
  const platform = useQuery({ queryKey: ["platform"], queryFn: api.platform, enabled: !!from }).data;
  const qc = useQueryClient();
  const nav = useNavigate();
  const toast = useToast();
  const submit = async () => {
    if (sending) return;
    setSending(true);
    try {
      const e = from
        ? (await api.cloneEnvironment(project, { name, from, deploy })).environment
        : await api.createEnvironment(project, name);
      await qc.invalidateQueries({ queryKey: ["project", project] });
      onClose();
      nav(`/p/${project}/${e.name}`);
    } catch (err) {
      toast({ ...describeError(err), bad: true });
      setSending(false);
    }
  };
  return (
    <Dialog
      title="New environment"
      onClose={onClose}
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>Cancel</button>
          <button type="button" className="btn primary" disabled={!name || sending} onClick={submit}>
            {sending ? <><span className="spinner" /> Creating…</> : from ? `Copy ${from}` : "Create environment"}
          </button>
        </>
      }
    >
      <label className="field">
        <span>Name</span>
        <input className="input" autoFocus value={name} placeholder="staging" onChange={(e) => setName(e.target.value.toLowerCase())}
          onKeyDown={(e) => e.key === "Enter" && name && submit()} />
        <small>Services in an environment reach each other by name, and nothing else can.</small>
      </label>
      <label className="field">
        <span>Start from</span>
        <select className="select" value={from} onChange={(e) => setFrom(e.target.value)}>
          <option value="">Nothing (empty environment)</option>
          {envs.map((e) => <option key={e.id} value={e.name}>A copy of {e.name}</option>)}
        </select>
        {from && (
          <small>
            Copies every service's settings and {from}'s shared variables; databases and volumes start empty.
            {platform?.domain
              ? <> Domains become generated addresses under <span className="mono">{platform.domain}</span>, and variables that mention them follow.</>
              : <> Custom domains are left out: set a platform domain in <Link to="/settings/domains">Settings → Domains</Link> to give copies their own addresses.</>}
          </small>
        )}
      </label>
      {from && <label className="check"><input type="checkbox" checked={deploy} onChange={(e) => setDeploy(e.target.checked)} /> Deploy everything right away</label>}
    </Dialog>
  );
}
