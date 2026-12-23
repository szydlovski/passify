import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Environment, type Service, type Stack, type StackChange, type Template, type TemplateInput } from "./api";
import { ChangeList, PlanWarning } from "./changes";
import { RepoPicker } from "./repoPicker";
import { ago, describeError, Dialog, Icon, Sheet, useToast } from "./ui";
import { useProject } from "./queries";
import { copyText } from "./clipboard";

// The stack file (passify.json): an environment can follow one in a
// repository. These pieces show the link, review and apply the file,
// export one from what runs, and start projects from templates.

const FIELD_LABEL: Record<string, string> = {
  image: "image", git: "source", build: "build", env: "variables", domains: "domains", volumes: "volumes",
  files: "files", health: "health check", database: "database", compose: "compose", static: "site", command: "command",
  stopGrace: "stop grace", init: "init", autoDeploy: "auto-deploy", kind: "kind",
};

export function fieldList(fields?: string[]) {
  return (fields ?? []).filter((f) => f !== "kind").map((f) => FIELD_LABEL[f] ?? f).join(", ");
}

function stackSource(st: Stack) {
  if (st.repo.startsWith("upload:")) return "a folder uploaded with passify up";
  return `${st.repo}${st.branch ? "@" + st.branch : ""}`;
}

/** StackBar sits above an environment's services: what file it follows, or how to start. */
export function StackBar({ project, env }: { project: string; env: Environment }) {
  const [sheet, setSheet] = useState<"" | "plan" | "link" | "export">("");
  const st = env.stack;
  if (env.preview) return null;
  return (
    <>
      {st ? (
        <div className="card stack-bar">
          <Icon name="file" size={16} />
          <div style={{ flex: 1, minWidth: 0 }}>
            <div>
              Follows <span className="mono">{st.path || "passify.json"}</span> in {st.repo.startsWith("upload:") ? stackSource(st) : <span className="mono">{stackSource(st)}</span>}
            </div>
            <div className="muted" style={{ fontSize: 12 }}>
              {st.syncedAt ? <>Applied {ago(st.syncedAt)}{st.sha && !st.repo.startsWith("upload:") ? <> at <span className="mono">{st.sha.slice(0, 7)}</span></> : null}</> : "Not applied yet"}
              {!st.repo.startsWith("upload:") && (st.auto ? " · applies on every push that changes it" : " · applied by hand")}
            </div>
            {st.error && <div className="stack-error">Last sync failed: {st.error}</div>}
          </div>
          <div className="actions">
            <button type="button" className="btn sm" onClick={() => setSheet("export")}>Export</button>
            <button type="button" className="btn sm" onClick={() => setSheet("link")}>Settings</button>
            {!st.repo.startsWith("upload:") && <button type="button" className="btn sm primary" onClick={() => setSheet("plan")}>Review and apply</button>}
          </div>
        </div>
      ) : (
        <div className="stack-hint muted">
          <Icon name="file" size={14} />
          <span>
            Describe {env.name} in your repository:{" "}
            <button type="button" className="link-btn" onClick={() => setSheet("export")}>export passify.json</button>
            {" "}from what runs now, or{" "}
            <button type="button" className="link-btn" onClick={() => setSheet("link")}>follow a repository's passify.json</button>.
          </span>
        </div>
      )}
      {sheet === "plan" && <StackPlanSheet project={project} env={env.name} onClose={() => setSheet("")} />}
      {sheet === "link" && <LinkStackDialog project={project} env={env} onClose={() => setSheet("")} onLinked={() => setSheet("plan")} />}
      {sheet === "export" && <ExportSheet project={project} env={env.name} onClose={() => setSheet("")} />}
    </>
  );
}

function actionPill(c: StackChange) {
  switch (c.action) {
    case "create": return <span className="pill info">New</span>;
    case "update": return <span className="pill warn">{c.plan?.effect === "rebuild" ? "Rebuild" : c.plan?.effect === "routes" ? "Routes" : "Redeploy"}</span>;
    case "error": return <span className="pill bad">Problem</span>;
  }
  return <span className="pill idle">No change</span>;
}

