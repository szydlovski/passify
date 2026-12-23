import { useState } from "react";
import { useNavigate } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { api, type MovePlan, type Service } from "../../api";
import { describeError, Dialog, ENGINE, Help, useConfirm, useReadOnly, useToast } from "../../ui";
import { copyText } from "../../clipboard";

const MOVABLE = ["postgres", "mysql", "mariadb"];

// StackDatabaseMoves: move a compose stack's database, with its data, into
// a database service of its own.
export function StackDatabaseMoves({ s }: { s: Service }) {
  const readOnly = useReadOnly();
  const toast = useToast();
  const nav = useNavigate();
  const ask = useConfirm();
  const q = useQuery({ queryKey: ["compose-dbs", s.id, s.deployedRevision, s.activeOperationId], queryFn: () => api.composeDatabases(s.id), enabled: !!s.deployedRevision });
  const [open, setOpen] = useState("");
  const moving = q.data?.moving;
  const dbs = (q.data?.databases ?? []).filter((d) => MOVABLE.includes(d.engine));
  if (!moving && !dbs.length) return null;
  const toOp = (id: string) => nav(`../deployments?op=${id}`, { relative: "path" });
  return (
    <div className="card card-pad">
      <div className="card-title" style={{ display: "flex", alignItems: "center", gap: 6 }}>Databases
        <Help>A database service of its own gets daily dumps, version upgrades and connection details other services can use. The data comes along; the old volume is kept.</Help></div>
      {moving ? (
        <div className="op-row">
          <div className="top">
            <span><b className="mono">{moving.service}</b> <span className="muted">{moving.waiting ? `moved to ${moving.name}` : `moving to ${moving.name}`}</span></span>
            {moving.waiting && !readOnly && <button type="button" className="btn sm" disabled={!!s.activeOperationId} onClick={() => ask({
              title: `Cancel moving ${moving.service}?`, confirmLabel: "Start as before", busyLabel: "Starting",
              body: <>{s.name} starts again on its old database. {moving.name} stays until you delete it.</>,
              run: async () => { toOp((await api.cancelMoveDatabase(s.id, moving.service)).id); },
            })}>Cancel move…</button>}
          </div>
          {moving.waiting && <div style={{ fontSize: 13, color: "var(--warn)" }}>The stack is stopped. Take {moving.service} out of the compose file in Git, point the stack to <span className="mono">{moving.name}</span>, then deploy.</div>}
        </div>
      ) : dbs.map((d) => (
        <div key={d.service} className="op-row">
          <div className="top">
            <span><b className="mono">{d.service}</b> <span className="muted">· {ENGINE[d.engine]} {d.version}</span></span>
            {!readOnly && <button type="button" className="btn sm" disabled={!!d.problem || !!s.activeOperationId} title={d.problem} onClick={() => setOpen(d.service)}>Move out…</button>}
          </div>
        </div>
      ))}
      {open && <MoveDialog s={s} db={open} onClose={() => setOpen("")} onStarted={(id) => { setOpen(""); toast({ title: "Move started" }); toOp(id); }} />}
    </div>
  );
}

function MoveDialog({ s, db, onClose, onStarted }: { s: Service; db: string; onClose: () => void; onStarted: (op: string) => void }) {
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const plan = useQuery({ queryKey: ["move-plan", s.id, db, name], queryFn: () => api.planMoveDatabase(s.id, db, name || undefined), retry: false, gcTime: 0, placeholderData: (p) => p });
  const p = plan.data;
  const problem = err || (plan.error ? describe(plan.error) : "");
  const start = async () => {
    setBusy(true); setErr("");
    try {
      onStarted((await api.moveDatabase(s.id, db, name || p!.name)).id);
    } catch (e) {
      setErr(describe(e));
      setBusy(false);
    }
  };
  return (
    <Dialog title={`Move ${db} out of ${s.name}`} onClose={onClose} footer={<>
      <button type="button" className="btn" onClick={onClose}>Cancel</button>
      <button type="button" className={"btn primary" + (busy ? " busy" : "")} disabled={busy || !p || !!plan.error || plan.isFetching} onClick={start}>{busy ? "Starting…" : "Move"}</button>
    </>}>
      <label className="field"><span>New service</span>
        <input className="input mono" value={name} placeholder={p?.name ?? ""} onChange={(e) => { setErr(""); setName(e.target.value.toLowerCase().replace(/[^a-z0-9-]/g, "-")); }} />
        {p && <small>{ENGINE[p.engine]} {p.version}{p.databases.length ? <>, with <span className="mono">{p.databases.join(", ")}</span></> : null}</small>}</label>
      {!p && plan.isPending && <div className="muted" style={{ fontSize: 13 }}><span className="spinner" /> Reading the stack…</div>}
      {p && <PlanView p={p} stack={s.name} />}
      {problem && <div className="error-box">{problem}</div>}
    </Dialog>
  );
}

function PlanView({ p, stack }: { p: MovePlan; stack: string }) {
  const toast = useToast();
  const own = p.inline && !p.editProblem;
  return (
    <>
      <p style={{ fontSize: 13, margin: 0 }}>
        {own ? <>{stack} is stopped while the data is copied, then starts with the changed compose file.</>
          : <><b>{stack} stays stopped</b> from the copy until you deploy a compose file without {p.service}. Have the change ready, or cancel to start it as before.</>}
      </p>
      {p.editProblem ? <div className="error-box">Change the compose file yourself: {p.editProblem}. The new host is <span className="mono">{p.host}</span>.</div> : <>
        <div>
          <div className="section-label">Changes to the file</div>
          <ul style={{ margin: "4px 0 0", paddingLeft: 18, fontSize: 13 }}>
            {p.edit.changes.map((c) => <li key={c}>{c}</li>)}
            {p.variables?.map((v) => <li key={v}>variable <span className="mono">{v}</span> points to {p.host}</li>)}
          </ul>
        </div>
        {!!p.edit.check?.length && <div style={{ fontSize: 13, color: "var(--warn)" }}>Check by hand, {p.service} is mentioned there: {p.edit.check.join("; ")}.</div>}
        {!!p.lost?.length && <div style={{ fontSize: 13, color: "var(--warn)" }}>The new service doesn't get {p.lost.join(", ")}. Set what you need on it afterwards.</div>}
        <details>
          <summary style={{ fontSize: 13, cursor: "pointer" }}>Show the new file</summary>
          <pre className="diff code" style={{ maxHeight: 320, overflow: "auto", margin: "8px 0 0", whiteSpace: "pre" }}>{p.edit.file}</pre>
        </details>
        {!p.inline && <button type="button" className="btn sm" style={{ alignSelf: "flex-start" }} onClick={() => { copyText(p.edit.file).then(() => toast({ title: "Copied" })); }}>Copy new file</button>}
      </>}
    </>
  );
}

function describe(e: unknown): string {
  const m = describeError(e);
  return m.body ? `${m.title}: ${m.body}` : m.title;
}
