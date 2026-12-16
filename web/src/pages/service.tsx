import { HealthStrip, ObserveTab, routed } from "../observe";
import { FromRepoNotice, useFileLock } from "../stack";
import { ServiceBackups, useBackups } from "../serviceBackups";
import { lazy, Suspense, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { Link, NavLink, useNavigate, useParams, useSearchParams } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, ApiError, streamLogs, tailLogs, type Builder, type Domain, type PgDatabase, type Plan, type Service, type Spec, type SpecFile, type Volume } from "../api";
import {
  ActionButton, ago, Crumbs, describeError, Dialog, Empty, Icon, isLocalHost, LogView, OpCard, OpState, opTitle,
  repoName, sourceLine, StatusPill, Steps, useConfirm, Menu, type MenuItem, BusyPill, useServiceAction, Help, useWho, useReadOnly, useDomainHref, useOperation, useTick, useToast,
  ENGINE, ENGINE_PORT,
} from "../ui";
import { versionOf } from "./project";
import { DNSPill, managedZone, TakeOver, useDNS } from "../dns";
import { EnvEditor } from "../envEditor";
import { VarTransferSheet } from "../serviceVarTransfer";
import { bytes } from "../metrics";
// xterm.js is large; load it only when a terminal is opened.
const TerminalTab = lazy(() => import("../terminal").then((m) => ({ default: m.TerminalTab })));
import { ChangeList } from "../changes";
import { BucketCard, BucketConnection, CronTab, LimitsCard, PortsCard, PreDeployCard, ServerCard } from "../serviceExtras";

// ---------- the draft ----------
// Settings live in one draft shared by the Domains, Variables, Volumes,
// Compose and Settings tabs, so edits on several tabs are reviewed and saved
// together from the floating bar.
// A row with platform set is the service's generated address (host "").
type DomainRow = Domain & { pathsText: string; platform?: boolean };
type Draft = Omit<Spec, "domains"> & { domains: DomainRow[] };

function toDraft(sp: Spec): Draft {
  return { ...structuredClone(sp), domains: (sp.domains ?? []).map((d) => ({ ...d, pathsText: (d.paths ?? []).join(", "), ...(d.host ? {} : { platform: true }) })) };
}

function fromDraft(d: Draft): Spec {
  const out: Spec = { ...d, domains: undefined };
  const domains = d.domains.filter((x) => x.platform || x.host.trim()).map(({ pathsText, platform, ...x }) => {
    const paths = pathsText.split(",").map((p) => p.trim()).filter(Boolean);
    const o: Domain = { ...x, host: platform ? "" : x.host.trim().toLowerCase(), port: Number(x.port) || 80 };
    if (platform) { delete o.proxied; delete o.https; }
    if (paths.length) o.paths = paths; else delete o.paths;
    return o;
  });
  if (domains.length) out.domains = domains; else delete out.domains;
  if (out.env && !Object.keys(out.env).length) delete out.env;
  if (out.git?.watchPaths) {
    const w = out.git.watchPaths.map((p) => p.trim()).filter(Boolean);
    out.git = { ...out.git, watchPaths: w.length ? w : undefined };
    if (!w.length) delete out.git.watchPaths;
  }
  if (out.volumes) {
    out.volumes = out.volumes.filter((v) => v.target.trim());
    if (!out.volumes.length) delete out.volumes;
  }
  if (out.files) {
    out.files = out.files.filter((f) => f.target.trim()).map((f) => {
      const o = { ...f, target: f.target.trim() };
      if (!o.secret) delete o.secret;
      if (!o.service) delete o.service;
      if (!o.mode) delete o.mode;
      return o;
    });
    if (!out.files.length) delete out.files;
  }
  if (out.database?.databases) {
    const dbs = out.database.databases.filter((d) => d.name.trim()).map((d) => {
      const o = { ...d, name: d.name.trim() };
      if (!o.user?.trim()) delete o.user;
      return o;
    });
    out.database = { ...out.database, databases: dbs.length ? dbs : undefined };
    if (!dbs.length) delete out.database.databases;
  }
  if (out.cron) {
    out.cron = out.cron.filter((j) => j.name.trim() || j.command.trim());
    if (!out.cron.length) delete out.cron;
  }
  if (out.ports) {
    out.ports = out.ports.filter((p) => p.port > 0).map((p) => {
      const o = { ...p };
      if (!o.public) delete o.public;
      if (!o.public6) delete o.public6;
      if (!o.target) delete o.target;
      return o;
    });
    if (!out.ports.length) delete out.ports;
  }
  if (out.build) {
    if (out.build.args && !Object.keys(out.build.args).length) delete out.build.args;
    if (out.build.secrets && !Object.keys(out.build.secrets).length) delete out.build.secrets;
  }
  return out;
}

// stable stringifies with sorted keys, so field order never counts as a change.
function stable(v: unknown): string {
  return JSON.stringify(v, (_, x) => (x && typeof x === "object" && !Array.isArray(x) ? Object.fromEntries(Object.entries(x).sort(([a], [b]) => a.localeCompare(b))) : x));
}

type Edit = { draft: Draft; set: (fn: (d: Draft) => Draft) => void; locked: boolean; dirty?: boolean };

// ---------- page ----------
// The page keeps what people use daily as tabs; everything set once lives
// under Settings, one section per former tab. Old tab URLs (domains, cron,
// volumes, …) open their Settings section, and traffic/metrics open Observe.
const SETTINGS_KEYS = ["settings", "general", "domains", "cron", "databases", "volumes", "compose", "backups", "advanced"];
const OBSERVE_KEYS = ["observe", "traffic", "metrics"];

export function ServicePage() {
  useTick();
  const { project = "", env = "", service = "", tab = "overview" } = useParams();
  const id = `${project}.${env}.${service}`;
  const q = useQuery({ queryKey: ["service", id], queryFn: () => api.service(id) });

  if (q.error) {
    const gone = q.error instanceof ApiError && q.error.status === 404;
    return (
      <Empty title={gone ? "Service not found" : "Could not load the service"} action={<Link to={`/p/${project}/${env}`}>Back to {project}</Link>}>
        {gone ? `There is no ${service} in ${project} / ${env}.` : describeError(q.error).title}
      </Empty>
    );
  }
  if (!q.data?.spec) return null;
  return <ServiceView s={q.data} tab={tab} />;
}