export function StackPlanSheet({ project, env, onClose }: { project: string; env: string; onClose: () => void }) {
  const plan = useQuery({ queryKey: ["stack-plan", project, env], queryFn: () => api.planStack(project, env), retry: false, gcTime: 0, meta: { quiet: true } });
  const [values, setValues] = useState<Record<string, string>>({});
  const [sending, setSending] = useState(false);
  const qc = useQueryClient();
  const toast = useToast();
  const p = plan.data;
  const blocked = !!p && (p.changes.some((c) => c.action === "error") || (p.problems?.length ?? 0) > 0);
  const nothing = !!p && p.changes.every((c) => c.action === "unchanged") && p.inputs.every((i) => i.set || !values[i.name]);
  const apply = async () => {
    setSending(true);
    try {
      const filled = Object.fromEntries(Object.entries(values).filter(([, v]) => v));
      const res = await api.applyStack(project, env, { values: filled });
      await qc.invalidateQueries({ queryKey: ["project", project] });
      const waiting = Object.keys(res.waiting ?? {});
      toast({
        title: res.deploying.length ? `Deploying ${res.deploying.join(", ")}` : "Applied",
        body: waiting.length ? `${waiting.join(", ")} wait${waiting.length === 1 ? "s" : ""} for inputs on the Variables tab.` : undefined,
      });
      onClose();
    } catch (e) {
      toast({ ...describeError(e), bad: true });
      setSending(false);
    }
  };
  return (
    <Sheet wide title="Apply passify.json" onClose={onClose}
      footer={<>
        <button type="button" className="btn" onClick={onClose}>Cancel</button>
        <button type="button" className="btn primary" disabled={!p || blocked || sending} onClick={apply}>
          {sending ? <><span className="spinner" /> Applying…</> : nothing ? "Apply" : "Apply and deploy"}
        </button>
      </>}>
      {plan.isLoading && <div className="muted"><span className="spinner" /> Reading the file…</div>}
      {plan.error && <div className="stack-error">{describeError(plan.error).title}{describeError(plan.error).body ? `: ${describeError(plan.error).body}` : ""}</div>}
      {p && (
        <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
          <div className="muted" style={{ fontSize: 13 }}>
            {p.source.repo ? <><span className="mono">{p.source.path}</span> in <span className="mono">{p.source.repo}{p.source.branch ? "@" + p.source.branch : ""}</span>{p.source.sha ? <> at <span className="mono">{p.source.sha.slice(0, 7)}</span></> : null}. </> : null}
            The file sets the fields it names; variables merge by name, so ones added here stay.
          </div>
          {p.problems?.map((x) => <div key={x} className="stack-error">{x}</div>)}
          <div className="card" style={{ padding: 0 }}>
            {p.changes.map((c) => (
              <div key={c.service} className="activity-row">
                <div className="activity-head">
                  <span><strong style={{ color: "var(--text-strong)" }}>{c.service}</strong>{c.fields?.length ? <span className="muted"> · {fieldList(c.fields)}</span> : null}</span>
                  {actionPill(c)}
                </div>
                {c.error && <div className="stack-error">{c.error}</div>}
                {c.plan?.warnings?.map((w) => <PlanWarning key={w} text={w} />)}
                {c.plan && c.plan.changes.length > 0 && <ChangeList changes={c.plan.changes} compact />}
              </div>
            ))}
          </div>
          {p.inputs.length > 0 && (
            <div className="card" style={{ padding: "14px 18px", display: "flex", flexDirection: "column", gap: 12 }}>
              <div style={{ fontWeight: 600 }}>Inputs</div>
              {p.inputs.map((i) => (
                <label key={i.name} className="field">
                  <span className="mono">{i.name}{i.set && <span className="pill ok" style={{ marginLeft: 8, height: 20 }}>set</span>}</span>
                  {!i.set && (
                    <input className="input" type="password" autoComplete="off" value={values[i.name] ?? ""}
                      placeholder={i.generate ? "Generated if left empty" : "Needed before services using it deploy"}
                      onChange={(e) => setValues({ ...values, [i.name]: e.target.value })} />
                  )}
                  {i.description && <small>{i.description}</small>}
                </label>
              ))}
            </div>
          )}
          {p.unmanaged.length > 0 && (
            <div className="muted" style={{ fontSize: 13 }}>
              Not in the file, left as they are: {p.unmanaged.join(", ")}.
            </div>
          )}
        </div>
      )}
    </Sheet>
  );
}

