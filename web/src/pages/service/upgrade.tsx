import { useState } from "react";
import { useNavigate } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Service } from "../../api";
import { ActionButton, describeError, Dialog, ENGINE, Help, useConfirm, useReadOnly, useToast } from "../../ui";
import { newerVersions } from "../../versions";

const UPGRADABLE = ["postgres", "mysql", "mariadb"];

// DatabaseUpgrade: move a database to a new major version, and the old
// copies of its data that upgrades left.
export function DatabaseUpgrade({ s }: { s: Service }) {
  const readOnly = useReadOnly();
  const nav = useNavigate();
  const toast = useToast();
  const [open, setOpen] = useState(false);
  const [version, setVersion] = useState("");
  const [image, setImage] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const d = s.spec?.database;
  if (!d || d.shared || !UPGRADABLE.includes(d.engine ?? "postgres")) return null;
  const engine = d.engine ?? "postgres";
  const offers = newerVersions(engine, d.version);
  const show = () => { setVersion(offers[0] ?? ""); setImage(""); setErr(""); setOpen(true); };
  const start = async () => {
    setBusy(true); setErr("");
    try {
      const op = await api.upgradeDatabase(s.id, { version: version.trim(), image: image.trim() || undefined });
      setOpen(false);
      toast({ title: "Upgrade started", body: `${s.name} to ${ENGINE[engine]} ${version}` });
      nav(`../deployments?op=${op.id}`, { relative: "path" });
    } catch (e) {
      const m = describeError(e);
      setErr(m.body ? `${m.title}: ${m.body}` : m.title);
    } finally {
      setBusy(false);
    }
  };
  return (
    <>
      <div className="card card-pad">
        <div className="card-head">
          <div>
            <div className="card-title" style={{ display: "flex", alignItems: "center", gap: 6 }}>Version
              <Help>A new major version can't read the old one's files, so Passify copies all data into a new volume and compares both before it switches. If anything fails, the old version starts again.</Help></div>
            <div className="muted" style={{ fontSize: 13 }}>{ENGINE[engine]} {d.version}{d.image ? <>, image <span className="mono">{d.image}</span></> : null}</div>
          </div>
          {!readOnly && <button type="button" className="btn sm" disabled={!s.deployedRevision || !!s.activeOperationId} onClick={show}>Upgrade…</button>}
        </div>
      </div>
      <KeptCopies s={s} />
      {open && (
        <Dialog title={`Upgrade ${s.name}`} onClose={() => setOpen(false)} size="sm" footer={<>
          <button type="button" className="btn" onClick={() => setOpen(false)}>Cancel</button>
          <button type="button" className={"btn primary" + (busy ? " busy" : "")} disabled={busy || !version.trim() || (!!d.image && !image.trim())} onClick={start}>{busy ? "Starting…" : "Upgrade"}</button>
        </>}>
          <label className="field"><span>New version</span>
            <input className="input mono" list="db-versions" value={version} autoFocus onChange={(e) => setVersion(e.target.value)} />
            <datalist id="db-versions">{offers.map((v) => <option key={v} value={v} />)}</datalist>
            <small>Now {d.version}. Any newer version of the official image works.</small></label>
          {d.image && <label className="field"><span>Image</span>
            <input className="input mono" value={image} placeholder={d.image} onChange={(e) => setImage(e.target.value)} />
            <small>The same image for the new version, with the extensions this database uses.</small></label>}
          <p className="muted" style={{ fontSize: 13, margin: 0 }}>The database is unavailable while its data is copied: a few seconds for a small one, longer for a big one. The old data stays for 7 days.</p>
          <p className="muted" style={{ fontSize: 13, margin: 0 }}>Not copied: {engine === "postgres" ? "replication slots, certificates, an edited pg_hba.conf and what is in template1. Subscriptions are copied switched off." : "remote servers (CREATE SERVER), plugins, components and loadable functions."} The log names what this database has.</p>
          {err && <div className="error-box">{err}</div>}
        </Dialog>
      )}
    </>
  );
}

// KeptCopies lists old copies of a service's data, with the ways out.
export function KeptCopies({ s }: { s: Service }) {
  const qc = useQueryClient();
  const nav = useNavigate();
  const ask = useConfirm();
  const readOnly = useReadOnly();
  const kept = useQuery({ queryKey: ["service", s.id, "kept", s.deployedRevision], queryFn: () => api.kept(s.id) });
  if (!kept.data?.length) return null;
  const day = (t: string) => new Date(t).toLocaleDateString(undefined, { day: "numeric", month: "long" });
  return (
    <div className="card card-pad">
      <div className="card-title" style={{ display: "flex", alignItems: "center", gap: 6 }}>Old data
        <Help>What the service ran on before an upgrade or a move to another server. It isn't updated any more, and is deleted when its time is over.</Help></div>
      {kept.data.map((k) => (
        <div key={k.id} className="op-row" style={{ flexDirection: "row", alignItems: "center", justifyContent: "space-between", gap: 8, flexWrap: "wrap" }}>
          <div>
            <div style={{ fontWeight: 500, fontSize: 13 }}>{k.label.charAt(0).toUpperCase() + k.label.slice(1)}</div>
            <div className="meta">{k.external ? `Left ${day(k.since)}` : `Deleted on ${day(k.until)}`}</div>
          </div>
          {!readOnly && <div style={{ display: "flex", gap: 8 }}>
            {k.kind !== "move" && <ActionButton label="Go back" busyLabel="Going back" kind="go back" variant="sm" service={s}
              confirm={{ title: `Go back to ${k.label}?`, danger: true, body: <>{s.name} runs on this copy again. Everything written since {day(k.since)} is missing from it; that newer data is kept for 7 days in turn.</> }}
              run={() => api.restoreKept(s.id, k.id)} onStarted={(o) => nav(`../deployments?op=${o.id}`, { relative: "path" })} />}
            <button type="button" className="btn sm" onClick={() => ask({
              title: `Delete the ${k.label} copy?`, danger: true, confirmLabel: "Delete", busyLabel: "Deleting",
              body: <>{k.external ? "Passify forgets it; its volume was there before Passify and stays." : "The old data is deleted for good. The service itself is not touched."}</>,
              run: async () => { await api.deleteKept(s.id, k.id); await qc.invalidateQueries({ queryKey: ["service", s.id, "kept"] }); },
            })}>Delete…</button>
          </div>}
        </div>
      ))}
    </div>
  );
}
