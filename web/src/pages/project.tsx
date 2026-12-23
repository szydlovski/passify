import { useState } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Environment, type Service } from "../api";
import { PreviewPill, ProjectPreviews } from "../previews";
import { NewServiceDialog } from "../newService";
import {
  ActionButton, ago, Crumbs, describeError, Dialog, Empty, Help, Icon, kindBadge, Menu,
  sourceLine, StatusDot, useConfirm, useActiveInView, useReadOnly, useTick, useToast, useWho,
} from "../ui";
import { OpsTable } from "./deployments";
import { ChangeList } from "../changes";
import { NeededInputs, ProjectVariables } from "../variables";
import { ProjectBackups } from "../serviceBackups";
import { fileLock, fileWhere, ManagedBadge, StackBar, TemplateDialog } from "../stack";
import { ProjectObserve } from "../observe";
import { useProject } from "../queries";
import { isGone, SkelPage, SkelRows, Waiting } from "../loading";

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
  // Old tab names (from links and bookmarks) open where that content lives now.
  const rawTab = params.get("tab") ?? "services";
  const tab = ({ traffic: "observe", deployments: "activity", backups: "settings" } as Record<string, string>)[rawTab] ?? rawTab;
  const [feed, setFeed] = useState<"deploys" | "changes">("deploys");
  const [q, setQ] = useState("");
  const [creating, setCreating] = useState(false);
  const [addingEnv, setAddingEnv] = useState(false);
  const [fromTemplate, setFromTemplate] = useState(false);
  const data = useProject(project);
  const ops = useQuery({ queryKey: ["ops", "project", project], queryFn: () => api.operations({ project, limit: 100 }), enabled: tab === "activity" && feed === "deploys" });
  const activity = useQuery({ queryKey: ["activity", project], queryFn: () => api.activity(project), enabled: tab === "activity" && feed === "changes" });
  const removeEnv = useDeleteEnvironment();
  const removeProject = useDeleteProject();
  const who = useWho();
  const readOnly = useReadOnly();
  const strip = useActiveInView(data.data ? tab : "");

  if (isGone(data.error)) return <Empty title="Project not found" action={<Link to="/projects">Back to projects</Link>} />;
  if (!data.data) {
    return (
      <>
        <div className="topbar"><Crumbs items={[{ label: "Projects", to: "/projects" }, { label: project }]} /></div>
        <div className="page-head"><h1>{project}</h1></div>
        {data.error ? <Waiting q={data} what="this project" /> : <SkelPage tabs={5} />}
      </>
    );
  }
  const p = data.data.project;
  if (env && !p.environments.some((e) => e.name === env)) {
    return <Empty title="Environment not found" action={<Link to={`/p/${p.name}`}>Back to {p.name}</Link>}>There is no {env} in {p.name}.</Empty>;
  }
  const envName = env ?? p.environments[0]?.name ?? "production";
  const all = data.data.services.filter((s) => s.environment === envName);
  const services = all.filter((s) => !q || (s.name + " " + sourceLine(s)).toLowerCase().includes(q.toLowerCase()));
  const running = all.filter((s) => s.status.state === "running").length;
  const pending = all.filter((s) => s.pendingChanges && !s.activeOperationId);
  const envOps = (ops.data ?? []).filter((o) => o.target.split(".")[1] === envName);
  const envActivity = (activity.data ?? []).filter((a) => a.environment === envName);
  const tabTo = (t: string) => (t === "services" ? "" : `?tab=${t}`);
  const current = p.environments.find((e) => e.name === envName);
  const lock = fileLock(current);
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
          <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
          <div className="seg" role="tablist" aria-label="Environment">
            {envTabs.map((e) => (
              <Link key={e.id} role="tab" aria-selected={e.name === envName} className={e.name === envName ? "on" : ""} to={`/p/${p.name}/${e.name}${tabTo(tab)}`}>
                {e.name}
              </Link>
            ))}
            <button type="button" className="ro-hide" onClick={() => setAddingEnv(true)} aria-label="Add environment" title="Add environment">
              <Icon name="plus" size={14} />
            </button>
          </div>
          <ManagedBadge env={current} />
          {current && p.environments.length > 1 && !p.environments.some((e) => e.baseEnvironmentId === current.id && e.preview) && (
            <Menu label="Environment actions" align="left" items={[
              { label: `New environment from ${envName}…`, onSelect: () => setAddingEnv(true) },
              "sep",
              { label: current.preview ? "Remove preview…" : `Delete ${envName}…`, danger: true, onSelect: () => removeEnv(p.name, current, data.data.services.some((s) => s.environment === envName && s.status.state === "unreachable")) },
            ]} />
          )}
          </div>
        </div>
        <div className="actions">
          <button type="button" className="btn primary" disabled={!!lock} onClick={() => setCreating(true)}
            title={lock ? `${envName} is managed by ${fileWhere(lock)}: add services in the file` : undefined}>
            New service
          </button>
        </div>
      </div>

      <nav ref={strip} className="tabs" aria-label="Project sections" style={{ marginBottom: 20 }}>
        {[["services", "Services"], ["variables", "Variables"], ["activity", "Activity"], ["observe", "Observe"],
          ...(previewCount || tab === "previews" ? [["previews", `Previews (${previewCount})`]] : []), ["settings", "Settings"]].map(([t, label]) => (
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
          {current?.stack && (current.stack.error || !current.stack.syncedAt) && <StackBar project={p.name} env={current} />}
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
              action={lock ? undefined : <button type="button" className="btn primary" onClick={() => setCreating(true)}>New service</button>}
            >
              {lock ? <>{envName} is managed by <span className="mono">{fileWhere(lock)}</span>: apply the file to create its services.</> : "Deploy an app from GitHub, a Docker image, a Compose stack or a database."}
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
                              <div className="svc-sub">{sourceLine(s)}{lock?.syncedAt && !lock.managed?.[s.name] && <span className="faint" title="passify.json doesn't name it: add it to the file to change it, or delete it"> · not in passify.json</span>}</div>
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

      {tab === "observe" && <ProjectObserve project={p.name} env={envName} services={data.data.services} />}
      {tab === "variables" && <fieldset className="lock-set" disabled={readOnly}><ProjectVariables project={p.name} env={envName} services={data.data.services} startFill={params.get("fill") === "1"} /></fieldset>}

      {tab === "activity" && (
        <section aria-label="Activity" style={{ display: "flex", flexDirection: "column", gap: 12 }}>
          <div className="seg" role="tablist" aria-label="Show" style={{ alignSelf: "flex-start" }}>
            <button type="button" role="tab" aria-selected={feed === "deploys"} className={feed === "deploys" ? "on" : ""} onClick={() => setFeed("deploys")}>Deploys</button>
            <button type="button" role="tab" aria-selected={feed === "changes"} className={feed === "changes" ? "on" : ""} onClick={() => setFeed("changes")}>Setting changes</button>
          </div>
          {feed === "deploys" && (!ops.data ? <Waiting q={ops} what="the deploys" skel={<SkelRows />} /> : envOps.length === 0
            ? <Empty title={`Nothing deployed in ${envName} yet`}>Deploys, restarts, stops and rollbacks show up here.</Empty>
            : <OpsTable ops={envOps} inProject />)}
          {feed === "changes" && (!activity.data ? <Waiting q={activity} what="the changes" skel={<SkelRows />} /> : envActivity.length === 0
            ? <Empty title="No changes yet">Saved changes to settings and variables show up here.</Empty>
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
                        {!a.deployed && <span className="pill warn" style={{ height: 20 }}>not deployed</span>}
                        <span title={`Revision ${a.revision}`}>{who(a.actor)} · {ago(a.createdAt)}</span>
                      </span>
                    </div>
                    {a.changes.length > 0 && <ChangeList changes={a.changes} compact />}
                  </div>
                ))}
              </div>
            ))}
        </section>
      )}

      {tab === "settings" && (
        <fieldset className="lock-set" disabled={readOnly}>
        <section aria-label="Project settings" style={{ display: "flex", flexDirection: "column", gap: 24 }}>
          {current && !current.preview && (
            <div>
              <div className="section-label" style={{ display: "flex", alignItems: "center", gap: 6 }}>
                Stack file
                <Help>A <span className="mono">passify.json</span> in a repository can describe every service in {envName}. Export one from what runs now, or follow one so pushes apply it.</Help>
              </div>
              <StackBar project={p.name} env={current} />
            </div>
          )}
          <div>
            <div className="section-label">Pull request previews</div>
            <div className="card" style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 12, flexWrap: "wrap", padding: "14px 20px" }}>
              <span className="muted">A copy of an environment for every pull request, on its own address.</span>
              <Link className="btn" to={`/p/${p.name}/${envName}?tab=previews`}>Set up previews</Link>
            </div>
          </div>
          <div>
            <div className="section-label">Backups</div>
            <ProjectBackups project={p.name} services={data.data.services} />
          </div>
          {current && p.environments.length > 1 && (
            <div>
              <div className="section-label">Environment</div>
              <div className="card" style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 12, flexWrap: "wrap", padding: "14px 20px" }}>
                <span className="muted">{current.preview ? "Removes this preview's services and data." : `Removes every service in ${envName} with its data and shared variables.`}</span>
                <button type="button" className="btn danger" onClick={() => removeEnv(p.name, current, data.data.services.some((s) => s.environment === envName && s.status.state === "unreachable"))}>{current.preview ? "Remove preview…" : `Delete ${envName}…`}</button>
              </div>
            </div>
          )}
          <div>
            <div className="section-label">Project</div>
            <div className="card" style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 12, flexWrap: "wrap", padding: "14px 20px" }}>
              <span className="muted">Removes {p.name} with every environment, service and their data.</span>
              <button type="button" className="btn danger" onClick={() => removeProject(p.name, data.data.services)}>Delete {p.name}…</button>
            </div>
          </div>
        </section>
        </fieldset>
      )}

      {creating && (
        <NewServiceDialog
          project={p.name}
          environment={envName}
          onClose={() => setCreating(false)}
          onCreated={(s) => nav(`/p/${s.project}/${s.environment}/${s.name}/deployments`)}
          onTemplate={() => { setCreating(false); setFromTemplate(true); }}
        />
      )}
      {fromTemplate && <TemplateDialog project={p.name} env={envName} onClose={() => setFromTemplate(false)} />}
      {addingEnv && <NewEnvironmentDialog project={p.name} envs={p.environments.filter((e) => !e.preview)} current={envName} onClose={() => setAddingEnv(false)} />}
    </>
  );
}

