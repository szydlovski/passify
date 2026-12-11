// Shared variables of an environment: one place for values several
// services need (an OIDC issuer, a NATS URL). Services refer to them as
// ${{env.NAME}}; other services are reachable as ${{name.host}}, and
// database connection strings as ${{db.url}} or ${{db.<database>.url}}.
import { useMemo, useState } from "react";
import { Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, ref, type Service } from "./api";
import { EnvEditor } from "./envEditor";
import { describeError, Icon, useConfirm, useToast } from "./ui";

export function SharedVariables({ project, env, services }: { project: string; env: string; services: Service[] }) {
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const q = useQuery({ queryKey: ["envvars", project, env], queryFn: () => api.envVars(project, env) });
  const [draft, setDraft] = useState<Record<string, string> | null>(null);
  const saved = q.data?.vars ?? {};
  const cur = draft ?? saved;
  const dirty = draft !== null && JSON.stringify(sortObj(draft)) !== JSON.stringify(sortObj(saved));

  const changed = useMemo(() => {
    const out: string[] = [];
    for (const k of new Set([...Object.keys(saved), ...Object.keys(cur)])) if (saved[k] !== cur[k]) out.push(k);
    return out.sort();
  }, [saved, cur]);

  if (q.error) return <div className="error-box">{describeError(q.error).title}</div>;
  if (!q.data) return <div className="muted"><span className="spinner" /> Loading…</div>;
  const usedBy = q.data.usedBy ?? {};
  const affected = [...new Set(changed.flatMap((k) => usedBy[k] ?? []))].sort();

  const save = async () => {
    let redeploy: string[] = [];
    const ok = await ask({
      title: `Save shared variables of ${env}?`, confirmLabel: "Save", busyLabel: "Saving",
      body: (
        <>
          <div>Changed: {changed.map((k) => <span key={k} className="mono chip">{k}</span>)}</div>
          <div style={{ marginTop: 8 }}>
            {affected.length
              ? <>Used by {affected.map((s) => <b key={s}>{s} </b>)}. They pick up the change on their next deploy; you can redeploy them right after saving.</>
              : "No service uses these yet."}
          </div>
        </>
      ),
      run: async () => {
        const res = await api.putEnvVars(project, env, cur, q.data!.revision);
        redeploy = res.redeploy;
        qc.setQueryData(["envvars", project, env], res.variables);
        qc.invalidateQueries({ queryKey: ["activity"] });
      },
    });
    if (!ok) return;
    setDraft(null);
    if (redeploy.length) {
      const go = await ask({
        title: `Redeploy ${redeploy.length} service${redeploy.length > 1 ? "s" : ""}?`, confirmLabel: "Redeploy", busyLabel: "Starting",
        body: <>{redeploy.join(", ")} use the variables you changed. Redeploying rolls the new values out now.</>,
        run: async () => {
          for (const name of redeploy) await api.action(`${project}.${env}.${name}`, "deploy");
        },
      });
      if (go) toast({ title: "Redeploying", body: redeploy.join(", ") });
    } else toast({ title: "Shared variables saved" });
  };

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
      <div className="card card-pad">
        <div className="card-head">
          <div>
            <div className="card-title">Shared variables · {env}</div>
            <div className="muted" style={{ fontSize: 13 }}>
              Values several services need. A service uses one as <span className="mono">{"${{env.NAME}}"}</span> in its variables or build arguments.
              {q.data.revision > 0 && <> Revision {q.data.revision}, saved by {q.data.actor}.</>}
            </div>
          </div>
        </div>
        <EnvEditor key={q.data.revision} value={cur} onChange={setDraft} />
        {Object.keys(usedBy).length > 0 && (
          <div className="used-by">
            {Object.entries(usedBy).map(([k, svcs]) => (
              <div key={k}><span className="mono">{k}</span> <span className="muted">→</span> {svcs.map((s) => (
                <Link key={s} to={`/p/${project}/${env}/${s}/variables`} className="chip">{s}</Link>
              ))}</div>
            ))}
          </div>
        )}
      </div>

      <ReferenceGuide services={services} />

      {dirty && (
        <div className="save-bar" role="region" aria-label="Unsaved changes">
          <span><b>Unsaved changes</b> <span className="muted">· {changed.length} variable{changed.length > 1 ? "s" : ""}</span></span>
          <span style={{ display: "flex", gap: 8 }}>
            <button type="button" className="btn" onClick={() => setDraft(null)}>Discard</button>
            <button type="button" className="btn primary" onClick={save}>Review & save</button>
          </span>
        </div>
      )}
    </div>
  );
}

// ReferenceGuide lists what services of this environment can point at, so
// nobody has to guess the syntax or copy a connection string.
function ReferenceGuide({ services }: { services: Service[] }) {
  const toast = useToast();
  const rows: { ref: string; what: string; svc: Service }[] = [];
  for (const s of services) {
    rows.push({ ref: `${s.name}.host`, what: "its name on this environment's network", svc: s });
    if (s.kind === "database" && s.spec?.database) {
      const p = s.spec.database;
      rows.push({ ref: `${s.name}.url`, what: p.engine === "redis" ? "connection URL" : `connection URL as ${p.user} to ${p.database ?? s.name}`, svc: s });
      for (const d of p.databases ?? []) rows.push({ ref: `${s.name}.${d.name}.url`, what: `connection URL as ${d.user ?? d.name} to ${d.name}`, svc: s });
    }
  }
  if (!rows.length) return null;
  const copy = (r: string) => {
    navigator.clipboard.writeText(`\${{${r}}}`);
    toast({ title: "Copied", body: `\${{${r}}}` });
  };
  return (
    <div className="card card-pad">
      <div className="card-title">References</div>
      <div className="muted" style={{ fontSize: 13 }}>
        Put these in a service's variables instead of copying values. They're filled in when the service deploys, so a changed password or name reaches every service on its next deploy.
        Database references also have <span className="mono">.user</span>, <span className="mono">.password</span>, <span className="mono">.name</span> and <span className="mono">.port</span>.
      </div>
      <table className="t">
        <tbody>
          {rows.map((r) => (
            <tr key={r.ref}>
              <td><span className="mono">{`\${{${r.ref}}}`}</span></td>
              <td className="muted">{r.what}</td>
              <td style={{ textAlign: "right" }}>
                <Link to={`/p/${r.svc.project}/${r.svc.environment}/${r.svc.name}`} className="muted" style={{ marginRight: 12 }}>{ref(r.svc)}</Link>
                <button type="button" className="icon-btn" title="Copy" onClick={() => copy(r.ref)}><Icon name="copy" size={14} /></button>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function sortObj(o: Record<string, string>) {
  return Object.fromEntries(Object.entries(o).sort(([a], [b]) => a.localeCompare(b)));
}
