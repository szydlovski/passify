// Project variables: every shared variable across a project's environments
// in one grid. Values never come back from the server; a cell shows whether
// it is set and a short fingerprint, so equal values are easy to spot.
import { useState } from "react";
import { Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type NeededInput, type ProjectVars, type Service, type VarRow } from "./api";
import { SharedVariables } from "./sharedVars";
import { describeError, Icon, Sheet, useConfirm, useToast } from "./ui";
import { SkelRows, Waiting } from "./loading";

const NAME = /^[A-Za-z_][A-Za-z0-9_]*$/;

function useVarsCache(project: string) {
  const qc = useQueryClient();
  return (v: ProjectVars) => {
    qc.setQueryData(["projectvars", project], v);
    qc.invalidateQueries({ queryKey: ["envvars", project] });
    qc.invalidateQueries({ queryKey: ["activity", project] });
    qc.invalidateQueries({ queryKey: ["project", project] });
  };
}

// After values change, offer to redeploy the services that use them.
function useRedeployPrompt(project: string) {
  const ask = useConfirm();
  const toast = useToast();
  return async (redeploy: string[], saved: string) => {
    if (!redeploy.length) {
      toast({ title: saved });
      return;
    }
    const names = redeploy.map((t) => t.split(".").slice(1).join(" / "));
    const go = await ask({
      title: `Redeploy ${redeploy.length} service${redeploy.length > 1 ? "s" : ""}?`, confirmLabel: "Redeploy", busyLabel: "Starting",
      body: <>{names.join(", ")} use{redeploy.length === 1 ? "s" : ""} what you changed. Redeploying rolls it out now.</>,
      run: async () => {
        for (const t of redeploy) await api.action(t, "deploy");
      },
    });
    if (go) toast({ title: "Redeploying", body: names.join(", ") });
    else toast({ title: saved });
    void project;
  };
}

export function NeededInputs({ project, onFill }: { project: string; onFill: () => void }) {
  const q = useQuery({ queryKey: ["projectvars", project], queryFn: () => api.projectVars(project) });
  const n = q.data?.needed.length ?? 0;
  if (!n) return null;
  const blocked = [...new Set(q.data!.needed.flatMap((x) => (x.usedBy ?? []).map((s) => `${s} (${x.environment})`)))];
  return (
    <div className="notice">
      <div className="card-head">
        <div>
          <div className="notice-title">{n} input{n > 1 ? "s" : ""} needed</div>
          <div className="muted" style={{ fontSize: 13 }}>
            {blocked.length ? <>Can't deploy until they're set: {blocked.join(", ")}.</> : "Declared but not set yet."}
          </div>
        </div>
        <button type="button" className="btn warn" onClick={onFill}>Fill in</button>
      </div>
    </div>
  );
}

type Open = null | { kind: "row"; row: VarRow } | { kind: "add" } | { kind: "fill" } | { kind: "copy" } | { kind: "text"; env: string };