function ServiceView({ s, tab }: { s: Service; tab: string }) {
  const base = `/p/${s.project}/${s.environment}/${s.name}`;
  const stopped = s.desired === "stopped";
  const current = s.spec!;
  const nav = useNavigate();
  const act = useServiceAction();
  const backups = useBackups();

  const [draft, setDraft] = useState<Draft>(() => toDraft(current));
  const [reviewing, setReviewing] = useState(false);
  const baseRev = useRef(s.revision);
  const saved = useMemo(() => stable(fromDraft(toDraft(current))), [current]);
  const dirty = stable(fromDraft(draft)) !== saved;

  // A new revision (saved here, by an agent, or a rollback) replaces the
  // draft unless there are unsaved edits.
  useEffect(() => {
    if (s.revision !== baseRev.current && !dirty) {
      setDraft(toDraft(current));
      baseRev.current = s.revision;
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [s.revision]);

  const reset = () => { setDraft(toDraft(current)); baseRev.current = s.revision; };
  // An environment managed by its passify.json changes in the file: the
  // settings show read-only (the server refuses edits anyway).
  const lock = useFileLock(s);
  // Read-only sign-ins see the same settings, greyed out.
  const readOnly = useReadOnly();
  const locked = !!lock || readOnly;
  const edit: Edit = { draft, set: (fn) => setDraft((d) => fn(d)), locked, dirty };

  const hasBackups = s.kind === "compose" || !!backups.data?.apps.services.some((x) => x.serviceId === s.id);
  const shared = !!s.spec?.database?.shared;
  const sections: [string, string, boolean][] = [
    ["general", "General", true],
    ["domains", s.kind === "database" ? "Ports" : s.kind === "static" ? "Domains" : "Domains & ports", !shared],
    ["cron", "Cron jobs", s.kind === "app"],
    ["databases", "Databases", s.kind === "database"],
    ["volumes", "Volumes & files", s.kind !== "static" && !shared],
    ["compose", "Compose file", s.kind === "compose"],
    ["backups", "Backups", hasBackups],
    ["advanced", "Name & delete", true],
  ];
  const shown = sections.filter(([, , show]) => show);
  const section = tab === "settings" ? "general" : tab;
  const changed = (t: string) => {
    if (!dirty) return false;
    const a = fromDraft(draft), b = current;
    switch (t) {
      case "domains": return stable([a.domains, a.ports]) !== stable([b.domains, b.ports]);
      case "cron": return stable(a.cron) !== stable(b.cron);
      case "variables": return stable(a.env ?? {}) !== stable(b.env ?? {});
      case "volumes": return stable([a.volumes, a.files]) !== stable([b.volumes, b.files]);
      case "databases": return stable(a.database?.databases) !== stable(b.database?.databases);
      case "compose": return stable(a.compose) !== stable(b.compose);
      case "backups": case "advanced": return false;
      default: {
        const strip = (x: Spec) => stable({ ...x, domains: 0, ports: 0, cron: 0, env: 0, volumes: 0, files: 0, compose: 0, database: x.database ? { ...x.database, databases: 0 } : 0 });
        return strip(a) !== strip(b);
      }
    }
  };
  const settingsChanged = shown.some(([k]) => changed(k));

  const tabs: [string, string, boolean][] = [
    ["overview", "Overview", true],
    ["deployments", "Deployments", true],
    ["logs", "Logs", s.kind !== "static"],
    ["observe", "Observe", s.kind !== "bucket" || routed(s)],
    ["variables", "Variables", true],
    ["settings", "Settings", true],
  ];
  const activeTab = SETTINGS_KEYS.includes(tab) ? "settings" : OBSERVE_KEYS.includes(tab) ? "observe" : tab;
  const toOps = (op: { id: string }) => nav(`${base}/deployments?op=${op.id}`);
  const deployed = s.deployedRevision > 0;

  const menu: MenuItem[] = deployed ? [
    ...(s.kind !== "static" ? [{ label: "Restart", onSelect: () => act(s, { label: "Restart", run: () => api.action(s.id, "restart") }) }] : []),
    stopped
      ? { label: "Start", onSelect: () => act(s, { label: "Start", run: () => api.action(s.id, "start") }) }
      : { label: "Stop", onSelect: () => act(s, { label: "Stop", run: () => api.action(s.id, "stop"),
          confirm: { title: `Stop ${s.name}?`, body: s.kind === "static"
            ? <>Its domains answer “This service is stopped” until you start it again. Its builds are kept.</>
            : <>Its containers stop, and its domains answer “This service is stopped” until you start it again. Data in volumes is kept.</> } }) },
    ...(s.kind !== "database" ? [{ label: "Rebuild from scratch", onSelect: () => act(s, { label: "Rebuild", run: () => api.rebuild(s.id), onStarted: toOps,
      confirm: { title: `Rebuild ${s.name}?`, body: <>{s.spec?.git || s.kind === "compose" ? "Build again with no cached layers and fresh base images." : "Pull the image again and replace the container."} It takes longer than a deploy; the running version keeps serving until the new one is ready.</> } }) }] : []),
    ...(!stopped && s.kind !== "static" ? [{ label: "Open terminal", onSelect: () => nav(`${base}/terminal`) }] : []),
    "sep" as const,
    { label: "Delete…", danger: true, onSelect: () => nav(`${base}/advanced`) },
  ] : [{ label: "Delete…", danger: true, onSelect: () => nav(`${base}/advanced`) }];
  if (s.activeOperationId) for (const m of menu) if (m !== "sep" && m.label !== "Open terminal" && m.label !== "Delete…") { m.disabled = true; m.title = "Another operation is running"; }

  const first = s.urls?.[0];
  return (
    <>
      <div className="topbar">
        <Crumbs items={[
          { label: "Projects", to: "/projects" },
          { label: s.project, to: `/p/${s.project}` },
          { label: s.environment, to: `/p/${s.project}/${s.environment}` },
          { label: s.name },
        ]} />
      </div>

      <div className="page-head">
        <div style={{ display: "flex", flexDirection: "column", gap: 8, minWidth: 0 }}>
          <div className="title-row">
            <h1>{s.name}</h1>
            <StatusPill s={s} />
          </div>
          <div className="muted" style={{ fontSize: 13, display: "flex", gap: 8, flexWrap: "wrap", alignItems: "center" }}>
            {first && <><a href={first} target="_blank" rel="noreferrer" style={{ display: "inline-flex", gap: 4, alignItems: "center" }}>{first.replace(/^https?:\/\//, "")} <Icon name="external" size={12} /></a><span className="faint">·</span></>}
            <span className="mono" style={{ fontSize: 12 }}>{sourceLine(s)}{(s.kind === "database" || s.spec?.git) && ` · ${versionOf(s)}`}</span>
            {!deployed && <><span className="faint">·</span><span>not deployed</span></>}
          </div>
        </div>
        <div className="actions">
          <BusyPill s={s} />
          <Menu items={menu} label={`More actions for ${s.name}`} />
          <DeployButton s={s} />
        </div>
      </div>

      {s.pendingChanges && !s.activeOperationId && (
        <div className="notice" style={{ flexDirection: "row", alignItems: "center", justifyContent: "space-between", flexWrap: "wrap" }}>
          <div className="notice-title">Saved changes waiting to deploy</div>
          <ActionButton label="Deploy changes" busyLabel="Deploying" kind="deploy" variant="warn sm" service={s} run={() => api.action(s.id, "deploy")} onStarted={toOps} />
        </div>
      )}

      <nav className="tabs" aria-label="Service sections">
        {tabs.filter(([, , show]) => show).map(([k, label]) => (
          <NavLink key={k} to={k === "overview" ? base : `${base}/${k}`} end className={() => (activeTab === k ? "active" : "")}>
            {label}{(k === "variables" ? changed("variables") : k === "settings" && settingsChanged) && <span className="tab-dot" title="Unsaved changes" />}
          </NavLink>
        ))}
      </nav>

      <div className="tab-body">
        {(activeTab === "settings" || tab === "variables") && <FromRepoNotice s={s} />}
        {tab === "overview" && <Overview s={s} />}
        {tab === "deployments" && <DeploymentsTab s={s} />}
        {tab === "logs" && <LogsTab s={s} />}
        {activeTab === "observe" && <ObserveTab s={s} />}
        {tab === "terminal" && <Suspense fallback={<div className="muted"><span className="spinner" /> Loading terminal…</div>}><TerminalTab s={s} /></Suspense>}
        {tab === "variables" && <fieldset className="lock-set" disabled={locked}><VariablesTab s={s} e={edit} /></fieldset>}
        {activeTab === "settings" && (
          <div className="section-layout svc-settings">
            <nav className="section-nav" aria-label="Settings sections">
              {shown.map(([k, label]) => (
                <Link key={k} to={k === "general" ? `${base}/settings` : `${base}/${k}`} className={"section-item" + (section === k ? " active" : "")} aria-current={section === k ? "page" : undefined}>
                  <span>{label}</span>{changed(k) && <span className="tab-dot" title="Unsaved changes" />}
                </Link>
              ))}
            </nav>
            <div className="section-body">
              <fieldset className="lock-set" disabled={locked}>
                {section === "general" && <SettingsTab s={s} e={edit} />}
                {section === "domains" && <DomainsTab s={s} e={edit} />}
                {section === "volumes" && <VolumesTab s={s} e={edit} />}
                {section === "databases" && <DatabasesTab s={s} e={edit} />}
                {section === "compose" && <ComposeTab s={s} e={edit} />}
              </fieldset>
              {section === "cron" && <CronTab s={s} locked={locked} value={draft.cron ?? []} onChange={(cron) => edit.set((d) => ({ ...d, cron }))} />}
              <fieldset className="lock-set" disabled={readOnly}>
                {section === "backups" && <ServiceBackups s={s} />}
                {section === "advanced" && <AdvancedTab s={s} e={edit} lock={lock} />}
              </fieldset>
            </div>
          </div>
        )}
      </div>

      {dirty && (
        <div className="save-bar" role="region" aria-label="Unsaved changes">
          <span><span className="tab-dot" /> Unsaved changes{" "}
            <span className="muted">· {[...(changed("variables") ? ["Variables"] : []), ...shown.filter(([k]) => changed(k)).map(([, l]) => l)].join(", ")}</span>
          </span>
          <span style={{ display: "flex", gap: 8 }}>
            <button type="button" className="btn sm" onClick={reset}>Discard</button>
            <button type="button" className="btn sm primary" onClick={() => setReviewing(true)}>Review & save</button>
          </span>
        </div>
      )}
      {reviewing && (
        <ReviewDialog s={s} spec={fromDraft(draft)} baseRev={baseRev.current} onClose={() => setReviewing(false)}
          onSaved={(svc) => { baseRev.current = svc.revision; setDraft(toDraft(svc.spec!)); setReviewing(false); }} />
      )}
    </>
  );
}

function AdvancedTab({ s, e, lock }: { s: Service; e: Edit; lock: ReturnType<typeof useFileLock> }) {
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16, maxWidth: 860 }}>
      <fieldset className="lock-set" disabled={!!lock} style={{ display: "flex", flexDirection: "column", gap: 16 }}>
        <RenameCard s={s} />
        <JsonCard e={e} />
      </fieldset>
      {/* A service the file doesn't name can still be deleted; one it names leaves the file first. */}
      <fieldset className="lock-set" disabled={!!lock?.named}>
        <DangerZone s={s} />
      </fieldset>
    </div>
  );
}

function DeployButton({ s }: { s: Service }) {
  const nav = useNavigate();
  return (
    <ActionButton label="Deploy" busyLabel="Deploying" kind="deploy" variant="primary" service={s}
      run={() => api.action(s.id, "deploy")}
      onStarted={(op) => nav(`/p/${s.project}/${s.environment}/${s.name}/deployments?op=${op.id}`)} />
  );
}

// ---------- review ----------
function ReviewDialog({ s, spec, baseRev, onClose, onSaved }: {
  s: Service; spec: Spec; baseRev: number; onClose: () => void; onSaved: (s: Service) => void;
}) {
  const [plan, setPlan] = useState<Plan | null>(null);
  const [err, setErr] = useState<{ title: string; body?: string } | null>(null);
  const [saving, setSaving] = useState<"save" | "deploy" | null>(null);
  const toast = useToast();
  const nav = useNavigate();

  useEffect(() => {
    api.plan(s.id, spec).then(setPlan).catch((e) => setErr(describeError(e)));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const save = async (deploy: boolean) => {
    if (saving) return;
    setSaving(deploy ? "deploy" : "save");
    try {
      const res = await api.putSpec(s.id, spec, baseRev, deploy);
      toast({ title: deploy ? `Saved r${res.service.revision}, deploying` : `Saved r${res.service.revision}` });
      onSaved(res.service);
      if (res.operation) nav(`/p/${s.project}/${s.environment}/${s.name}/deployments?op=${res.operation.id}`);
    } catch (e) {
      setErr(describeError(e));
      setSaving(null);
    }
  };

  const effect = plan?.effect;
  const neverDeployed = s.deployedRevision === 0;
  const deployLabel = effect === "routes" ? "Save & update routes" : "Save & deploy";
  return (
    <Dialog title="Review changes" onClose={() => !saving && onClose()} footer={
      <>
        <button type="button" className="btn" onClick={onClose} disabled={!!saving}>Keep editing</button>
        {effect !== "none" && !neverDeployed && (
          <button type="button" className="btn" disabled={!plan || !!saving} onClick={() => save(false)}>
            {saving === "save" ? <><span className="spinner" /> Saving…</> : "Save only"}
          </button>
        )}
        <button type="button" className="btn primary" disabled={!plan || !!saving || (effect !== "none" && !!s.activeOperationId && !neverDeployed)}
          onClick={() => save(effect !== "none" && !neverDeployed)}>
          {saving === "deploy" ? <><span className="spinner" /> Saving…</> : effect === "none" || neverDeployed ? "Save" : deployLabel}
        </button>
      </>
    }>
      {!plan && !err && <div className="muted"><span className="spinner" /> Working out what changes…</div>}
      {err && <div className="error-box" style={{ whiteSpace: "pre-line" }}><b>{err.title}</b>{err.body && <div>{err.body}</div>}</div>}
      {plan && (
        <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
          <div style={{ fontSize: 14 }}>{plan.summary}</div>
          {plan.warnings?.map((w) => <div key={w} className="notice" style={{ fontSize: 13, display: "block", padding: "10px 14px" }}><b>{/Cloudflare|DNS zone/.test(w) ? "Domain won't reach this server." : "Data stays behind."}</b> {w}</div>)}
          {plan.changes.length > 0 && <ChangeList changes={plan.changes} />}
          <div className="muted" style={{ fontSize: 12 }}>
            {effect === "routes" ? (s.kind === "static" ? "Only routing changes: the same build keeps serving." : "Only routing changes: containers keep running.") :
              effect === "rebuild" ? (s.kind === "static" ? "Deploying builds the site again, then switches to it at once." : "Deploying builds a new image, then swaps containers with no downtime.") :
                effect === "redeploy" ? "Deploying starts new containers with these settings, then retires the old ones." :
                  "Nothing to deploy."}
            {s.activeOperationId && effect !== "none" && " Another operation is running: you can save now and deploy when it finishes."}
            {" "}Saved settings become revision r{s.revision + 1}; any revision can be rolled back.
          </div>
        </div>
      )}
    </Dialog>
  );
}

// ---------- overview ----------
// The overview answers "is it healthy, and what is it doing": the last 24
// hours, recent output and the last operation. Configuration lives under
// Settings, where it is edited.
function Overview({ s }: { s: Service }) {
  const ops = useQuery({ queryKey: ["ops", "service", s.id], queryFn: () => api.operations({ service: s.id, limit: 1 }) });
  const latest = useOperation(s.activeOperationId ?? ops.data?.[0]?.id).data;
  const toast = useToast();
  const href = useDomainHref();
  const hooks = useQuery({ queryKey: ["github"], queryFn: api.github }).data?.webhooks;
  const jobs = useQuery({ queryKey: ["service", s.id, "jobs"], queryFn: () => api.jobs(s.id), enabled: (s.spec?.cron?.length ?? 0) > 0 && s.deployedRevision > 0 });
  const sp = s.spec!;
  const copy = (text: string) => navigator.clipboard.writeText(text).then(() => toast({ title: "Copied" }));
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

// ---------- deployments ----------
function DeploymentsTab({ s }: { s: Service }) {
  const [params, setParams] = useSearchParams();
  const ops = useQuery({ queryKey: ["ops", "service", s.id, "all"], queryFn: () => api.operations({ service: s.id, limit: 50 }) });
  const revs = useQuery({ queryKey: ["service", s.id, "revisions"], queryFn: () => api.revisions(s.id) });
  const deps = useQuery({ queryKey: ["service", s.id, "deployments", s.deployedRevision, s.liveImage], queryFn: () => api.deployments(s.id) });
  const selected = params.get("op") ?? s.activeOperationId ?? ops.data?.[0]?.id;
  const op = useOperation(selected).data;
  const toast = useToast();
  const nav = useNavigate();
  const who = useWho();

  if (ops.data?.length === 0) return <Empty title="No deployments yet" action={<DeployButton s={s} />} />;

  return (
    <div className="columns">
      <div className="col-main">
        {op && (
          <>
            <div className="card card-pad">
              <div className="card-head">
                <div>
                  <div className="card-title">{opTitle(op)}</div>
                  <div className="muted" style={{ fontSize: 13 }}>{who(op.actor)} · {ago(op.createdAt)} · <OpState op={op} /></div>
                </div>
                {op.state === "running" && (
                  <button type="button" className="btn sm danger" onClick={() => api.cancel(op.id).catch((e) => toast({ ...describeError(e), bad: true }))}>
                    Cancel
                  </button>
                )}
              </div>
              <Steps op={op} />
              {op.error && <div className="error-box"><b>Failed:</b> {op.error}</div>}
            </div>
            <LogView opId={op.id} live={op.state === "running"} />
          </>
        )}
      </div>
      <aside className="col-side">
        <div className="section-label">Operations</div>
        <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
          {(ops.data ?? []).map((o) => (
            <button key={o.id} type="button" className="op-row" style={{ textAlign: "left", cursor: "pointer", borderColor: o.id === selected ? "var(--line-2)" : undefined, background: o.id === selected ? "var(--surface-3)" : undefined }}
              onClick={() => setParams({ op: o.id })}>
              <div className="top"><span style={{ fontWeight: 500 }}>{opTitle(o)}</span><OpState op={o} /></div>
              <div className="meta">{who(o.actor)} · {ago(o.createdAt)}</div>
            </button>
          ))}
        </div>
        {deps.data && deps.data.deployments.length > 1 ? (
          <>
            <div className="section-label" style={{ marginTop: 8 }}>Deployments</div>
            {deps.data.deployments.map((d) => (
              <div key={d.id} className="op-row" style={{ flexDirection: "row", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
                <div style={{ minWidth: 0 }}>
                  <div style={{ fontWeight: 500, fontSize: 13 }}>
                    r{d.revision}{d.commit && <span className="mono muted"> · {d.commit}</span>}{" "}
                    {d.live && <span className="pill ok" style={{ height: 20 }}>live</span>}
                  </div>
                  <div className="meta">{who(d.actor)} · {ago(d.createdAt)}</div>
                </div>
                {!d.live && (
                  <ActionButton label="Roll back" busyLabel="Rolling back" kind="rollback" variant="sm" service={s}
                    confirm={{
                      title: `Roll back to r${d.revision}${d.commit ? ` (${d.commit})` : ""}?`,
                      body: d.instant
                        ? <>Its build is still on the server, so nothing is fetched or built: {s.kind === "static" ? "the site switches at once" : "it starts in seconds"}. The settings from r{d.revision} come back as a new revision, so this can be undone.</>
                        : <>Its build is gone, so it is built again{s.spec?.git ? ` from the current ${s.spec.git.branch}` : ""}. The settings from r{d.revision} come back as a new revision, so this can be undone.</>,
                    }}
                    run={() => api.rollback(s.id, { deployment: d.id })}
                    onStarted={(o) => nav(`?op=${o.id}`)} />
                )}
              </div>
            ))}
          </>
        ) : revs.data && revs.data.revisions.length > 1 && (
          <>
            <div className="section-label" style={{ marginTop: 8 }}>Revisions</div>
            {revs.data.revisions.map((r) => (
              <div key={r.revision} className="op-row" style={{ flexDirection: "row", alignItems: "center", justifyContent: "space-between" }}>
                <div>
                  <div style={{ fontWeight: 500, fontSize: 13 }}>
                    r{r.revision}{" "}
                    {r.revision === revs.data!.deployed && <span className="pill ok" style={{ height: 20 }}>live</span>}
                  </div>
                  <div className="meta">{who(r.actor)} · {ago(r.createdAt)}</div>
                </div>
                {r.revision !== revs.data!.deployed && (
                  <ActionButton label="Roll back" busyLabel="Rolling back" kind="rollback" variant="sm" service={s}
                    confirm={{ title: `Roll back to r${r.revision}?`, body: <>Deploys the settings from r{r.revision} again as a new revision, so this rollback can itself be undone.{r.instant ? " Its build is still on the server, so nothing is rebuilt." : ""}</> }}
                    run={() => api.rollback(s.id, { revision: r.revision })}
                    onStarted={(o) => nav(`?op=${o.id}`)} />
                )}
              </div>
            ))}
          </>
        )}
      </aside>
    </div>
  );
}

// ---------- container logs ----------
type Level = "error" | "warn" | "info" | "debug" | "";
const LEVEL_WORD = /\b(FATAL|PANIC|CRIT(?:ICAL)?|ERROR|ERR|WARN(?:ING)?|INFO|NOTICE|DEBUG|TRACE)\b/i;
function levelOf(text: string): Level {
  const json = text.match(/"(?:level|severity|lvl)"\s*:\s*"?(\w+)/i);
  const w = (json?.[1] ?? text.match(LEVEL_WORD)?.[1] ?? "").toUpperCase();
  if (/^(FATAL|PANIC|CRIT|CRITICAL|ERROR|ERR|50|60)$/.test(w)) return "error";
  if (/^(WARN|WARNING|40)$/.test(w)) return "warn";
  if (/^(DEBUG|TRACE|10|20)$/.test(w)) return "debug";
  if (/^(INFO|NOTICE|30)$/.test(w)) return "info";
  return "";
}

type LogLine = { ts?: string; src?: string; text: string; level: Level };
function parseLine(l: string): LogLine {
  let src: string | undefined;
  // compose: "web-1  | 2026-…Z message"
  const c = l.match(/^([\w.-]+)\s+\|\s?(.*)$/);
  if (c) { src = c[1]; l = c[2]; }
  const m = l.match(/^(\d{4}-\d\d-\d\dT(\d\d:\d\d:\d\d)\S*) (.*)$/);
  const text = m ? m[3] : l;
  return { ts: m?.[2], src, text, level: levelOf(text) };
}

function LogsTab({ s }: { s: Service }) {
  const integ = useQuery({ queryKey: ["logs-integration"], queryFn: api.logsIntegration, staleTime: 60_000 });
  const [mode, setMode] = useState<"live" | "history">("live");
  const switcher = integ.data?.configured ? (
    <div className="seg sm" role="tablist" aria-label="Logs">
      <button type="button" className={mode === "live" ? "on" : ""} onClick={() => setMode("live")}>Live</button>
      <button type="button" className={mode === "history" ? "on" : ""} onClick={() => setMode("history")}>History</button>
    </div>
  ) : null;
  return mode === "history" && switcher ? <LogHistory s={s} switcher={switcher} /> : <LiveLogs s={s} switcher={switcher} />;
}

// LogHistory searches the log store set up under Integrations.
function LogHistory({ s, switcher }: { s: Service; switcher: React.ReactNode }) {
  const [since, setSince] = useState("24h");
  const [input, setInput] = useState("");
  const [q, setQ] = useState("");
  const res = useQuery({ queryKey: ["log-history", s.id, q, since], queryFn: () => api.logHistory(s.id, q, since) });
  const lines = res.data?.lines ?? [];
  const parts = [...new Set(lines.map((l) => l.part).filter(Boolean))] as string[];
  return (
    <div className="terminal">
      <div className="terminal-head">
        <span style={{ display: "flex", gap: 10, alignItems: "center" }}>{switcher}
          {res.error ? <span style={{ color: "var(--bad)" }}>● {describeError(res.error).title}</span> : res.isFetching ? <span className="muted"><span className="spinner" /> Searching…</span> : <span className="muted">{lines.length} line{lines.length === 1 ? "" : "s"}{lines.length >= 1000 ? " (newest 1000)" : ""}</span>}
        </span>
        <span style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
          <div className="seg sm" role="tablist" aria-label="Range">
            {["1h", "24h", "7d", "30d"].map((x) => <button key={x} type="button" className={since === x ? "on" : ""} onClick={() => setSince(x)}>{x}</button>)}
          </div>
          <form onSubmit={(e) => { e.preventDefault(); setQ(input.trim()); }}>
            <input className="input sm" placeholder="Search, then Enter" value={input} onChange={(e) => setInput(e.target.value)} style={{ width: 200 }} aria-label="Search log history" />
          </form>
          <button type="button" className="btn sm" onClick={() => res.refetch()}>Refresh</button>
        </span>
      </div>
      <div className="terminal-body log-body" style={{ maxHeight: "calc(100vh - 330px)", minHeight: 360 }}>
        {[...lines].reverse().map((l, i) => {
          const level = levelOf(l.message);
          return (
            <div key={i} className={"log-line " + level}>
              <span className="ts" title={l.time}>{new Date(l.time).toLocaleString([], { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", second: "2-digit" })} </span>
              {l.part && <span className={"src c" + (parts.indexOf(l.part) % 4)}>{l.part} </span>}
              {level && <span className={"lvl " + level}>{level === "error" ? "ERR" : level === "warn" ? "WRN" : level === "debug" ? "DBG" : "INF"}</span>}
              <span className="msg">{l.message}</span>
            </div>
          );
        })}
        {!res.isFetching && !res.error && lines.length === 0 && <div className="faint">{q ? "No lines match." : "Nothing stored for this range yet. History starts when log history was set up."}</div>}
      </div>
    </div>
  );
}

function LiveLogs({ s, switcher }: { s: Service; switcher: React.ReactNode }) {
  const [text, setText] = useState("");
  const [err, setErr] = useState<string | null>(null);
  const [paused, setPaused] = useState(false);
  const [min, setMin] = useState<"all" | "warn" | "error">("all");
  const [find, setFind] = useState("");
  const box = useRef<HTMLDivElement>(null);
  const buf = useRef("");
  const pausedRef = useRef(paused);
  pausedRef.current = paused;

  useEffect(() => {
    const ac = new AbortController();
    buf.current = "";
    setText("");
    setErr(null);
    streamLogs(s.id, 500, (chunk) => {
      buf.current = (buf.current + chunk).slice(-400_000);
      if (!pausedRef.current) setText(buf.current);
    }, ac.signal).catch((e) => {
      if (!ac.signal.aborted) setErr(describeError(e).title);
    });
    return () => ac.abort();
  }, [s.id, s.status.container]);

  useEffect(() => {
    if (!paused && box.current) box.current.scrollTop = box.current.scrollHeight;
  }, [text, paused, min, find]);

  const lines = useMemo(() => text.split("\n").map(parseLine).filter((l) => l.text.trim()), [text]);
  const counts = useMemo(() => ({ error: lines.filter((l) => l.level === "error").length, warn: lines.filter((l) => l.level === "warn").length }), [lines]);
  const shown = lines.filter((l) =>
    (min === "all" || l.level === "error" || (min === "warn" && l.level === "warn")) &&
    (!find || l.text.toLowerCase().includes(find.toLowerCase())));
  const srcs = useMemo(() => [...new Set(lines.map((l) => l.src).filter(Boolean))] as string[], [lines]);

  return (
    <div className="terminal">
      <div className="terminal-head">
        <span style={{ display: "flex", gap: 10, alignItems: "center" }}>{switcher}{err ? <span style={{ color: "var(--bad)" }}>● {err}</span> : paused ? "Paused" : <><span style={{ color: "var(--ok)" }}>●</span> Streaming · {s.status.container ?? s.name}</>}</span>
        <span style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
          <div className="seg sm" role="tablist" aria-label="Level">
            <button type="button" className={min === "all" ? "on" : ""} onClick={() => setMin("all")}>All</button>
            <button type="button" className={min === "warn" ? "on" : ""} onClick={() => setMin("warn")}>Warnings{counts.warn + counts.error ? ` · ${counts.warn + counts.error}` : ""}</button>
            <button type="button" className={min === "error" ? "on" : ""} onClick={() => setMin("error")}>Errors{counts.error ? ` · ${counts.error}` : ""}</button>
          </div>
          <input className="input sm" placeholder="Find" value={find} onChange={(e) => setFind(e.target.value)} style={{ width: 160 }} aria-label="Find in logs" />
          <button type="button" className="btn sm" onClick={() => { setPaused((p) => !p); if (paused) setText(buf.current); }}>{paused ? "Resume" : "Pause"}</button>
          <button type="button" className="btn sm" onClick={() => { buf.current = ""; setText(""); }}>Clear</button>
        </span>
      </div>
      <div className="terminal-body log-body" ref={box} style={{ maxHeight: "calc(100vh - 330px)", minHeight: 360 }}>
        {shown.map((l, i) => (
          <div key={i} className={"log-line " + l.level}>
            {l.ts && <span className="ts">{l.ts} </span>}
            {l.src && <span className={"src c" + (srcs.indexOf(l.src) % 4)}>{l.src} </span>}
            {l.level && <span className={"lvl " + l.level}>{l.level === "error" ? "ERR" : l.level === "warn" ? "WRN" : l.level === "debug" ? "DBG" : "INF"}</span>}
            <span className="msg">{l.text}</span>
          </div>
        ))}
        {lines.length > 0 && shown.length === 0 && <div className="faint">No lines match.</div>}
        {lines.length === 0 && !err && <div className="faint">Waiting for output…</div>}
      </div>
    </div>
  );
}

// ---------- domains ----------
function DomainsTab({ s, e }: { s: Service; e: Edit }) {
  const dns = useDNS().data;
  const certs = useQuery({
    queryKey: ["certificates"], queryFn: api.certificates, staleTime: 30_000,
    refetchInterval: (q) => Object.values(q.state.data ?? {}).some((c) => c.state === "issuing") ? 3000 : false,
  }).data;
  const href = useDomainHref();
  const savedHosts = new Set((s.spec?.domains ?? []).map((d) => d.host.toLowerCase()));
  const deployed = s.deployedRevision > 0;
  const rows = e.draft.domains;
  const set = (i: number, patch: Partial<DomainRow>) => e.set((d) => ({ ...d, domains: d.domains.map((x, j) => (j === i ? { ...x, ...patch } : x)) }));
  const add = (platform = false) => e.set((d) => ({ ...d, domains: [...d.domains, { host: "", port: d.domains[0]?.port ?? (s.kind === "bucket" ? 3902 : s.kind === "compose" || s.kind === "static" ? 80 : 3000), pathsText: "", target: d.domains[0]?.target, ...(platform ? { platform: true } : {}) }] }));
  const platform = useQuery({ queryKey: ["platform"], queryFn: api.platform, staleTime: 60_000 }).data?.domain ?? "";
  const generated = platform ? `${s.name}-${s.environment}-${s.project}.${platform}` : "";
  const hasPlatform = rows.some((d) => d.platform);
  const platformSaved = (s.spec?.domains ?? []).some((d) => !d.host);
  const aliases = (s.urls ?? []).filter((u) => platform && new URL(u).host.endsWith("." + platform) && !(platformSaved && new URL(u).host === generated));
  const ports = s.kind !== "static" && (
    <PortsCard s={s} value={e.draft.ports ?? []} saved={s.spec?.ports ?? []} onChange={(p) => e.set((d) => ({ ...d, ports: p }))} />
  );
  if (s.kind === "database") return <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>{ports}</div>;
  const portField = (d: DomainRow, i: number) => s.kind === "bucket" ? (
    <label className="field" style={{ flex: "1 1 140px" }}><span>Serves</span>
      <select className="select" value={d.port === 3902 ? 3902 : 3900} onChange={(ev) => set(i, { port: Number(ev.target.value) })}>
        <option value={3900}>S3 API</option>
        <option value={3902}>Public files (read-only)</option>
      </select></label>
  ) : s.kind !== "static" && (
    <label className="field" style={{ flex: "1 1 80px" }}><span>Port</span>
      <input className="input mono" value={String(d.port)} inputMode="numeric" onChange={(ev) => set(i, { port: Number(ev.target.value.replace(/\D/g, "")) })} /></label>
  );

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>
      <div className="muted" style={{ fontSize: 13, maxWidth: 760, lineHeight: 1.55 }}>
        {s.kind === "static" ? "Each domain serves the site's files." : "Each domain sends its traffic to a port of this service."} Passify's proxy gets an HTTPS certificate from Let's Encrypt and renews it.
        {dns && dns.connections.length > 0 ? " Domains in a connected Cloudflare zone get their DNS record from Passify too." : <> Connect Cloudflare in <Link to="/settings/network">Settings</Link> and Passify also creates the DNS records.</>}
      </div>
      {rows.length === 0 && (
        <Empty title="No domains" action={<div style={{ display: "flex", gap: 8 }}>
          <button type="button" className="btn primary" onClick={() => add()}>Add domain</button>
          {platform && <button type="button" className="btn" onClick={() => add(true)}>Use {generated.length > 40 ? "a platform address" : generated}</button>}
        </div>}>
          {s.kind === "app" ? <>Without one, {s.name} is a worker: it runs without a public address, and other services in {s.environment} reach it at <span className="mono">{s.name}</span>.</> :
            <>Without one, {s.name} is only reachable by other services in {s.environment}, at <span className="mono">{s.name}</span>.</>}
        </Empty>
      )}
      {rows.map((d, i) => {
        if (d.platform) {
          return (
            <div key={i} className="card card-pad domain-card">
              <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
                <label className="field" style={{ flex: "3 1 220px" }}><span>Platform address</span>
                  <input className="input mono" value={generated || "set a platform domain in Settings → Server"} disabled /></label>
                <label className="field" style={{ flex: "2 1 140px" }}><span>Paths</span>
                  <input className="input mono" value={d.pathsText} onChange={(ev) => set(i, { pathsText: ev.target.value })} placeholder="/ (everything)" /></label>
                {s.kind === "compose" && (
                  <label className="field" style={{ flex: "1 1 110px" }}><span>Compose service</span>
                    <input className="input mono" value={d.target ?? ""} onChange={(ev) => set(i, { target: ev.target.value || undefined })} /></label>
                )}
                {portField(d, i)}
                <button type="button" className="icon-btn" style={{ marginBottom: 5 }} aria-label="Remove platform address" title="Remove"
                  onClick={() => e.set((x) => ({ ...x, domains: x.domains.filter((_, j) => j !== i) }))}><Icon name="x" size={15} /></button>
              </div>
              <div className="muted" style={{ fontSize: 12 }}>
                Covered by the platform domain's wildcard record and certificate, so there's nothing to set up.
                {s.deployedRevision > 0 && generated && platformSaved && <> Open <a href={`https://${generated}`} target="_blank" rel="noreferrer">https://{generated}</a></>}
              </div>
            </div>
          );
        }
        const host = d.host.trim().toLowerCase();
        const zone = host ? managedZone(dns, host) : null;
        const h = dns?.hosts.find((x) => x.host === host);
        const cert = certs?.[host];
        const isSaved = savedHosts.has(host);
        return (
          <div key={i} className="card card-pad domain-card">
            <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
              <label className="field" style={{ flex: "3 1 220px" }}><span>Domain</span>
                <input className="input" value={d.host} onChange={(ev) => set(i, { host: ev.target.value })} placeholder="app.example.com" autoFocus={!d.host} /></label>
              <label className="field" style={{ flex: "2 1 140px" }}><span>Paths</span>
                <input className="input mono" value={d.pathsText} onChange={(ev) => set(i, { pathsText: ev.target.value })} placeholder="/ (everything)" /></label>
              {s.kind === "compose" && (
                <label className="field" style={{ flex: "1 1 110px" }}><span>Compose service</span>
                  <input className="input mono" value={d.target ?? ""} onChange={(ev) => set(i, { target: ev.target.value || undefined })} /></label>
              )}
              {portField(d, i)}
              <button type="button" className="icon-btn" style={{ marginBottom: 5 }} aria-label={`Remove ${d.host || "domain"}`} title="Remove"
                onClick={() => e.set((x) => ({ ...x, domains: x.domains.filter((_, j) => j !== i) }))}><Icon name="x" size={15} /></button>
            </div>
            <div className="row" style={{ gap: 18, flexWrap: "wrap" }}>
              <label className="check"><input type="checkbox" checked={d.https !== false} onChange={(ev) => set(i, { https: ev.target.checked ? undefined : false })} /> HTTPS</label>
              {zone && (
                <label className="check" title="Send traffic through Cloudflare's proxy (orange cloud). Leave off unless you want Cloudflare's CDN or protection.">
                  <input type="checkbox" checked={!!d.proxied} onChange={(ev) => set(i, { proxied: ev.target.checked || undefined })} /> Through Cloudflare's proxy
                </label>
              )}
            </div>

            {host && (
              <div className="domain-status">
                <StatusLine icon="cloud" title="DNS">
                  {isLocalHost(host) ? <>No DNS needed: <span className="mono">.localhost</span> names reach this computer.</> :
                    zone ? (
                      <>
                        Managed by Passify through <b>{zone.connection}</b> (zone <span className="mono">{zone.zone}</span>).{" "}
                        {!isSaved ? "The record is created when you save and deploy." :
                          h ? <><DNSPill h={h} /> <span className="muted">{h.state === "ok" || h.state === "created" || h.state === "updated" ? "" : h.message}</span> <TakeOver h={h} /></> : "Checked on the next sync."}
                      </>
                    ) : (
                      <>You manage this record: point <span className="mono">{host}</span> at this server{dns?.address.ipv4 ? <> (<span className="mono">{dns.address.ipv4}</span>)</> : ""}.{" "}
                        {dns && dns.connections.length === 0 && <Link to="/settings/network">Connect Cloudflare</Link>}</>
                    )}
                </StatusLine>
                <StatusLine icon="lock" title="Certificate">
                  {d.https === false ? "None: served over plain HTTP." :
                    isLocalHost(host) ? "Caddy's local certificate authority (browsers will warn)." :
                      cert?.state === "issuing" ? <><span className="spinner" /> Getting it through the {zone?.zone ?? "domain's"} zone, about a minute…</> :
                      cert && Date.parse(cert.notAfter) > Date.now() ? (
                        <>{cert.issuer}{cert.staging ? " (staging)" : ""} · expires {new Date(cert.notAfter).toLocaleDateString()}{" "}
                          <span className="muted">({Math.round((Date.parse(cert.notAfter) - Date.now()) / 86_400_000)} days, renewed automatically about 30 days before)</span></>
                      ) : (
                        <>
                          {cert?.state === "error" ? <span style={{ color: "var(--warn)" }}>Couldn't get it through DNS: {cert.message}</span> :
                            !isSaved || !deployed ? "Requested from Let's Encrypt once this is saved and deployed." :
                              "Not issued yet. Let's Encrypt issues it once DNS points here and ports 80 and 443 are reachable."}
                          {zone && <> <GetCertificate host={host} again={cert?.state === "error"} /></>}
                        </>
                      )}
                </StatusLine>
                {isSaved && deployed && (
                  <StatusLine icon="external" title="Open">
                    <a href={href(host, (d.pathsText.split(",")[0] || "").trim(), d.https !== false)} target="_blank" rel="noreferrer">{href(host, (d.pathsText.split(",")[0] || "").trim(), d.https !== false)}</a>
                  </StatusLine>
                )}
              </div>
            )}
          </div>
        );
      })}
      {rows.length > 0 && (
        <div style={{ display: "flex", gap: 8 }}>
          <button type="button" className="btn sm" onClick={() => add()}><Icon name="plus" size={13} /> Add domain</button>
          {platform && !hasPlatform && <button type="button" className="btn sm" onClick={() => add(true)}><Icon name="plus" size={13} /> Add platform address</button>}
        </div>
      )}
      {aliases.length > 0 && (
        <div className="muted" style={{ fontSize: 12 }}>
          Also answers at {aliases.map((u, i) => <span key={u}>{i ? ", " : ""}<a href={u} target="_blank" rel="noreferrer">{u.replace(/^https?:\/\//, "")}</a></span>)}, the platform's copy of its custom domains.
        </div>
      )}
      {ports}
    </div>
  );
}

// GetCertificate gets a host's certificate through its connected zone, so a
// domain that is still live elsewhere can move here without an HTTPS gap.
function GetCertificate({ host, again }: { host: string; again: boolean }) {
  const qc = useQueryClient();
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const go = async () => {
    setBusy(true);
    try {
      await api.issueCertificate(host);
      await qc.invalidateQueries({ queryKey: ["certificates"] });
    } catch (err) {
      toast({ ...describeError(err), bad: true });
    }
    setBusy(false);
  };
  return (
    <button type="button" className="btn sm" disabled={busy} onClick={go}
      title="Passify proves the domain is yours with a DNS record, so this works before the domain points at this server.">
      {again ? "Try again" : "Get certificate now"}
    </button>
  );
}

function StatusLine({ icon, title, children }: { icon: string; title: string; children: React.ReactNode }) {
  return (
    <div className="status-line">
      <span className="status-icon"><Icon name={icon} size={14} /></span>
      <span className="status-title">{title}</span>
      <span className="status-text">{children}</span>
    </div>
  );
}

// ---------- variables ----------
function VariablesTab({ s, e }: { s: Service; e: Edit }) {
  const refs = useQuery({ queryKey: ["service", s.id, "refs", s.revision], queryFn: () => api.references(s.id) });
  const broken = (refs.data ?? []).filter((r) => !r.ok);
  const [transfer, setTransfer] = useState(false);
  const saved = Object.keys(s.spec?.env ?? {}).length;
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
      <div className="card card-pad">
        {saved > 0 && (
          <div style={{ display: "flex", justifyContent: "flex-end", marginBottom: -6 }}>
            <button type="button" className="btn sm" disabled={e.dirty} title={e.dirty ? "Save or discard your edits first" : undefined} onClick={() => setTransfer(true)}>Copy, move or promote…</button>
          </div>
        )}
        {transfer && <VarTransferSheet s={s} onClose={() => setTransfer(false)} />}
        <EnvEditor value={e.draft.env ?? {}} onChange={(env) => e.set((d) => ({ ...d, env }))}
          note={s.kind === "compose" ? "Written to a .env file next to the compose file, so ${NAME} references in it work." :
            s.kind === "database" ? "Passed to the database container, next to its own settings." :
              "Available to the app at runtime. Variables the build needs go under Settings → Build arguments."} />
        <div className="muted" style={{ fontSize: 12 }}>
          A value can point at a <Link to={`/p/${s.project}/${s.environment}?tab=variables`}>shared variable</Link> as <span className="mono">{"${{env.NAME}}"}</span>,
          or at another service: <span className="mono">{"${{db.url}}"}</span>, <span className="mono">{"${{api.host}}"}</span>. They're filled in at deploy time.
        </div>
      </div>
      {(refs.data?.length ?? 0) > 0 && (
        <div className="card table-wrap">
          <div className="card-head" style={{ padding: "14px 18px 0" }}>
            <div className="card-title">References</div>
            <span className={"pill " + (broken.length ? "bad" : "ok")}>{broken.length ? `${broken.length} broken` : "all resolve"}</span>
          </div>
          <table className="t">
            <thead><tr><th>Variable</th><th>Points at</th><th>State</th></tr></thead>
            <tbody>
              {refs.data!.map((r) => (
                <tr key={r.var + r.ref}>
                  <td className="mono" style={{ fontSize: 12.5 }}>{r.var}</td>
                  <td className="mono" style={{ fontSize: 12.5 }}>{`\${{${r.ref}}}`}</td>
                  <td style={{ fontSize: 13 }}>{r.ok ? <span style={{ color: "var(--ok)" }}>resolves</span> : <span style={{ color: "var(--bad)" }}>{r.err}</span>}</td>
                </tr>
              ))}
            </tbody>
          </table>
          <div className="muted" style={{ fontSize: 12, padding: "0 18px 14px" }}>Checked against the saved settings. A deploy with a broken reference stops before it changes anything.</div>
        </div>
      )}
    </div>
  );
}

// ---------- databases ----------

// SharedDatabase: a database and login on the shared Postgres server.
function SharedDatabase({ s, e, refRow }: { s: Service; e: Edit; refRow: (r: string, what: string) => ReactNode }) {
  const p = e.draft.database!;
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
      <div className="card card-pad">
        <div className="card-title" style={{ display: "flex", alignItems: "center", gap: 6 }}>Shared server
          <Help>This database lives on the one Postgres server Passify runs for all shared databases. Its login reaches only this database. The server's CPU, memory, version and restarts are shared with the other databases on it; pick a dedicated database for anything big or busy.</Help></div>
        <div className="kv2">
          <span>Engine</span><span>{ENGINE.postgres} {p.version.replace(/-alpine$/, "")}, shared</span>
          <span>Host</span><span className="mono">shared-postgres.internal:5432 <span className="muted">(inside {s.environment})</span></span>
          <span>Database</span><span className="mono">{p.database ?? "named when created"}</span>
          <span>Login</span><span className="mono">{p.user ?? "named when created"}</span>
        </div>
        {refRow(`${s.name}.url`, "connection URL for apps")}
      </div>
      <div className="card card-pad">
        <label className="field" style={{ maxWidth: 260 }}><span>Connection limit</span>
          <input className="input mono" value={p.connections ?? ""} placeholder="20" inputMode="numeric"
            onChange={(ev) => e.set((d) => ({ ...d, database: { ...d.database!, connections: Number(ev.target.value.replace(/\D/g, "")) || undefined } }))} />
          <small>How many connections this database's login may open at once, so one app can't take the whole server. Applies on the next deploy.</small></label>
      </div>
    </div>
  );
}
function DatabasesTab({ s, e }: { s: Service; e: Edit }) {
  const toast = useToast();
  const p = e.draft.database ?? { engine: "postgres" as const, version: "" };
  const dbs = p.databases ?? [];
  const redis = p.engine === "redis";
  const saved = new Set((s.spec?.database?.databases ?? []).map((d) => d.name));
  const setDb = (i: number, patch: Partial<PgDatabase>) =>
    e.set((d) => ({ ...d, database: { ...d.database!, databases: (d.database?.databases ?? []).map((x, j) => (j === i ? { ...x, ...patch } : x)) } }));
  const copy = (t: string) => { navigator.clipboard.writeText(t); toast({ title: "Copied", body: t }); };
  const refRow = (r: string, what: string) => (
    <span className="ref-row"><span className="mono">{`\${{${r}}}`}</span> <span className="muted">{what}</span>
      <button type="button" className="icon-btn" title="Copy" onClick={() => copy(`\${{${r}}}`)}><Icon name="copy" size={13} /></button></span>
  );
  if (p.shared) return <SharedDatabase s={s} e={e} refRow={refRow} />;
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
      <div className="card card-pad">
        <div className="card-title">Server</div>
        <div className="kv2">
          <span>Engine</span><span>{ENGINE[p.engine ?? "postgres"]} {p.version}</span>
          <span>Host</span><span className="mono">{s.name}:{ENGINE_PORT[p.engine ?? "postgres"]} <span className="muted">(inside {s.environment})</span></span>
          {redis ? null : <>
            <span>Admin user</span><span className="mono">{p.user ?? (p.engine === "postgres" ? "postgres" : "root")}</span>
            <span>Main database</span><span className="mono">{p.database ?? s.name.replace(/-/g, "_")}</span>
          </>}
        </div>
        {refRow(`${s.name}.url`, redis ? "connection URL" : "admin connection URL")}
      </div>
      {!redis && <div className="card card-pad">
        <div className="card-head">
          <div>
            <div className="card-title" style={{ display: "flex", alignItems: "center", gap: 6 }}>Databases
              <Help>Passify creates missing ones on every deploy and never drops one: removing it here only stops managing it.</Help></div>
            <div className="muted" style={{ fontSize: 13 }}>Each gets its own owner and generated password.</div>
          </div>
          <button type="button" className="btn sm" onClick={() => e.set((d) => ({ ...d, database: { ...d.database!, databases: [...(d.database?.databases ?? []), { name: "" }] } }))}>
            <Icon name="plus" size={13} /> Add database</button>
        </div>
        {dbs.length === 0 && <div className="muted" style={{ fontSize: 13 }}>Only the main database. Add one per app that shares this server.</div>}
        {dbs.map((d, i) => (
          <div key={i} className="db-row">
            <div className="row" style={{ alignItems: "flex-end" }}>
              <label className="field"><span>Database</span>
                <input className="input mono" value={d.name} placeholder="app" onChange={(ev) => setDb(i, { name: ev.target.value.toLowerCase().replace(/[^a-z0-9_]/g, "_") })} /></label>
              <label className="field"><span>Owner <span className="faint">(default: same name)</span></span>
                <input className="input mono" value={d.user ?? ""} placeholder={d.name || "app"} onChange={(ev) => setDb(i, { user: ev.target.value.toLowerCase().replace(/[^a-z0-9_]/g, "_") || undefined })} /></label>
              <button type="button" className="icon-btn" style={{ marginBottom: 5 }} aria-label="Remove database" title="Stop managing"
                onClick={() => e.set((x) => ({ ...x, database: { ...x.database!, databases: (x.database?.databases ?? []).filter((_, j) => j !== i) } }))}><Icon name="x" size={15} /></button>
            </div>
            {d.name && (saved.has(d.name)
              ? refRow(`${s.name}.${d.name}.url`, "connection URL for apps")
              : <span className="muted" style={{ fontSize: 12 }}>New: created with a generated password when you save and deploy.</span>)}
          </div>
        ))}
      </div>}
    </div>
  );
}

// ---------- volumes ----------
function VolumesTab({ s, e }: { s: Service; e: Edit }) {
  const key = ["service", s.id, "volumes", s.deployedRevision, s.status.state];
  const live = useQuery({ queryKey: key, queryFn: () => api.volumes(s.id) });
  // Sizes make Docker walk every volume, so they arrive separately.
  const sized = useQuery({ queryKey: [...key, "size"], queryFn: () => api.volumes(s.id, true), staleTime: 30_000, enabled: !!live.data?.length });
  const sizeOf = (name?: string) => sized.data?.find((m) => m.name === name)?.size ?? -1;
  const vols = e.draft.volumes ?? [];
  const editable = s.kind === "app";
  const setVol = (i: number, patch: Partial<Volume>) => e.set((d) => ({ ...d, volumes: (d.volumes ?? []).map((v, j) => (j === i ? { ...v, ...patch } : v)) }));

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
      <div className="card table-wrap">
        <div className="card-head" style={{ padding: "14px 18px 0" }}>
          <div className="card-title">Mounted now</div>
          <button type="button" className="btn sm" disabled={live.isFetching || sized.isFetching} onClick={() => { live.refetch(); sized.refetch(); }}>{sized.isFetching ? "Measuring…" : "Refresh"}</button>
        </div>
        {live.data && live.data.length === 0 ? (
          <div className="muted" style={{ padding: "10px 18px 18px", fontSize: 13 }}>
            {s.deployedRevision ? "No volumes: nothing this service writes survives a redeploy." : "Deploy the service to see its volumes."}
          </div>
        ) : (
          <table className="t">
            <thead><tr><th>Volume</th><th>Mounted at</th><th className="num">Size</th><th>Used by</th><th>Created</th></tr></thead>
            <tbody>
              {(live.data ?? []).map((m) => (
                <tr key={m.kind + (m.name ?? m.source) + m.target}>
                  <td>
                    {/[\/]files[\/]svc_[^\/]+[\/]r\d+[\/]/.test(m.source) ? (
                      <>
                        <span className="mono" style={{ color: "var(--text-strong)", fontSize: 12.5 }}>{m.source.split(/[\/]/).pop()!.replace(/^\d+-/, "")}</span>
                        <div className="faint" style={{ fontSize: 11 }}>file from Files below · read-only</div>
                      </>
                    ) : (
                      <>
                        <span className="mono" style={{ color: "var(--text-strong)", fontSize: 12.5 }}>{m.kind === "volume" ? m.name : m.source}</span>
                        <div className="faint" style={{ fontSize: 11 }}>{m.kind === "volume" ? "Docker volume" : "folder on the server"}{m.readOnly ? " · read-only" : ""}</div>
                      </>
                    )}
                  </td>
                  <td className="mono" style={{ fontSize: 12.5 }}>{m.target}</td>
                  <td className="num mono" style={{ fontSize: 12.5 }}>{m.kind !== "volume" ? "—" : sizeOf(m.name) >= 0 ? bytes(sizeOf(m.name)) : sized.isFetching ? <span className="spinner" /> : "—"}</td>
                  <td className="muted" style={{ fontSize: 13 }}>{m.usedBy.join(", ")}</td>
                  <td className="muted" style={{ fontSize: 13 }}>{m.createdAt ? ago(m.createdAt) : "—"}</td>
                </tr>
              ))}
              {live.isLoading && <tr><td colSpan={5} className="muted"><span className="spinner" /> Loading…</td></tr>}
            </tbody>
          </table>
        )}
      </div>

      <div className="card card-pad">
        <div className="card-head">
          <div className="card-title">Configured volumes</div>
          {editable && <button type="button" className="btn sm" onClick={() => e.set((d) => ({ ...d, volumes: [...(d.volumes ?? []), { name: "", target: "" }] }))}><Icon name="plus" size={13} /> Add volume</button>}
        </div>
        {s.kind === "database" && <div className="muted" style={{ fontSize: 13 }}>The database keeps its data in a volume Passify creates and names for it. Deleting the service keeps it unless you choose otherwise.</div>}
        {s.kind === "compose" && <div className="muted" style={{ fontSize: 13 }}>Volumes come from the compose file's <span className="mono">volumes:</span> sections. Named volumes are kept across deploys.</div>}
        {editable && vols.length === 0 && <div className="muted" style={{ fontSize: 13 }}>None. Add one for anything the app must keep across deploys, such as uploads or a SQLite file.</div>}
        {editable && vols.map((v, i) => (
          <div key={i} className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
            <label className="field" style={{ flex: "2 1 180px" }}><span>{v.source !== undefined && !v.name ? "Folder on the server" : "Volume name"}</span>
              <input className="input mono" value={v.name ?? v.source ?? ""} placeholder="uploads"
                onChange={(ev) => { const x = ev.target.value; setVol(i, x.startsWith("/") ? { source: x, name: undefined } : { name: x, source: undefined }); }} /></label>
            <label className="field" style={{ flex: "2 1 180px" }}><span>Mounted at</span>
              <input className="input mono" value={v.target} placeholder="/app/uploads" onChange={(ev) => setVol(i, { target: ev.target.value })} /></label>
            <label className="check" style={{ height: 38 }}><input type="checkbox" checked={!!v.readOnly} onChange={(ev) => setVol(i, { readOnly: ev.target.checked || undefined })} /> Read-only</label>
            <button type="button" className="icon-btn" style={{ marginBottom: 5 }} aria-label="Remove volume" title="Remove"
              onClick={() => e.set((d) => ({ ...d, volumes: (d.volumes ?? []).filter((_, j) => j !== i) }))}><Icon name="x" size={15} /></button>
          </div>
        ))}
        {editable && <small className="muted" style={{ fontSize: 12 }}>A name makes a Docker volume. A path starting with <span className="mono">/</span> mounts that folder of the server instead.</small>}
      </div>
      <FilesCard s={s} e={e} />
    </div>
  );
}

// FilesCard edits files Passify writes and mounts read-only: certificates,
// keys, small config files. Nothing has to be placed on the server by hand.
function FilesCard({ s, e }: { s: Service; e: Edit }) {
  const files = e.draft.files ?? [];
  const [shown, setShown] = useState<Set<number>>(new Set());
  const stacks = useQuery({ queryKey: ["service", s.id, "containers"], queryFn: () => api.containers(s.id), enabled: s.kind === "compose" });
  const setFile = (i: number, patch: Partial<SpecFile>) => e.set((d) => ({ ...d, files: (d.files ?? []).map((f, j) => (j === i ? { ...f, ...patch } : f)) }));
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Files</div>
          <div className="muted" style={{ fontSize: 13 }}>Written by Passify and mounted read-only on every deploy. Stored encrypted with the service's settings.</div>
        </div>
        <button type="button" className="btn sm" onClick={() => e.set((d) => ({ ...d, files: [...(d.files ?? []), { target: "", content: "" }] }))}><Icon name="plus" size={13} /> Add file</button>
      </div>
      {files.length === 0 && <div className="muted" style={{ fontSize: 13 }}>None. Use this for a CA certificate, a key, or a config file the image expects at a path.</div>}
      {files.map((f, i) => {
        const hidden = f.secret && !shown.has(i);
        return (
          <div key={i} className="file-row">
            <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
              <label className="field" style={{ flex: "3 1 240px" }}><span>Path in the container</span>
                <input className="input mono" value={f.target} placeholder="/etc/app/ca.pem" onChange={(ev) => setFile(i, { target: ev.target.value })} /></label>
              {s.kind === "compose" && (
                <label className="field" style={{ flex: "1 1 140px" }}><span>Compose service</span>
                  <input className="input mono" value={f.service ?? ""} placeholder="all" list={`svc-${s.id}`} onChange={(ev) => setFile(i, { service: ev.target.value || undefined })} />
                  <datalist id={`svc-${s.id}`}>{(stacks.data ?? []).map((c) => <option key={c} value={c} />)}</datalist></label>
              )}
              <label className="field" style={{ flex: "0 0 90px" }}><span>Mode</span>
                <input className="input mono" value={f.mode ?? ""} placeholder="0444" onChange={(ev) => setFile(i, { mode: ev.target.value || undefined })} /></label>
              <label className="check" style={{ height: 38 }}><input type="checkbox" checked={!!f.secret} onChange={(ev) => setFile(i, { secret: ev.target.checked || undefined })} /> Secret</label>
              <button type="button" className="icon-btn" style={{ marginBottom: 5 }} aria-label="Remove file" title="Remove"
                onClick={() => e.set((d) => ({ ...d, files: (d.files ?? []).filter((_, j) => j !== i) }))}><Icon name="x" size={15} /></button>
            </div>
            {hidden ? (
              <button type="button" className="btn sm" style={{ alignSelf: "flex-start" }} onClick={() => setShown((x) => new Set(x).add(i))}>
                <Icon name="eye" size={13} /> Show {f.content.split("\n").length} hidden lines</button>
            ) : (
              <textarea className="textarea mono code" rows={Math.min(14, Math.max(4, f.content.split("\n").length + 1))} value={f.content}
                spellCheck={false} aria-label={`Content of ${f.target || "file"}`} placeholder="Paste the file's content"
                onChange={(ev) => setFile(i, { content: ev.target.value })} />
            )}
          </div>
        );
      })}
    </div>
  );
}

// ---------- compose ----------
function ComposeTab({ s, e }: { s: Service; e: Edit }) {
  const file = useQuery({ queryKey: ["service", s.id, "compose", s.deployedRevision], queryFn: () => api.composeFile(s.id) });
  const hooks = useQuery({ queryKey: ["github"], queryFn: api.github }).data?.webhooks;
  const sp = s.spec!;
  const inline = e.draft.compose?.inline;
  const hostAccess = (
    <label className="check" title="Without this, a file that asks for privileged, cap_add, devices, host network/pid/ipc or bind mounts outside its folder is refused.">
      <input type="checkbox" checked={!!e.draft.compose?.host} onChange={(ev) => e.set((d) => ({ ...d, compose: { ...d.compose, host: ev.target.checked || undefined } }))} />
      Allow host access: whoever can change this file becomes root on the server
    </label>
  );

  if (inline !== undefined) {
    return (
      <div className="card card-pad">
        <div className="card-head">
          <div className="card-title">docker-compose.yml</div>
          <span className="muted" style={{ fontSize: 12 }}>Entered in Passify · {inline.split("\n").length} lines</span>
        </div>
        <textarea className="textarea mono code" rows={Math.min(36, Math.max(12, inline.split("\n").length + 2))} value={inline}
          spellCheck={false} aria-label="Compose file" onChange={(ev) => e.set((d) => ({ ...d, compose: { ...d.compose, inline: ev.target.value } }))}
          onKeyDown={(ev) => {
            if (ev.key !== "Tab") return;
            ev.preventDefault();
            const t = ev.currentTarget, a = t.selectionStart, b = t.selectionEnd;
            const v = t.value.slice(0, a) + "  " + t.value.slice(b);
            e.set((d) => ({ ...d, compose: { ...d.compose, inline: v } }));
            requestAnimationFrame(() => { t.selectionStart = t.selectionEnd = a + 2; });
          }} />
        <div className="muted" style={{ fontSize: 12 }}>
          Passify adds its own network and labels when it deploys; you don't need to. Use <span className="mono">{"${NAME}"}</span> for values from Variables.
        </div>
        {hostAccess}
      </div>
    );
  }

  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title" style={{ display: "flex", gap: 8, alignItems: "center" }}><Icon name="lock" size={14} /> {sp.compose?.path}</div>
          <div className="muted mono" style={{ fontSize: 12 }}>
            {repoName(sp.git?.repo)}@{sp.git?.branch}{file.data?.commit ? ` · deployed commit ${file.data.commit}` : ""}
          </div>
        </div>
      </div>
      {file.data?.content ? (
        <pre className="diff code" style={{ maxHeight: 560, overflow: "auto", margin: 0, whiteSpace: "pre" }}>{file.data.content}</pre>
      ) : (
        <div className="muted" style={{ fontSize: 13 }}>Deploy once to fetch the file from the repository.</div>
      )}
      <div className="muted" style={{ fontSize: 12 }}>
        This file lives in the repository, so it is read-only here. Change it there and push{sp.autoDeploy && hooks ? ": Passify deploys it automatically" : ", then deploy"}.
      </div>
      {hostAccess}
    </div>
  );
}

// ---------- settings ----------
function SettingsTab({ s, e }: { s: Service; e: Edit }) {
  const shared = !!s.spec?.database?.shared;
  const d = e.draft;
  const setGit = (patch: Partial<NonNullable<Spec["git"]>>) => e.set((x) => ({ ...x, git: { ...x.git!, ...patch } }));
  const setBuild = (patch: Partial<NonNullable<Spec["build"]>>) => e.set((x) => ({ ...x, build: { ...x.build, ...patch } }));
  const setHealth = (patch: Partial<NonNullable<Spec["health"]>>) => e.set((x) => {
    const h = { ...x.health, ...patch };
    for (const k of Object.keys(h) as (keyof typeof h)[]) if (h[k] === undefined || (h[k] as unknown) === "") delete h[k];
    return { ...x, health: Object.keys(h).length ? h : undefined };
  });

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16, maxWidth: 860 }}>
      <div className="card card-pad">
        <div className="card-title">Source</div>
        {d.git && (
          <>
            <div className="row" style={{ flexWrap: "wrap" }}>
              <label className="field" style={{ flex: "3 1 240px" }}><span>Repository</span>
                <input className="input mono" value={d.git.repo} onChange={(ev) => setGit({ repo: ev.target.value })} /></label>
              <label className="field" style={{ flex: "1 1 140px" }}><span>Branch</span>
                <input className="input mono" value={d.git.branch} onChange={(ev) => setGit({ branch: ev.target.value })} /></label>
            </div>
            <label className="check"><input type="checkbox" checked={!!d.autoDeploy} onChange={(ev) => e.set((x) => ({ ...x, autoDeploy: ev.target.checked || undefined }))} /> Deploy automatically when {d.git.branch || "the branch"} changes</label>
            <label className="field"><span>Only for changes in (optional)</span>
              <input className="input mono" value={(d.git.watchPaths ?? []).join(", ")} placeholder="apps/web/**, packages/**"
                onChange={(ev) => setGit({ watchPaths: ev.target.value ? ev.target.value.split(",").map((p) => p.trim()) : undefined })} />
              <small>For monorepos: pushes that touch none of these paths don't deploy.</small></label>
          </>
        )}
        {s.kind === "app" && !d.git && (
          <label className="field"><span>Image</span>
            <input className="input mono" value={d.image ?? ""} onChange={(ev) => e.set((x) => ({ ...x, image: ev.target.value }))} placeholder="ghcr.io/owner/app:latest" /></label>
        )}
        {s.kind === "database" && d.database?.shared && (
          <div className="muted" style={{ fontSize: 13 }}>
            {ENGINE.postgres} on the shared server, database <span className="mono">{d.database?.database}</span>. To move it to a server of its own, create a dedicated database and restore a backup of this one into it.
          </div>
        )}
        {s.kind === "database" && !d.database?.shared && (
          <div className="muted" style={{ fontSize: 13 }}>
            {ENGINE[d.database?.engine ?? "postgres"]} {d.database?.version}{d.database?.engine !== "redis" && <>, database <span className="mono">{d.database?.database ?? "app"}</span></>}. Changing the major version needs a dump and restore, so it isn't offered here.
          </div>
        )}
        {s.kind === "compose" && !d.git && <div className="muted" style={{ fontSize: 13 }}>Entered in Passify. Edit it under <Link to="../compose" relative="path">Compose file</Link>.</div>}
      </div>

      {d.git && (s.kind === "app" || s.kind === "static") && (
        <div className="card card-pad">
          <div className="card-title">Build</div>
          <div className="row" style={{ flexWrap: "wrap" }}>
            <label className="field" style={{ flex: "1 1 200px" }}><span>Builder</span>
              <select className="select" value={d.build?.builder ?? ""} onChange={(ev) => setBuild({ builder: (ev.target.value || undefined) as Builder | undefined })}>
                <option value="">Auto: Dockerfile if there is one, else Railpack</option>
                <option value="dockerfile">Dockerfile</option>
                <option value="railpack">Railpack (no Dockerfile needed)</option>
                {s.kind === "static" && <option value="none">None: publish the files as they are</option>}
              </select></label>
            <label className="field" style={{ flex: "1 1 160px" }}><span>Root directory</span>
              <input className="input mono" value={d.build?.context ?? ""} placeholder="." onChange={(ev) => setBuild({ context: ev.target.value || undefined })} />
              <small>{d.build?.builder === "dockerfile" ? "The build context." : "Where the app lives, for monorepos."}</small></label>
          </div>
          {d.build?.builder !== "railpack" && d.build?.builder !== "none" && (
            <div className="row" style={{ flexWrap: "wrap" }}>
              <label className="field" style={{ flex: "2 1 200px" }}><span>Dockerfile</span>
                <input className="input mono" value={d.build?.dockerfile ?? ""} placeholder="Dockerfile" onChange={(ev) => setBuild({ dockerfile: ev.target.value || undefined })} /></label>
              <label className="field" style={{ flex: "1 1 140px" }}><span>Stage (optional)</span>
                <input className="input mono" value={d.build?.target ?? ""} placeholder="—" onChange={(ev) => setBuild({ target: ev.target.value || undefined })} /></label>
            </div>
          )}
          {d.build?.builder !== "dockerfile" && d.build?.builder !== "none" && (
            <div className="row" style={{ flexWrap: "wrap" }}>
              <label className="field" style={{ flex: "1 1 200px" }}><span>Build command (optional)</span>
                <input className="input mono" value={d.build?.command ?? ""} placeholder="detected, e.g. npm run build" onChange={(ev) => setBuild({ command: ev.target.value || undefined })} /></label>
              {s.kind === "app" && (
                <label className="field" style={{ flex: "1 1 200px" }}><span>Start command (optional)</span>
                  <input className="input mono" value={d.build?.start ?? ""} placeholder="detected, e.g. npm start" onChange={(ev) => setBuild({ start: ev.target.value || undefined })} /></label>
              )}
            </div>
          )}
          {d.build?.builder !== "dockerfile" && d.build?.builder !== "none" && (
            <small className="muted" style={{ fontSize: 12 }}>
              Railpack detects the language and versions; set <span className="mono">RAILPACK_*</span> variables or add a <span className="mono">railpack.json</span> to change them.
              {s.kind === "app" && <> The app gets <span className="mono">PORT</span> set to its domain's port.</>}
              {" "}Variables are available while building, as secrets.
            </small>
          )}
          <div className="sub-title">Build arguments</div>
          <EnvEditor value={d.build?.args ?? {}} onChange={(args) => setBuild({ args })} note="Passed as --build-arg. They can end up in image layers: use build secrets for tokens." />
          <div className="sub-title">Build secrets</div>
          <EnvEditor value={d.build?.secrets ?? {}} onChange={(secrets) => setBuild({ secrets })}
            note="Mounted only while building (RUN --mount=type=secret,id=NAME) and never stored in the image." />
        </div>
      )}

      {s.kind === "static" && <StaticCard e={e} />}
      {s.kind === "bucket" && <BucketCard s={s} value={d.bucket} onChange={(bucket) => e.set((x) => ({ ...x, bucket }))} />}
      {!shared && <ServerCard s={s} value={d.server} onChange={(server) => e.set((x) => ({ ...x, server }))} />}
      {s.kind === "app" && <PreDeployCard value={d.preDeploy} onChange={(preDeploy) => e.set((x) => ({ ...x, preDeploy }))} />}
      {(s.kind === "app" || (s.kind === "database" && !shared) || s.kind === "bucket") && <LimitsCard value={d.limits} onChange={(limits) => e.set((x) => ({ ...x, limits }))} />}

      {s.kind === "app" && (
        <div className="card card-pad">
          <div className="card-title">Health and shutdown</div>
          <div className="row" style={{ flexWrap: "wrap" }}>
            <label className="field" style={{ flex: "2 1 200px" }}><span>Health check path</span>
              <input className="input mono" value={d.health?.path ?? ""} placeholder="none: wait until it accepts connections"
                onChange={(ev) => setHealth({ path: ev.target.value || undefined })} />
              <small>New containers get traffic once this answers 2xx or 3xx.</small></label>
            <label className="field" style={{ flex: "1 1 120px" }}><span>Stop grace (seconds)</span>
              <input className="input mono" value={d.stopGrace ?? ""} placeholder="10" inputMode="numeric"
                onChange={(ev) => e.set((x) => ({ ...x, stopGrace: Number(ev.target.value.replace(/\D/g, "")) || undefined }))} />
              <small>How long to wait for a clean exit before killing.</small></label>
          </div>
          <label className="check"><input type="checkbox" checked={!!d.init} onChange={(ev) => e.set((x) => ({ ...x, init: ev.target.checked || undefined }))} /> Run with an init process</label>
          <small className="muted">For apps killed after the grace period on every deploy: node, python and shell scripts running as PID 1 ignore SIGTERM unless they handle it. A tiny init passes the signal on. Leave it off for images with their own init.</small>
        </div>
      )}

    </div>
  );
}


// StaticCard: where the built site is, and how the proxy serves it.
// Serving settings apply without a rebuild.
function StaticCard({ e }: { e: Edit }) {
  const st = e.draft.static ?? {};
  const set = (patch: Partial<NonNullable<Spec["static"]>>) => e.set((x) => {
    const n = { ...x.static, ...patch };
    for (const k of Object.keys(n) as (keyof typeof n)[]) if (n[k] === undefined) delete n[k];
    return { ...x, static: Object.keys(n).length ? n : undefined };
  });
  const dockerfile = e.draft.build?.builder === "dockerfile";
  return (
    <div className="card card-pad">
      <div className="card-title">Serving</div>
      <div className="row" style={{ flexWrap: "wrap" }}>
        <label className="field" style={{ flex: "1 1 200px" }}><span>Output directory{dockerfile ? "" : " (optional)"}</span>
          <input className="input mono" value={st.output ?? ""} placeholder={dockerfile ? "/app/dist" : "detected, e.g. dist"} onChange={(ev) => set({ output: ev.target.value || undefined })} />
          <small>{dockerfile ? "Where the built files are inside the image." : "Relative to the root directory. Railpack finds it for Vite, Astro, CRA, Angular and plain sites."}</small></label>
        <label className="field" style={{ flex: "1 1 200px" }}><span>Unknown paths</span>
          <select className="select" value={st.spa ? "spa" : "404"} onChange={(ev) => set({ spa: ev.target.value === "spa" ? true : undefined })}>
            <option value="404">404, with 404.html if there is one</option>
            <option value="spa">Serve index.html (single-page app)</option>
          </select>
          <small>Applies without a rebuild.</small></label>
      </div>
      <div className="sub-title">Response headers</div>
      <EnvEditor value={st.headers ?? {}} onChange={(headers) => set({ headers: Object.keys(headers).length ? headers : undefined })}
        note="Added to every response, e.g. Content-Security-Policy. Applies without a rebuild." />
    </div>
  );
}

// JsonCard edits the whole draft as JSON: everything an agent can set.
function JsonCard({ e }: { e: Edit }) {
  const spec = fromDraft(e.draft);
  const [text, setText] = useState(() => JSON.stringify(spec, null, 2));
  const [bad, setBad] = useState(false);
  const focused = useRef(false);
  const specText = JSON.stringify(spec, null, 2);
  useEffect(() => { if (!focused.current) { setText(specText); setBad(false); } }, [specText]);
  return (
    <details className="card card-pad">
      <summary style={{ cursor: "pointer", fontWeight: 600 }}>Full settings as JSON</summary>
      <div className="muted" style={{ fontSize: 12 }}>Everything an agent can set, including what the forms don't show. Edits here join the same draft.</div>
      <textarea className="textarea mono" rows={20} value={text} spellCheck={false} aria-label="Settings as JSON"
        onFocus={() => (focused.current = true)} onBlur={() => { focused.current = false; if (!bad) setText(specText); }}
        onChange={(ev) => {
          setText(ev.target.value);
          try { e.set(() => toDraft(JSON.parse(ev.target.value))); setBad(false); } catch { setBad(true); }
        }} />
      {bad && <div className="error-box"><b>Not valid JSON yet.</b> The draft keeps the last valid version.</div>}
    </details>
  );
}

// Renaming moves the container name and the network alias (what
// ${{name.host}} resolves to), so a deployed service is redeployed under it.
function RenameCard({ s }: { s: Service }) {
  const [name, setName] = useState(s.name);
  const [err, setErr] = useState("");
  const ask = useConfirm();
  const toast = useToast();
  const nav = useNavigate();
  const qc = useQueryClient();
  useEffect(() => setName(s.name), [s.name]);
  const valid = /^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/.test(name);
  if (s.kind === "compose") {
    return (
      <div className="card card-pad">
        <div className="card-title">Name</div>
        <div className="muted" style={{ fontSize: 13 }}>A compose service can't be renamed: its stack and volumes are named after <b>{s.name}</b>. To change it, create a new service with the same compose file, then delete this one.</div>
      </div>
    );
  }
  const rename = async () => {
    setErr("");
    const ok = await ask({
      title: `Rename ${s.name} to ${name}?`, confirmLabel: "Rename", busyLabel: "Renaming",
      body: <>
        Its address in this environment becomes <code>{name}</code> (<code>{`\${{${name}.host}}`}</code>), and its page moves to the new name.
        {s.deployedRevision > 0 && <> It's redeployed under the new name, switching over once the new container is healthy. Domains don't change.</>}
      </>,
      run: async () => {
        await api.renameService(s.id, name);
        await qc.invalidateQueries({ queryKey: ["services"] });
        await qc.invalidateQueries({ queryKey: ["project"] });
      },
    }).catch((e: unknown) => { setErr(describeError(e).title); return false; });
    if (ok) {
      toast({ title: `Renamed to ${name}` });
      nav(`/p/${s.project}/${s.environment}/${name}`, { replace: true });
    }
  };
  return (
    <div className="card card-pad">
      <div className="card-title">Name</div>
      <div className="muted" style={{ fontSize: 13 }}>Other services reach it by this name. Passify won't rename it while another service uses <code>{`\${{${s.name}.…}}`}</code>.</div>
      <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
        <label className="field" style={{ flex: "1 1 220px" }}><span>Service name</span>
          <input className="input mono" value={name} onChange={(ev) => setName(ev.target.value.trim())} aria-invalid={!valid} />
          {!valid && <small>Lowercase letters, digits and dashes.</small>}</label>
        <div><button type="button" className="btn sm" disabled={!valid || name === s.name} onClick={rename}>Rename</button></div>
      </div>
      {err && <div className="error-box">{err}</div>}
    </div>
  );
}

function DangerZone({ s }: { s: Service }) {
  const [purge, setPurge] = useState(false);
  const nav = useNavigate();
  const hasData = (s.spec?.volumes ?? []).some((v) => v.name) || s.kind === "database" || s.kind === "compose";
  return (
    <div className="card card-pad" style={{ borderColor: "var(--bad-line)" }}>
      <div className="card-title">Delete service</div>
      <div className="muted" style={{ fontSize: 13 }}>
        Removes its containers and routes. {hasData ? "Its data volumes are kept unless you choose otherwise." : ""}
      </div>
      {hasData && (
        <label className="check">
          <input type="checkbox" checked={purge} onChange={(ev) => setPurge(ev.target.checked)} />
          Also delete its volumes (cannot be undone)
        </label>
      )}
      <div>
        <ActionButton label={`Delete ${s.name}`} busyLabel="Deleting" kind="delete" variant="danger sm" service={s}
          confirm={{
            title: `Delete ${s.name}${purge ? " and its data" : ""}?`, danger: true,
            body: purge
              ? <>Its containers, routes and <b>volumes</b> are removed. The data in the volumes cannot be recovered.</>
              : <>Its containers and routes are removed. Its volumes are kept, so a service with the same name gets its data back.</>,
          }}
          run={() => api.deleteService(s.id, purge)}
          onStarted={() => nav(`/p/${s.project}/${s.environment}`)} />
      </div>
    </div>
  );
}
