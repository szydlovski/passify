import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Drill, type DrillCheck } from "./api";
import { ago, describeError, Dialog, Help, useToast } from "./ui";

const DAYS = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];
const hh = (h: number) => `${String(h).padStart(2, "0")}:00`;

function DrillState({ d }: { d: Pick<Drill, "state"> }) {
  const map = { passed: ["ok", "Passed"], failed: ["bad", "Failed"], running: ["info", "Running"], empty: ["idle", "Nothing to restore"] } as const;
  const [tone, label] = map[d.state] ?? ["idle", d.state];
  return <span className={`pill ${tone}`}><span className="dot" />{label}</span>;
}

// RestoreDrills: proof that backups come back. Every week Passify restores
// the newest copy of each backup into throwaway containers and checks what
// arrived; automatic updates wait for a pass.
export function RestoreDrills() {
  const qc = useQueryClient();
  const toast = useToast();
  const [open, setOpen] = useState<Drill | null>(null);
  const [editing, setEditing] = useState(false);
  const q = useQuery({ queryKey: ["drills"], queryFn: api.drills, refetchInterval: (x) => (x.state.data?.running ? 3000 : 60_000) });
  const d = q.data;
  const run = async () => {
    try {
      await api.runDrill();
      qc.invalidateQueries({ queryKey: ["drills"] });
    } catch (e) {
      toast({ title: describeError(e).title, body: describeError(e).body, bad: true });
    }
  };
  if (q.error) return <div className="error-box">{describeError(q.error).title}</div>;
  if (!d) return null;
  const last = d.drills.find((x) => x.state !== "running");
  return (
    <div className="card table-wrap">
      <div className="card-pad" style={{ paddingBottom: 8 }}>
        <div className="card-head">
          <div>
            <div className="card-title">Restore drills</div>
            <div className="muted" style={{ fontSize: 13, marginTop: 4 }}>
              {d.config.enabled ? `Every ${DAYS[d.config.weekday]} at ${hh(d.config.hour)}` : "Off"}: the newest copy of every backup is read
              (from S3 when it went offsite), decrypted and restored into throwaway containers with no network, then checked and removed.
            </div>
          </div>
          <div className="actions" style={{ flexWrap: "nowrap" }}>
            <button type="button" className="btn sm" onClick={() => setEditing(true)}>Schedule</button>
            <button type="button" className="btn sm primary" disabled={!!d.running} onClick={run}>{d.running ? <><span className="spinner" /> Restoring…</> : "Run drill now"}</button>
          </div>
        </div>
        {!d.gate.ok && (
          <div className="notice" style={{ marginTop: 10, fontSize: 13 }}>
            Automatic updates are on hold: {d.gate.why}.
          </div>
        )}
      </div>
      {d.drills.length === 0 ? (
        <div className="muted" style={{ padding: "0 20px 18px", fontSize: 13 }}>No drill has run yet. Run one to see your backups come back.</div>
      ) : (
        <table className="t">
          <thead><tr><th>Drill</th><th>Result</th><th>Restored</th><th>Took</th></tr></thead>
          <tbody>
            {d.drills.slice(0, 8).map((x) => (
              <tr key={x.id} className="row-link" onClick={() => setOpen(x)}>
                <td><span title={new Date(x.startedAt).toLocaleString()}>{ago(x.startedAt)}</span> <span className="faint">· {x.trigger === "schedule" ? "scheduled" : x.trigger}</span></td>
                <td><DrillState d={x} /></td>
                <td className="muted">{x.checks.length ? `${x.checks.filter((c) => c.state === "passed").length} of ${x.checks.length} files` : "—"}</td>
                <td className="muted mono">{x.finishedAt ? `${Math.max(1, Math.round((Date.parse(x.finishedAt) - Date.parse(x.startedAt)) / 1000))} s` : "…"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {last && last.state === "failed" && !open && (
        <div className="error-box" style={{ margin: "0 20px 18px" }}>{last.error}</div>
      )}
      {open && <DrillDialog d={d.drills.find((x) => x.id === open.id) ?? open} onClose={() => setOpen(null)} />}
      {editing && <ScheduleDialog value={d.config} onClose={() => setEditing(false)} />}
    </div>
  );
}

function CheckRow({ c }: { c: DrillCheck }) {
  const what = c.kind === "data" ? "Passify's data" : c.kind === "volume" ? "Volume" : c.kind === "sqlite" ? "SQLite database" : c.kind === "mariadb" || c.kind === "mysql" ? "MySQL dump" : c.kind === "mongo" ? "MongoDB dump" : "Postgres dump";
  return (
    <tr>
      <td><div className="svc-name">{what}{c.service ? ` · ${c.service}` : ""}</div><div className="svc-sub mono" style={{ overflowWrap: "anywhere" }}>{c.file}</div></td>
      <td><span className={`pill ${c.state === "passed" ? "ok" : c.state === "failed" ? "bad" : "idle"}`}><span className="dot" />{c.state}</span></td>
      <td style={{ fontSize: 13 }}>{c.result ?? <span style={{ color: "var(--bad-text)" }}>{c.error}</span>}
        <div className="faint" style={{ fontSize: 12 }}>backed up {ago(c.backedUpAt)} · read from {c.source === "s3" ? "S3" : "this server"} · {c.seconds.toFixed(1)} s</div></td>
    </tr>
  );
}

function DrillDialog({ d, onClose }: { d: Drill; onClose: () => void }) {
  return (
    <Dialog title={`Restore drill · ${new Date(d.startedAt).toLocaleString()}`} onClose={onClose} footer={<button type="button" className="btn" onClick={onClose}>Close</button>}>
      <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
        <div><DrillState d={d} /></div>
        {d.error && <div className="error-box">{d.error}</div>}
        {d.checks.length > 0 && (
          <div className="table-wrap"><table className="t"><tbody>{d.checks.map((c) => <CheckRow key={c.file} c={c} />)}</tbody></table></div>
        )}
      </div>
    </Dialog>
  );
}

function ScheduleDialog({ value, onClose }: { value: { enabled: boolean; weekday: number; hour: number }; onClose: () => void }) {
  const qc = useQueryClient();
  const toast = useToast();
  const [v, setV] = useState(value);
  const save = async () => {
    try {
      await api.setDrills(v);
      qc.invalidateQueries({ queryKey: ["drills"] });
      onClose();
    } catch (e) {
      toast({ title: describeError(e).title, body: describeError(e).body, bad: true });
    }
  };
  return (
    <Dialog title="Restore drill schedule" size="sm" onClose={onClose}
      footer={<><button type="button" className="btn" onClick={onClose}>Cancel</button><button type="button" className="btn primary" onClick={save}>Save</button></>}>
      <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
        <label className="check"><input type="checkbox" checked={v.enabled} onChange={(e) => setV({ ...v, enabled: e.target.checked })} /> Run a drill every week</label>
        <div style={{ display: "flex", gap: 12 }}>
          <label className="field"><span>Day</span>
            <select className="input" value={v.weekday} onChange={(e) => setV({ ...v, weekday: +e.target.value })}>
              {DAYS.map((d, i) => <option key={d} value={i}>{d}</option>)}
            </select>
          </label>
          <label className="field" style={{ width: 120 }}><span>At (server time)</span>
            <select className="input" value={v.hour} onChange={(e) => setV({ ...v, hour: +e.target.value })}>
              {Array.from({ length: 24 }, (_, h) => <option key={h} value={h}>{hh(h)}</option>)}
            </select>
          </label>
        </div>
        <div className="muted" style={{ fontSize: 13, display: "flex", alignItems: "center", gap: 6 }}>Pick a time after the night's backups.
          <Help>A failed drill sends a critical alert, and automatic updates wait until a drill passes.</Help></div>
      </div>
    </Dialog>
  );
}
