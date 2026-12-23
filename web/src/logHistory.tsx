import { useState } from "react";
import { Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type LogsIntegration } from "./api";
import { describeError, Sheet, useConfirm, useToast } from "./ui";
import { Waiting } from "./loading";

// Log history: Vector ships every container's output to VictoriaLogs (run
// here) or to a store you already have, and each service's Logs tab
// searches it.

type Where = "here" | "victorialogs" | "loki";

export function LogHistoryCard() {
  const q = useQuery({ queryKey: ["logs-integration"], queryFn: api.logsIntegration });
  const [open, setOpen] = useState(false);
  const d = q.data;
  if (!d) return <Waiting q={q} what="the log history settings" />;
  const where = !d.configured ? "" : !d.url ? `VictoriaLogs on this server, kept ${d.retention}` : `${d.store === "loki" ? "Loki" : "VictoriaLogs"} at ${d.url}`;
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div className="card-title">Log history</div>
        <button type="button" className="btn sm" onClick={() => setOpen(true)}>{d.configured ? "Change" : "Set up"}</button>
      </div>
      <div style={{ fontSize: 14, lineHeight: 1.6, color: "var(--text-2)" }}>
        The Logs tab shows recent output straight from Docker. With log history, Vector also ships it to a log store, so each service's Logs tab can search past restarts and deploys.
      </div>
      {d.configured && (
        <div className="op-row">
          <div className="top"><span style={{ fontWeight: 600 }}>{where}</span>
            <Link to={`/p/${d.project}`} className="muted" style={{ fontSize: 13 }}>{d.services.map((s) => `${s.name} ${s.status?.state ?? ""}`.trim()).join(" · ") || "No services"}</Link></div>
        </div>
      )}
      {open && <LogSheet d={d} onClose={() => setOpen(false)} />}
    </div>
  );
}

function LogSheet({ d, onClose }: { d: LogsIntegration; onClose: () => void }) {
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const [where, setWhere] = useState<Where>(!d.configured || !d.url ? "here" : d.store === "loki" ? "loki" : "victorialogs");
  const [retention, setRetention] = useState(d.retention ?? "30d");
  const [url, setUrl] = useState(d.url ?? "");
  const [user, setUser] = useState(d.user ?? "");
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<{ title: string; body?: string } | null>(null);
  const save = async () => {
    setBusy(true);
    setErr(null);
    try {
      await api.setupLogs(where === "here" ? { store: "victorialogs", retention } : { store: where, url: url.trim(), user: user.trim(), password });
      await qc.invalidateQueries({ queryKey: ["logs-integration"] });
      toast({ title: "Setting up log history", body: `Deploying the ${d.project} project's services.` });
      onClose();
    } catch (e) {
      setErr(describeError(e));
    } finally {
      setBusy(false);
    }
  };
  const remove = async () => {
    const ok = await ask({
      title: "Turn off log history?", danger: true, confirmLabel: "Turn off", busyLabel: "Turning off",
      body: <>The Logs tab stops offering history. The <span className="mono">{d.project}</span> project keeps running, with what it stored, until you delete it.</>,
      run: async () => { await api.removeLogs(); await qc.invalidateQueries({ queryKey: ["logs-integration"] }); },
    });
    if (ok) onClose();
  };
  return (
    <Sheet title="Log history" onClose={onClose} footer={<>
      {d.configured && <button type="button" className="btn danger" style={{ marginRight: "auto" }} disabled={busy} onClick={remove}>Turn off…</button>}
      <button type="button" className="btn primary" disabled={busy || (where !== "here" && !url.trim())} onClick={save}>{busy ? <><span className="spinner" /> Deploying…</> : d.configured ? "Save and redeploy" : "Set up"}</button>
    </>}>
      <div className="muted" style={{ fontSize: 13 }}>
        Passify deploys Vector, and VictoriaLogs unless you use your own store, as services of the <span className="mono">{d.project}</span> project. Vector reads the Docker logs of every Passify service; history starts from now.
      </div>
      <div className="preset-grid">
        {([["here", "VictoriaLogs here", "Runs on this server, in a volume"], ["victorialogs", "Your VictoriaLogs", "Ship to a server you run"], ["loki", "Your Loki", "Ship to Loki or Grafana Cloud"]] as const).map(([id, t, sub]) => (
          <button key={id} type="button" className={"choice sm" + (where === id ? " on" : "")} onClick={() => setWhere(id)}><b>{t}</b><span>{sub}</span></button>
        ))}
      </div>
      {where === "here" ? (
        <label className="field" style={{ width: 160 }}><span>Keep for</span>
          <select className="input" value={retention} onChange={(e) => setRetention(e.target.value)}>
            {["7d", "14d", "30d", "90d", "365d"].map((x) => <option key={x} value={x}>{x.replace("d", " days")}</option>)}
            {!["7d", "14d", "30d", "90d", "365d"].includes(retention) && <option value={retention}>{retention}</option>}
          </select>
        </label>
      ) : (
        <>
          <label className="field"><span>URL</span>
            <input className="input mono" value={url} onChange={(e) => setUrl(e.target.value)} placeholder={where === "loki" ? "https://logs-prod.grafana.net" : "https://victorialogs.example.com"} /></label>
          <div className="row">
            <label className="field" style={{ flex: 1 }}><span>User (optional)</span><input className="input mono" value={user} onChange={(e) => setUser(e.target.value)} /></label>
            <label className="field" style={{ flex: 1 }}><span>Password or token</span>
              <input className="input mono" type="password" autoComplete="off" value={password} onChange={(e) => setPassword(e.target.value)} placeholder={d.hasPassword && user === d.user ? "unchanged" : ""} /></label>
          </div>
        </>
      )}
      {err && <div className="error-box"><b>{err.title}</b>{err.body && <div>{err.body}</div>}</div>}
    </Sheet>
  );
}
