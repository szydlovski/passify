import { useEffect, useMemo, useRef, useState } from "react";
import { part, useUnsaved } from "../../part";
import { Link, NavLink, useNavigate, useParams } from "react-router";
import { ObserveTab, routed } from "../../observe";
import { FromRepoNotice, useFileLock } from "../../stack";
import { ServiceBackups, useBackups } from "../../serviceBackups";
import { api, type Service, type Spec } from "../../api";
import { ActionButton, Crumbs, Empty, Icon, sourceLine, StatusPill, Menu, type MenuItem, BusyPill, useServiceAction, useReadOnly, useTick, useActiveInView } from "../../ui";
import { CronTab } from "../../serviceExtras";
import { versionOf } from "../project";
import { type Draft, toDraft, fromDraft, stable, type Edit } from "./draft";
import { DeployButton } from "./deployButton";
import { AdvancedTab } from "./advanced";
import { ReviewDialog } from "./review";
import { Overview } from "./overview";
import { DeploymentsTab } from "./deployments";
import { LogsTab } from "./logs";
import { DomainsTab } from "./domains";
import { AccessCard } from "../../domainOptions";
import { VariablesTab } from "./variables";
import { DatabasesTab } from "./databases";
import { DatabaseUpgrade } from "./upgrade";
import { VolumesTab } from "./volumes";
import { ComposeTab } from "./compose";
import { StackDatabaseMoves } from "./moveDatabase";
import { SettingsTab } from "./general";
import { useServiceData } from "../../queries";
import { drafts } from "../../drafts";
import { isGone, SkelCard, SkelPage, SkelRows, Waiting } from "../../loading";

// xterm.js is large; load it only when a terminal is opened.
const TerminalTab = part(() => import("../../terminal"), "TerminalTab", <SkelCard lines={6} />);

// The page keeps what people use daily as tabs; everything set once lives
// under Settings, one section per former tab. Old tab URLs (domains, cron,
// volumes, …) open their Settings section, and traffic/metrics open Observe.
const SETTINGS_KEYS = ["settings", "general", "domains", "cron", "databases", "volumes", "compose", "backups", "advanced"];

const OBSERVE_KEYS = ["observe", "traffic", "metrics"];

export function ServicePage() {
  useTick();
  const { project = "", env = "", service = "", tab = "overview" } = useParams();
  const q = useServiceData(project, env, service);

  if (isGone(q.error)) {
    return (
      <Empty title="Service not found" action={<Link to={`/p/${project}/${env}`}>Back to {project}</Link>}>
        There is no {service} in {project} / {env}.
      </Empty>
    );
  }
  if (!q.data?.spec) {
    return (
      <>
        <div className="topbar">
          <Crumbs items={[
            { label: "Projects", to: "/projects" }, { label: project, to: `/p/${project}` },
            { label: env, to: `/p/${project}/${env}` }, { label: service },
          ]} />
        </div>
        <div className="page-head"><h1>{service}</h1></div>
        {q.error ? <Waiting q={q} what="this service" /> : <SkelPage tabs={6}><SkelCard lines={2} /><SkelRows rows={3} /></SkelPage>}
      </>
    );
  }
  // Keyed by service: moving to another one never carries a draft over.
  return <ServiceView key={q.data.id} s={q.data} tab={tab} />;
}

function ServiceView({ s, tab }: { s: Service; tab: string }) {
  const base = `/p/${s.project}/${s.environment}/${s.name}`;
  const stopped = s.desired === "stopped";
  const current = s.spec!;
  const nav = useNavigate();
  const act = useServiceAction();
  const backups = useBackups();

  const [kept] = useState(() => drafts.get(s.id)); // left here unsaved, on another page since
  const [draft, setDraft] = useState<Draft>(() => kept?.draft ?? toDraft(current));
  const [reviewing, setReviewing] = useState(false);
  const baseRev = useRef(kept?.revision ?? s.revision);
  // What the draft started from: edits are what differs from it, so a change
  // made elsewhere meanwhile doesn't look like one made here.
  const baseSpec = useRef(kept?.spec ?? current);
  const saved = useMemo(() => stable(fromDraft(toDraft(current))), [current]);
  const now = stable(fromDraft(draft));
  const edited = now !== stable(fromDraft(toDraft(baseSpec.current)));
  const dirty = edited && now !== saved;

  const rebase = (svc: Service) => { setDraft(toDraft(svc.spec!)); baseRev.current = svc.revision; baseSpec.current = svc.spec!; };

  // A new revision (saved here, by an agent, or a rollback) replaces the
  // draft unless there are unsaved edits.
  useEffect(() => {
    if (s.revision > baseRev.current && !dirty) rebase(s);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [s.revision, dirty]);
  useUnsaved(dirty);
  useEffect(() => {
    if (dirty) drafts.set(s.id, { draft, revision: baseRev.current, spec: baseSpec.current });
    else drafts.delete(s.id);
  }, [s.id, dirty, draft]);

  const reset = () => rebase(s);
  // An environment managed by its passify.json changes in the file: the
  // settings show read-only (the server refuses edits anyway).
  const lock = useFileLock(s);
  // Read-only sign-ins see the same settings, greyed out.
  const readOnly = useReadOnly();
  const locked = !!lock || readOnly;
  const edit: Edit = { draft, set: (fn) => setDraft((d) => fn(d)), locked, dirty };

  const hasBackups = s.kind === "compose" || !!backups.data?.apps.services.some((x) => x.serviceId === s.id);
  const shared = !!s.spec?.database?.shared || !!s.spec?.bucket?.shared;
  const sections: [string, string, boolean][] = [
    ["general", "General", true],
    ["domains", s.kind === "database" ? "Ports" : s.kind === "static" ? "Domains" : shared ? "Domains" : "Domains & ports", !shared || s.kind === "bucket"],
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
    const a = fromDraft(draft), b = baseSpec.current;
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
  const strip = useActiveInView(activeTab);
  const sectionStrip = useActiveInView(`${tab}/${shown.length}`);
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

      <nav ref={strip} className="tabs" aria-label="Service sections">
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
        {tab === "terminal" && <TerminalTab s={s} />}
        {tab === "variables" && <fieldset className="lock-set" disabled={locked}><VariablesTab s={s} e={edit} /></fieldset>}
        {activeTab === "settings" && (
          <div className="section-layout svc-settings">
            <nav ref={sectionStrip} className="section-nav" aria-label="Settings sections">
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
              {section === "databases" && <DatabaseUpgrade s={s} />}
              {section === "compose" && <StackDatabaseMoves s={s} />}
              {section === "domains" && <AccessCard s={s} domains={draft.domains} />}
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
            <span className="muted">· {s.revision > baseRev.current && "this service was changed elsewhere meanwhile · "}{[...(changed("variables") ? ["Variables"] : []), ...shown.filter(([k]) => changed(k)).map(([, l]) => l)].join(", ")}</span>
          </span>
          <span style={{ display: "flex", gap: 8 }}>
            <button type="button" className="btn sm" onClick={reset}>Discard</button>
            <button type="button" className="btn sm primary" onClick={() => setReviewing(true)}>Review & save</button>
          </span>
        </div>
      )}
      {reviewing && (
        <ReviewDialog s={s} spec={fromDraft(draft)} baseRev={baseRev.current} onClose={() => setReviewing(false)}
          onSaved={(svc) => { rebase(svc); setReviewing(false); }} />
      )}
    </>
  );
}
