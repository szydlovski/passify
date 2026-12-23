import type { ReactNode } from "react";
import type { PgDatabase, Service } from "../../api";
import { Icon, Help, useToast, ENGINE, ENGINE_PORT } from "../../ui";
import type { Edit } from "./draft";
import { copyText } from "../../clipboard";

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

export function DatabasesTab({ s, e }: { s: Service; e: Edit }) {
  const toast = useToast();
  const p = e.draft.database ?? { engine: "postgres" as const, version: "" };
  const dbs = p.databases ?? [];
  const redis = p.engine === "redis";
  const saved = new Set((s.spec?.database?.databases ?? []).map((d) => d.name));
  const setDb = (i: number, patch: Partial<PgDatabase>) =>
    e.set((d) => ({ ...d, database: { ...d.database!, databases: (d.database?.databases ?? []).map((x, j) => (j === i ? { ...x, ...patch } : x)) } }));
  const copy = (t: string) => { copyText(t).then(() => toast({ title: "Copied", body: t })); };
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
