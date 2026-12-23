import { useState } from "react";
import { Link } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { api, type Service } from "../../api";
import { EnvEditor } from "../../envEditor";
import { VarTransferSheet } from "../../serviceVarTransfer";
import type { Edit } from "./draft";

export function VariablesTab({ s, e }: { s: Service; e: Edit }) {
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