const AWAY = " Some of it is on a server that can't be reached: that part is removed when the server answers again.";

function useDeleteProject() {
  const ask = useConfirm();
  const qc = useQueryClient();
  const nav = useNavigate();
  const toast = useToast();
  return async (project: string, services: Service[]) => {
    const away = services.some((s) => s.status.state === "unreachable");
    const n = services.length;
    const ok = await ask({
      title: `Delete ${project}?`, confirmLabel: "Delete project", busyLabel: "Deleting", danger: true,
      body: <>Stops and removes {n === 1 ? "its service" : n ? <>all <b>{n} services</b></> : "its environments"} with their volumes and data, and its variables. This can't be undone.{away && AWAY}</>,
      run: async () => {
        await api.deleteProject(project, true, away);
        await qc.invalidateQueries({ queryKey: ["projects"] });
      },
    });
    if (ok) {
      toast({ title: n ? `Deleting ${project}` : `${project} deleted` });
      nav("/projects");
    }
  };
}

function useDeleteEnvironment() {
  const ask = useConfirm();
  const qc = useQueryClient();
  const nav = useNavigate();
  const toast = useToast();
  return async (project: string, env: Environment, away: boolean) => {
    const ok = await ask({
      title: `Delete ${env.name}?`, confirmLabel: env.preview ? "Remove preview" : "Delete environment", busyLabel: "Deleting", danger: true,
      body: env.preview
        ? <>Removes this preview's services, data and addresses. Pushing to the pull request again brings it back.</>
        : <>Stops and removes every service in {env.name} with its volumes and data, and its shared variables. This can't be undone.{away && AWAY}</>,
      run: async () => {
        if (env.preview) await api.deletePreview(project, env.preview.number);
        else await api.deleteEnvironment(project, env.name, true, away);
        await qc.invalidateQueries({ queryKey: ["project", project] });
      },
    });
    if (ok) {
      toast({ title: env.preview ? `Removing ${env.name}` : `${env.name} deleted` });
      nav(`/p/${project}`);
    }
  };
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