function LinkStackDialog({ project, env, onClose, onLinked }: { project: string; env: Environment; onClose: () => void; onLinked: () => void }) {
  const st = env.stack;
  const upload = st?.repo.startsWith("upload:");
  const [repo, setRepo] = useState(upload ? "" : st?.repo ?? "");
  const [branch, setBranch] = useState(st?.branch ?? "main");
  const [path, setPath] = useState(st?.path ?? "passify.json");
  const [auto, setAuto] = useState(st ? st.auto : true);
  const [sending, setSending] = useState(false);
  const qc = useQueryClient();
  const toast = useToast();
  const save = async (unlink = false) => {
    setSending(true);
    try {
      await api.linkStack(project, env.name, unlink ? { repo: "" } : { repo, branch, path, auto });
      await qc.invalidateQueries({ queryKey: ["project", project] });
      onClose();
      if (!unlink) onLinked();
    } catch (e) {
      toast({ ...describeError(e), bad: true });
      setSending(false);
    }
  };
  return (
    <Dialog title={st ? "Stack file" : "Follow a passify.json"} onClose={onClose}
      footer={<>
        {st && <button type="button" className="btn" style={{ marginRight: "auto" }} disabled={sending} onClick={() => save(true)}>Stop following</button>}
        <button type="button" className="btn" onClick={onClose}>Cancel</button>
        <button type="button" className="btn primary" disabled={!repo || sending} onClick={() => save()}>
          {sending ? <><span className="spinner" /> Saving…</> : st && !upload ? "Save" : "Follow and review"}
        </button>
      </>}>
      {upload && <div className="muted" style={{ fontSize: 13 }}>{env.name} was last deployed from a folder with passify up. Name a repository to follow instead.</div>}
      <label className="field">
        <span>Repository</span>
        <RepoPicker value={repo} onChange={setRepo} onPick={(r) => { setRepo(r.fullName); setBranch(r.defaultBranch); }} />
      </label>
      <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 12 }}>
        <label className="field"><span>Branch</span><input className="input" value={branch} onChange={(e) => setBranch(e.target.value)} /></label>
        <label className="field"><span>File</span><input className="input mono" value={path} onChange={(e) => setPath(e.target.value)} /></label>
      </div>
      <label className="check"><input type="checkbox" checked={auto} onChange={(e) => setAuto(e.target.checked)} /> Apply it on every push that changes it</label>
      <small className="muted">
        Services it names build from this repository. Pull request previews of {env.name} use the pull request's version of the file, so a change to the stack is previewed too.
      </small>
    </Dialog>
  );
}

function download(name: string, text: string) {
  const a = document.createElement("a");
  a.href = URL.createObjectURL(new Blob([text], { type: "application/json" }));
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(a.href), 1000);
}

function ExportSheet({ project, env, onClose }: { project: string; env: string; onClose: () => void }) {
  const exp = useQuery({ queryKey: ["stack-export", project, env], queryFn: () => api.exportStack(project, env), gcTime: 0 });
  const [tplName, setTplName] = useState("");
  const [saving, setSaving] = useState(false);
  const toast = useToast();
  const text = exp.data?.text ?? "";
  const saveTemplate = async () => {
    setSaving(true);
    try {
      const f = JSON.parse(text);
      delete f.$schema;
      f.name = tplName;
      const t = await api.saveTemplate(JSON.stringify(f));
      toast({ title: `Saved template ${t.name}` });
      setTplName("");
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    }
    setSaving(false);
  };
  return (
    <Sheet wide title="passify.json" onClose={onClose}
      footer={<>
        <button type="button" className="btn" disabled={!text} onClick={() => { copyText(text).then(() => toast({ title: "Copied" })); }}>Copy</button>
        <button type="button" className="btn primary ro-keep" disabled={!text} onClick={() => download("passify.json", text)}>Download</button>
      </>}>
      <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>
        <div className="muted" style={{ fontSize: 13 }}>
          {env} as a stack file. Commit it at the root of your repository, then follow it from here. It holds references and input names, never values.
        </div>
        {exp.isLoading && <div className="muted"><span className="spinner" /> Writing…</div>}
        {(exp.data?.notes ?? []).length > 0 && (
          <div className="notice">
            <div className="notice-title">Kept in Passify, not in the file</div>
            {exp.data!.notes.map((n) => <div key={n} className="muted" style={{ fontSize: 13 }}>{n}</div>)}
          </div>
        )}
        {text && <pre className="code-block">{text}</pre>}
        {text && (
          <div className="card" style={{ padding: "14px 18px", display: "flex", gap: 10, alignItems: "flex-end", flexWrap: "wrap" }}>
            <label className="field" style={{ flex: 1, minWidth: 200 }}>
              <span>Save as a template</span>
              <input className="input" value={tplName} placeholder="Acme stack" onChange={(e) => setTplName(e.target.value)} />
            </label>
            <button type="button" className="btn" disabled={!tplName || saving} onClick={saveTemplate}>{saving ? "Saving…" : "Save template"}</button>
          </div>
        )}
      </div>
    </Sheet>
  );
}