export function ProjectVariables({ project, env, services, startFill }: { project: string; env: string; services: Service[]; startFill?: boolean }) {
  const q = useQuery({ queryKey: ["projectvars", project], queryFn: () => api.projectVars(project) });
  const [open, setOpen] = useState<Open>(startFill ? { kind: "fill" } : null);
  const envServices = services.filter((s) => s.environment === env);

  if (!q.data) return <Waiting q={q} what="the variables" skel={<SkelRows />} />;
  const v = q.data;
  const needed = new Set(v.needed.map((x) => x.environment + "/" + x.name));
  const close = () => setOpen(null);
  const shown = open?.kind === "fill" && !v.needed.length ? null : open;

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
      <NeededInputs project={project} onFill={() => setOpen({ kind: "fill" })} />

      <div className="card">
        <div className="card-pad" style={{ paddingBottom: 12 }}>
          <div className="card-head">
            <div>
              <div className="card-title">Variables</div>
              <div className="muted" style={{ fontSize: 13 }}>
                Shared by the services of an environment as <span className="mono">{"${{env.NAME}}"}</span>. Values stay on the server; equal values show the same fingerprint.
              </div>
            </div>
            <div className="actions" style={{ flexWrap: "nowrap" }}>
              {v.environments.length > 1 && <button type="button" className="btn sm" onClick={() => setOpen({ kind: "copy" })}>Copy environment</button>}
              <button type="button" className="btn sm primary" onClick={() => setOpen({ kind: "add" })}><Icon name="plus" size={14} />Add</button>
            </div>
          </div>
        </div>
        {v.variables.length === 0 ? (
          <div className="env-empty" style={{ margin: "0 20px 20px" }}>No shared variables yet. Add one, or declare an input for someone to fill in.</div>
        ) : (
          <div className="table-wrap">
            <table className="t vars-t">
              <thead>
                <tr>
                  <th>Name</th>
                  {v.environments.map((e) => <th key={e}>{e}</th>)}
                </tr>
              </thead>
              <tbody>
                {v.variables.map((r) => (
                  <tr key={r.name} className="row-link" onClick={() => setOpen({ kind: "row", row: r })}>
                    <td>
                      <div style={{ display: "flex", flexDirection: "column", gap: 2, minWidth: 0 }}>
                        <span style={{ display: "flex", gap: 8, alignItems: "center" }}>
                          <span className="mono" style={{ color: "var(--text-strong)" }}>{r.name}</span>
                          {r.input && <span className="pill idle" style={{ height: 20, fontSize: 11 }}>Input</span>}
                        </span>
                        {r.description && <span className="svc-sub">{r.description}</span>}
                      </div>
                    </td>
                    {v.environments.map((e) => <td key={e}><Cell row={r} env={e} needed={needed.has(e + "/" + r.name)} /></td>)}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <div className="card-pad" style={{ paddingTop: 12, borderTop: "1px solid var(--line)", flexDirection: "row", gap: 8, flexWrap: "wrap" }}>
          {v.environments.map((e) => (
            <button key={e} type="button" className="btn sm" onClick={() => setOpen({ kind: "text", env: e })}>Edit {e} as text</button>
          ))}
        </div>
      </div>

      <ReferenceHint services={envServices} />

      {shown?.kind === "row" && <VariableSheet project={project} vars={v} row={shown.row} services={services} onClose={close} />}
      {shown?.kind === "add" && <AddSheet project={project} vars={v} onClose={close} />}
      {shown?.kind === "fill" && <FillSheet project={project} needed={v.needed} onClose={close} />}
      {shown?.kind === "copy" && <CopyEnvSheet project={project} vars={v} onClose={close} />}
      {shown?.kind === "text" && (
        <Sheet title={`${shown.env} as text`} wide onClose={close}>
          <SharedVariables project={project} env={shown.env} services={services.filter((s) => s.environment === shown.env)} />
        </Sheet>
      )}
    </div>
  );
}

function Cell({ row, env, needed }: { row: VarRow; env: string; needed: boolean }) {
  const c = row.cells[env];
  if (c?.set) return <span className="var-set" title={`Set · fingerprint ${c.fingerprint}`}><span className="dot" style={{ background: "var(--ok)" }} /><span className="mono faint">{c.fingerprint}</span></span>;
  if (needed) return <span className="pill warn">Missing</span>;
  return <span className="faint">—</span>;
}

function ReferenceHint({ services }: { services: Service[] }) {
  if (!services.length) return null;
  return (
    <div className="muted" style={{ fontSize: 13 }}>
      Services also reach each other with references such as <span className="mono">{`\${{${services[0].name}.host}}`}</span>
      {services.some((s) => s.kind === "database") && <> and <span className="mono">{`\${{${services.find((s) => s.kind === "database")!.name}.url}}`}</span></>}.
    </div>
  );
}

// ---------- one variable ----------

function VariableSheet({ project, vars, row, services, onClose }: { project: string; vars: ProjectVars; row: VarRow; services: Service[]; onClose: () => void }) {
  const toast = useToast();
  const ask = useConfirm();
  const update = useVarsCache(project);
  const redeployPrompt = useRedeployPrompt(project);
  const [values, setValues] = useState<Record<string, string>>({});
  const [input, setInput] = useState(row.input);
  const [desc, setDesc] = useState(row.description ?? "");
  const [busy, setBusy] = useState(false);
  const [copyFrom, setCopyFrom] = useState(vars.environments.find((e) => row.cells[e]?.set) ?? "");
  const [copyTo, setCopyTo] = useState(vars.environments.find((e) => !row.cells[e]?.set) ?? "");
  const [linkTo, setLinkTo] = useState("");
  const live = vars.variables.find((x) => x.name === row.name) ?? row;

  const dirty = Object.values(values).some((x) => x !== "") || input !== row.input || (input && desc !== (row.description ?? ""));

  const save = async () => {
    setBusy(true);
    try {
      let redeploy: string[] = [];
      if (input && (!row.input || desc !== (row.description ?? ""))) update((await api.putInput(project, row.name, desc)).variables);
      if (!input && row.input) update((await api.deleteInput(project, row.name)).variables);
      const set = Object.fromEntries(Object.entries(values).filter(([, x]) => x !== "").map(([e, x]) => [e, { [row.name]: x }]));
      if (Object.keys(set).length) {
        const res = await api.setProjectVars(project, set);
        update(res.variables);
        redeploy = res.redeploy;
      }
      onClose();
      await redeployPrompt(redeploy, `${row.name} saved`);
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    } finally {
      setBusy(false);
    }
  };

  const remove = async (env: string) => {
    const used = live.cells[env]?.usedBy ?? [];
    await ask({
      title: `Remove ${row.name} from ${env}?`, confirmLabel: "Remove", busyLabel: "Removing", danger: true,
      body: used.length ? <>{used.join(", ")} use{used.length === 1 ? "s" : ""} it and can't deploy without it.</> : "No service in this environment uses it.",
      run: async () => update((await api.setProjectVars(project, {}, { [env]: [row.name] })).variables),
    });
  };

  const transfer = async (body: Parameters<typeof api.transferVars>[1], done: string) => {
    setBusy(true);
    try {
      const res = await api.transferVars(project, body);
      update(res.variables);
      const skipped = Object.values(res.result.skipped ?? {});
      if (skipped.length) toast({ title: "Nothing changed", body: skipped.join("; "), bad: true });
      else toast({ title: done });
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    } finally {
      setBusy(false);
    }
  };

  const linkable = services.filter((s) => !s.spec?.env?.[row.name]);
  const [genFormat, setGenFormat] = useState("token");
  const [genLength, setGenLength] = useState("");
  const unsetEnvs = vars.environments.filter((e) => !live.cells[e]?.set);
  const generate = async (envs: string[]) => {
    setBusy(true);
    try {
      const recipe = genFormat + (genLength ? `:${genLength}` : "");
      const res = await api.setProjectVars(project, {}, undefined, Object.fromEntries(envs.map((e) => [e, { [row.name]: recipe }])));
      update(res.variables);
      await redeployPrompt(res.redeploy, `${row.name} generated in ${envs.join(", ")}`);
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    } finally {
      setBusy(false);
    }
  };

  return (
    <Sheet title={<span className="mono">{row.name}</span>} onClose={onClose}
      footer={<>
        <button type="button" className="btn" onClick={onClose}>Close</button>
        <button type="button" className="btn primary" disabled={!dirty || busy} onClick={save}>{busy ? "Saving…" : "Save"}</button>
      </>}>
      <div className="sheet-section">
        {vars.environments.map((e) => {
          const c = live.cells[e];
          return (
            <div key={e} className="field">
              <span style={{ display: "flex", justifyContent: "space-between", gap: 8 }}>
                <span>{e} {c?.set ? <span className="mono faint">· {c.fingerprint}</span> : <span style={{ color: "var(--warn)" }}>· not set</span>}</span>
                {c?.set && <button type="button" className="link-btn" style={{ fontSize: 12 }} onClick={() => remove(e)}>Remove</button>}
              </span>
              <input className="input mono" type="password" autoComplete="off" placeholder={c?.set ? "Unchanged" : "Value"}
                value={values[e] ?? ""} onChange={(ev) => setValues({ ...values, [e]: ev.target.value })} />
              {c?.usedBy?.length ? <small>Used by {c.usedBy.map((s) => <Link key={s} to={`/p/${project}/${e}/${s}/variables`} className="chip">{s}</Link>)}</small> : null}
            </div>
          );
        })}
      </div>

      {unsetEnvs.length > 0 && (
        <div className="sheet-section">
          <div className="sub-title">Generate a random value</div>
          <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
            <label className="field" style={{ flex: "1 1 140px" }}><span>Format</span>
              <select className="select" value={genFormat} onChange={(e) => setGenFormat(e.target.value)}>
                <option value="token">Letters, digits, - and _</option>
                <option value="alphanumeric">Letters and digits</option>
                <option value="hex">Hex (0-9, a-f)</option>
                <option value="base64">Base64</option>
              </select></label>
            <label className="field" style={{ flex: "0 1 110px" }}><span>{genFormat === "base64" ? "Bytes" : "Length"}</span>
              <input className="input mono" value={genLength} placeholder="32" inputMode="numeric" onChange={(e) => setGenLength(e.target.value.replace(/\D/g, ""))} /></label>
            <button type="button" className="btn" disabled={busy} onClick={() => generate(unsetEnvs)}>
              Generate in {unsetEnvs.length === 1 ? unsetEnvs[0] : `${unsetEnvs.length} environments`}</button>
          </div>
          <small className="muted">Passify makes the value and never shows it; each environment gets its own.</small>
        </div>
      )}

      <div className="sheet-section">
        <label className="check"><input type="checkbox" checked={input} onChange={(e) => setInput(e.target.checked)} /> Required input</label>
        {input && (
          <label className="field">
            <span>Where the value comes from</span>
            <input className="input" value={desc} placeholder="e.g. Stripe secret key, from the Stripe dashboard" onChange={(e) => setDesc(e.target.value)} />
            <small>Services that use it can't deploy in an environment where it's missing.</small>
          </label>
        )}
      </div>

      {vars.environments.length > 1 && vars.environments.some((e) => live.cells[e]?.set) && (
        <div className="sheet-section">
          <div className="sub-title">Copy the value</div>
          <div className="row" style={{ alignItems: "center" }}>
            <select className="select" value={copyFrom} onChange={(e) => setCopyFrom(e.target.value)} aria-label="From">
              {vars.environments.filter((e) => live.cells[e]?.set).map((e) => <option key={e}>{e}</option>)}
            </select>
            <span className="muted" style={{ flex: "0 0 auto" }}>to</span>
            <select className="select" value={copyTo} onChange={(e) => setCopyTo(e.target.value)} aria-label="To">
              <option value="">Environment…</option>
              {vars.environments.filter((e) => e !== copyFrom).map((e) => <option key={e}>{e}</option>)}
            </select>
            <button type="button" className="btn" disabled={!copyTo || busy}
              onClick={() => transfer({ mode: "copy", from: { environment: copyFrom }, to: { environment: copyTo }, names: [row.name], overwrite: true }, `Copied to ${copyTo}`)}>Copy</button>
          </div>
        </div>
      )}

      {linkable.length > 0 && (
        <div className="sheet-section">
          <div className="sub-title">Use it in a service</div>
          <div className="row" style={{ alignItems: "center" }}>
            <select className="select" value={linkTo} onChange={(e) => setLinkTo(e.target.value)} aria-label="Service">
              <option value="">Service…</option>
              {linkable.map((s) => <option key={s.id} value={`${s.environment}/${s.name}`}>{s.environment} / {s.name}</option>)}
            </select>
            <button type="button" className="btn" disabled={!linkTo || busy}
              onClick={() => {
                const [environment, service] = linkTo.split("/");
                void transfer({ mode: "link", from: { environment }, to: { environment, service }, names: [row.name] }, `${service} now uses ${row.name}`);
                setLinkTo("");
              }}>Add reference</button>
          </div>
          <small className="faint">Adds <span className="mono">{`${row.name}=\${{env.${row.name}}}`}</span> to the service; it takes effect on its next deploy.</small>
        </div>
      )}
    </Sheet>
  );
}

// ---------- add ----------

function AddSheet({ project, vars, onClose }: { project: string; vars: ProjectVars; onClose: () => void }) {
  const toast = useToast();
  const update = useVarsCache(project);
  const [name, setName] = useState("");
  const [input, setInput] = useState(false);
  const [desc, setDesc] = useState("");
  const [values, setValues] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const exists = vars.variables.some((v) => v.name === name);
  const anyValue = Object.values(values).some((x) => x !== "");
  const ok = NAME.test(name) && !exists && (input || anyValue);

  const save = async () => {
    setBusy(true);
    try {
      if (input) update((await api.putInput(project, name, desc)).variables);
      const set = Object.fromEntries(Object.entries(values).filter(([, x]) => x !== "").map(([e, x]) => [e, { [name]: x }]));
      if (Object.keys(set).length) update((await api.setProjectVars(project, set)).variables);
      toast({ title: `${name} added` });
      onClose();
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    } finally {
      setBusy(false);
    }
  };

  return (
    <Sheet title="Add variable" onClose={onClose}
      footer={<>
        <button type="button" className="btn" onClick={onClose}>Cancel</button>
        <button type="button" className="btn primary" disabled={!ok || busy} onClick={save}>{busy ? "Adding…" : "Add"}</button>
      </>}>
      <label className="field">
        <span>Name</span>
        <input className="input mono" autoFocus value={name} placeholder="STRIPE_KEY" onChange={(e) => setName(e.target.value.trim())} />
        {name && !NAME.test(name) && <small style={{ color: "var(--warn)" }}>Letters, digits and _, not starting with a digit.</small>}
        {exists && <small style={{ color: "var(--warn)" }}>{name} already exists; open it in the list.</small>}
      </label>
      <div className="sheet-section">
        <label className="check"><input type="checkbox" checked={input} onChange={(e) => setInput(e.target.checked)} /> Required input, filled in later</label>
        {input && (
          <label className="field">
            <span>Where the value comes from</span>
            <input className="input" value={desc} placeholder="e.g. Stripe secret key, from the Stripe dashboard" onChange={(e) => setDesc(e.target.value)} />
          </label>
        )}
      </div>
      <div className="sheet-section">
        {vars.environments.map((e) => (
          <label key={e} className="field">
            <span>{e}{input ? " (optional)" : ""}</span>
            <input className="input mono" type="password" autoComplete="off" value={values[e] ?? ""} onChange={(ev) => setValues({ ...values, [e]: ev.target.value })} />
          </label>
        ))}
      </div>
    </Sheet>
  );
}

// ---------- fill in the needed inputs ----------

function FillSheet({ project, needed, onClose }: { project: string; needed: NeededInput[]; onClose: () => void }) {
  const toast = useToast();
  const update = useVarsCache(project);
  const redeployPrompt = useRedeployPrompt(project);
  const [values, setValues] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const key = (n: NeededInput) => n.environment + "/" + n.name;
  const filled = needed.filter((n) => (values[key(n)] ?? "") !== "");

  const save = async () => {
    setBusy(true);
    try {
      const set: Record<string, Record<string, string>> = {};
      for (const n of filled) (set[n.environment] ??= {})[n.name] = values[key(n)];
      const res = await api.setProjectVars(project, set);
      update(res.variables);
      onClose();
      await redeployPrompt(res.redeploy, `${filled.length} input${filled.length > 1 ? "s" : ""} saved`);
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    } finally {
      setBusy(false);
    }
  };

  const envs = [...new Set(needed.map((n) => n.environment))];
  return (
    <Sheet title="Fill in inputs" onClose={onClose}
      footer={<>
        <button type="button" className="btn" onClick={onClose}>Cancel</button>
        <button type="button" className="btn primary" disabled={!filled.length || busy} onClick={save}>{busy ? "Saving…" : `Save ${filled.length || ""}`.trim()}</button>
      </>}>
      {envs.map((e) => (
        <div key={e} className="sheet-section">
          {envs.length > 1 && <div className="section-label">{e}</div>}
          {needed.filter((n) => n.environment === e).map((n) => (
            <label key={key(n)} className="field">
              <span className="mono">{n.name}</span>
              <input className="input mono" type="password" autoComplete="off" value={values[key(n)] ?? ""}
                onChange={(ev) => setValues({ ...values, [key(n)]: ev.target.value })} />
              {(n.description || n.usedBy?.length) && (
                <small>{n.description}{n.description && n.usedBy?.length ? " · " : ""}{n.usedBy?.length ? `used by ${n.usedBy.join(", ")}` : ""}</small>
              )}
            </label>
          ))}
        </div>
      ))}
    </Sheet>
  );
}

// ---------- copy a whole environment ----------

function CopyEnvSheet({ project, vars, onClose }: { project: string; vars: ProjectVars; onClose: () => void }) {
  const toast = useToast();
  const update = useVarsCache(project);
  const [from, setFrom] = useState(vars.environments[0]);
  const [to, setTo] = useState(vars.environments[1] ?? "");
  const [namesOnly, setNamesOnly] = useState(false);
  const [overwrite, setOverwrite] = useState(false);
  const [busy, setBusy] = useState(false);
  const count = vars.variables.filter((v) => v.cells[from]?.set).length;

  const run = async () => {
    setBusy(true);
    try {
      const res = await api.transferVars(project, { mode: "copy", from: { environment: from }, to: { environment: to }, namesOnly, overwrite });
      update(res.variables);
      const skipped = Object.keys(res.result.skipped ?? {});
      toast({
        title: namesOnly ? `${res.result.done.length} input${res.result.done.length === 1 ? "" : "s"} declared` : `${res.result.done.length} copied to ${to}`,
        body: skipped.length ? `Kept ${to}'s own value for ${skipped.join(", ")}.` : undefined,
      });
      onClose();
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    } finally {
      setBusy(false);
    }
  };

  return (
    <Sheet title="Copy environment" onClose={onClose}
      footer={<>
        <button type="button" className="btn" onClick={onClose}>Cancel</button>
        <button type="button" className="btn primary" disabled={!to || to === from || !count || busy} onClick={run}>{busy ? "Copying…" : "Copy"}</button>
      </>}>
      <div className="row">
        <label className="field"><span>From</span>
          <select className="select" value={from} onChange={(e) => {
            setFrom(e.target.value);
            if (to === e.target.value) setTo(vars.environments.find((x) => x !== e.target.value) ?? "");
          }}>{vars.environments.map((e) => <option key={e}>{e}</option>)}</select>
        </label>
        <label className="field"><span>To</span>
          <select className="select" value={to} onChange={(e) => setTo(e.target.value)}>
            {vars.environments.filter((e) => e !== from).map((e) => <option key={e}>{e}</option>)}
          </select>
        </label>
      </div>
      <div className="choice-grid">
        <button type="button" className={"choice" + (!namesOnly ? " on" : "")} onClick={() => setNamesOnly(false)}>
          <b>Values</b><span>{count} variable{count === 1 ? "" : "s"}, copied on the server without showing them.</span>
        </button>
        <button type="button" className={"choice" + (namesOnly ? " on" : "")} onClick={() => setNamesOnly(true)}>
          <b>Names only</b><span>Declared as required inputs, to be filled in for {to || "the target"}.</span>
        </button>
      </div>
      {!namesOnly && <label className="check"><input type="checkbox" checked={overwrite} onChange={(e) => setOverwrite(e.target.checked)} /> Replace values {to || "the target"} already has</label>}
    </Sheet>
  );
}
