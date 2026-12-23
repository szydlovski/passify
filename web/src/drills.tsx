import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Drill, type DrillCheck, type DrillCopies } from "./api";
import { ago, describeError, Dialog, Help, useToast } from "./ui";
import { Waiting } from "./loading";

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
  if (!d) return <Waiting q={q} what="the restore drills" />;
  const last = d.drills.find((x) => x.state !== "running");
  return (
    <div className="card table-wrap">
      <div className="card-pad" style={{ paddingBottom: 8 }}>
        <div className="card-head">
          <div>
            <div className="card-title">Restore drills</div>
            <div className="muted" style={{ fontSize: 13, marginTop: 4 }}>
              {d.config.enabled ? `Every ${DAYS[d.config.weekday]} at ${hh(d.config.hour)}` : "Off"}: the newest of every backup is
              restored into throwaway containers with no network and checked. Copies in every storage location are checked too.
            </div>
          </div>
          <div className="actions" style={{ flexWrap: "nowrap" }}>
            <button type="button" className="btn sm ro-hide" onClick={() => setEditing(true)}>Schedule</button>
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

const LABEL = { passed: "Passed", failed: "Failed", skipped: "Skipped", unreachable: "Unreachable" } as const;

function Row({ name, sub, tone, state, children }: { name: string; sub: string; tone: string; state: string; children: React.ReactNode }) {
  return (
    <div style={{ padding: "12px 0", borderTop: "1px solid var(--line)", fontSize: 13, overflowWrap: "anywhere" }}>
      <div style={{ display: "flex", justifyContent: "space-between", alignItems: "flex-start", gap: 12 }}>
        <div style={{ minWidth: 0 }}><div className="svc-name">{name}</div><div className="faint mono" style={{ fontSize: 12 }}>{sub}</div></div>
        <span className={`pill ${tone}`}>{state}</span>
      </div>
      <div style={{ marginTop: 6 }}>{children}</div>
    </div>
  );
}

function CheckRow({ c }: { c: DrillCheck }) {
  const what = c.kind === "data" ? "Passify's data" : c.kind === "volume" ? "Volume" : c.kind === "bucket" ? "Bucket files" : c.kind === "sqlite" ? "SQLite database" : c.kind === "mariadb" || c.kind === "mysql" ? "MySQL dump" : c.kind === "mongo" ? "MongoDB dump" : "Postgres dump";
  return (
    <Row name={what + (c.service ? ` · ${c.service}` : "")} sub={c.file} tone={c.state === "passed" ? "ok" : c.state === "failed" ? "bad" : "idle"} state={LABEL[c.state]}>
      {c.result ?? <span style={{ color: "var(--bad-text)" }}>{c.error}</span>}
      <div className="faint" style={{ fontSize: 12 }}>Backed up {ago(c.backedUpAt)} · read from {c.from || (c.source === "s3" ? "S3" : "this server")} · {c.seconds.toFixed(1)} s</div>
    </Row>
  );
}

// CopiesRow is one storage location: are its copies there and intact?
function CopiesRow({ c }: { c: DrillCopies }) {
  const tone = { passed: "ok", failed: "bad", unreachable: "warn", skipped: "idle" }[c.state];
  return (
    <Row name={c.name} sub={`${c.files} ${c.files === 1 ? "copy" : "copies"}`} tone={tone} state={LABEL[c.state]}>
      {c.error ? <span style={{ color: c.state === "failed" ? "var(--bad-text)" : undefined }}>{c.error}</span> : "All there"}
      {c.sample && c.state === "passed" && <div className="faint" style={{ fontSize: 12 }}>Downloaded and compared: <span className="mono">{c.sample}</span></div>}
    </Row>
  );
}

function DrillDialog({ d, onClose }: { d: Drill; onClose: () => void }) {
  return (
    <Dialog title={`Restore drill · ${new Date(d.startedAt).toLocaleString()}`} onClose={onClose} footer={<button type="button" className="btn" onClick={onClose}>Close</button>}>
      <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
        <div><DrillState d={d} /></div>
        {d.error && <div className="error-box">{d.error}</div>}
        {d.checks.length > 0 && (
          <div>{d.checks.map((c) => <CheckRow key={c.file} c={c} />)}</div>
        )}
        {!!d.copies?.length && (
          <div>{d.copies.map((c) => <CopiesRow key={c.storage} c={c} />)}</div>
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