/** fileLock says whether an environment is managed by its stack file:
 * linked to a repository's (or an uploaded folder's) passify.json, not a
 * preview. The server refuses edits to its services from anywhere else. */
export function fileLock(env?: Environment): Stack | null {
  if (!env?.stack?.repo || env.preview) return null;
  return env.stack;
}

/** useFileLock: the lock on a service's environment, and whether the file names the service. */
export function useFileLock(s: Service) {
  const data = useProject(s.project).data;
  const st = fileLock(data?.project.environments.find((e) => e.name === s.environment));
  if (!st) return null;
  const named = !st.syncedAt || !!st.managed?.[s.name];
  return { stack: st, named, fields: st.managed?.[s.name] ?? [] };
}

export function fileWhere(st: Stack) {
  return st.repo.startsWith("upload:") ? `${st.path || "passify.json"} (uploaded with passify up)` : `${st.path || "passify.json"} in ${stackSource(st)}`;
}

/** ManagedBadge marks an environment that its passify.json manages. */
export function ManagedBadge({ env }: { env?: Environment }) {
  const st = fileLock(env);
  if (!st) return null;
  return (
    <span className="pill info" title={`Managed by ${fileWhere(st)}: its services change in the file`}>
      <Icon name="file" size={12} /> passify.json
    </span>
  );
}

/** FromRepoNotice tells a service's settings that the stack file manages them. */
export function FromRepoNotice({ s }: { s: Service }) {
  const lock = useFileLock(s);
  if (!lock) return null;
  const how = lock.stack.repo.startsWith("upload:") ? "edit the file and run passify up again" : "commit the change and push";
  return (
    <div className="stack-from">
      <span className="pill info" style={{ height: 20 }}>passify.json</span>
      <span className="muted">
        {lock.named ? (
          <>Managed by <span className="mono">{fileWhere(lock.stack)}</span>, so settings are read-only here: change them in the file ({how}).
            {lock.fields.length > 0 && <> The file sets {fieldList(lock.fields)}.</>}</>
        ) : (
          <>{s.environment} is managed by <span className="mono">{fileWhere(lock.stack)}</span>, which doesn't name {s.name}. Add it to the file to change it, or delete it.</>
        )}
        {" "}Deploys, restarts, rollbacks, logs, backups and project variables work as usual.
        {" "}<Link to={`/p/${s.project}/${s.environment}?tab=settings`}>Stack file</Link>
      </span>
    </div>
  );
}

// ---------- templates ----------

const inputOf = (v: TemplateInput | string): TemplateInput => (typeof v === "string" ? { description: v } : v);

export function TemplateDialog({ project, env, onClose }: { project?: string; env?: string; onClose: () => void }) {
  const list = useQuery({ queryKey: ["templates"], queryFn: api.templates });
  const [pick, setPick] = useState<Template | null>(null);
  const [name, setName] = useState(project ?? "");
  const [values, setValues] = useState<Record<string, string>>({});
  const [sending, setSending] = useState(false);
  const qc = useQueryClient();
  const nav = useNavigate();
  const toast = useToast();
  const remove = async (t: Template) => {
    try {
      await api.deleteTemplate(t.id);
      await qc.invalidateQueries({ queryKey: ["templates"] });
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    }
  };
  const submit = async () => {
    if (!pick || !name) return;
    setSending(true);
    try {
      const filled = Object.fromEntries(Object.entries(values).filter(([, v]) => v));
      const res = await api.useTemplate(pick.id, { project: name, environment: env, values: filled });
      await qc.invalidateQueries({ queryKey: ["projects"] });
      await qc.invalidateQueries({ queryKey: ["project", res.project] });
      const waiting = Object.keys(res.waiting ?? {});
      toast({ title: `${pick.name} is starting in ${res.project}`, body: waiting.length ? `${waiting.join(", ")} wait for inputs on the Variables tab.` : undefined });
      onClose();
      nav(`/p/${res.project}/${res.environment}`);
    } catch (e) {
      toast({ ...describeError(e), bad: true });
      setSending(false);
    }
  };
  if (!pick) {
    return (
      <Dialog title="Start from a template" onClose={onClose} footer={<button type="button" className="btn" onClick={onClose}>Cancel</button>}>
        <div className="muted" style={{ fontSize: 13 }}>
          A template is a stack file with the inputs it needs. Save your own from any environment with Export.
        </div>
        {list.isLoading && <div className="muted"><span className="spinner" /> Loading…</div>}
        <div className="tpl-grid">
          {(list.data ?? []).map((t) => (
            <div key={t.id} className="tpl-card" role="button" tabIndex={0} onClick={() => { setPick(t); if (!project) setName(t.id); }}
              onKeyDown={(e) => e.key === "Enter" && setPick(t)}>
              <div style={{ display: "flex", justifyContent: "space-between", gap: 8 }}>
                <strong style={{ color: "var(--text-strong)" }}>{t.name}</strong>
                {!t.builtIn && (
                  <button type="button" className="link-btn" style={{ fontSize: 12 }} onClick={(e) => { e.stopPropagation(); remove(t); }}>Remove</button>
                )}
              </div>
              <div className="muted" style={{ fontSize: 13 }}>{t.description}</div>
              <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
                {t.services.map((s) => <span key={s.name} className="tpl-chip" title={s.source}>{s.name}</span>)}
              </div>
            </div>
          ))}
        </div>
      </Dialog>
    );
  }
  const inputs = Object.entries(pick.inputs ?? {});
  return (
    <Dialog title={pick.name} onClose={onClose}
      footer={<>
        <button type="button" className="btn" style={{ marginRight: "auto" }} onClick={() => setPick(null)}>Back</button>
        <button type="button" className="btn" onClick={onClose}>Cancel</button>
        <button type="button" className="btn primary" disabled={!name || sending} onClick={submit}>
          {sending ? <><span className="spinner" /> Creating…</> : "Create and deploy"}
        </button>
      </>}>
      <div className="muted" style={{ fontSize: 13 }}>{pick.description}</div>
      <div className="card" style={{ padding: "10px 14px", display: "flex", flexDirection: "column", gap: 4 }}>
        {pick.services.map((s) => (
          <div key={s.name} style={{ display: "flex", justifyContent: "space-between", gap: 10, fontSize: 13 }}>
            <span className="mono">{s.name}</span><span className="muted mono">{s.source}</span>
          </div>
        ))}
      </div>
      {!project ? (
        <label className="field">
          <span>Project</span>
          <input className="input" value={name} onChange={(e) => setName(e.target.value.toLowerCase().replace(/[^a-z0-9-]/g, "-"))} />
          <small>A new project, or an existing one: its production environment gets these services.</small>
        </label>
      ) : (
        <div className="muted" style={{ fontSize: 13 }}>Adds these services to {project}.{env}.</div>
      )}
      {inputs.map(([k, raw]) => {
        const i = inputOf(raw);
        return (
          <label key={k} className="field">
            <span className="mono">{k}</span>
            <input className="input" type="password" autoComplete="off" value={values[k] ?? ""}
              placeholder={i.generate ? "Generated if left empty" : "Fill in now or later"}
              onChange={(e) => setValues({ ...values, [k]: e.target.value })} />
            {i.description && <small>{i.description}</small>}
          </label>
        );
      })}
      <small className="muted">Services get addresses under the platform domain. Add your own domains afterwards.</small>
    </Dialog>
  );
}
