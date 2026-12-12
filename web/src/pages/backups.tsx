import { markKeySaved } from "../onboarding";
import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type BackupItem, type BackupKind, type BackupRun, type Backups as BackupsInfo, } from "../api";
import { StorageField } from "../storage";
import { RestoreDrills } from "../drills";
import { bytes } from "../metrics";
import { ago, Crumbs, describeError, Dialog, Icon, Sheet, useToast } from "../ui";

// Two separate backup systems, same pattern:
//   - Passify itself: its data directory, nightly, on by default.
//   - Client apps: only the databases and volumes you pick, per service.
// Both are encrypted with the backup key and kept here and/or in a storage location (S3).
export function Backups() {
  const [sheet, setSheet] = useState<null | "system" | "apps" | "key">(null);
  const q = useQuery({
    queryKey: ["backups"], queryFn: api.backups,
    refetchInterval: (query) => (query.state.data?.system.running || query.state.data?.apps.running ? 3000 : 30_000),
  });
  const d = q.data;
  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Backups" }]} /></div>
      <div className="page-head">
        <div className="title-row"><h1>Backups</h1></div>
      </div>
      {q.error && <div className="error-box">{describeError(q.error).title}</div>}
      {d && (
        <div style={{ maxWidth: 960, display: "flex", flexDirection: "column", gap: 16 }}>
          {d.system.warning && <div className="error-box">{capitalize(d.system.warning)}.</div>}
          {d.apps.warning && <div className="error-box">{capitalize(d.apps.warning)}.</div>}
          <JobList info={d} onSettings={setSheet} />
          <RestoreDrills />
          <div className="list-head"><span className="section-label">Recent runs</span></div>
          <Runs kind="system" info={d} />
          <Runs kind="apps" info={d} />
          <RestoreHelp />
        </div>
      )}
      {d && <SettingsSheets which={sheet} info={d} onClose={() => setSheet(null)} />}
    </>
  );
}

// JobList is the summary: Passify's own job first, then one row per
// service job, each linking to where it is configured.
function JobList({ info, onSettings }: { info: BackupsInfo; onSettings: (s: "system" | "apps" | "key") => void }) {
  const lastFor = (id: string) => info.apps.runs.find((r) => r.items.some((it) => it.serviceId === id));
  const sizeOf = (r: BackupRun | undefined, id?: string) => r ? r.items.filter((it) => !id || it.serviceId === id).reduce((n, it) => n + (it.size ?? 0), 0) : 0;
  const lastSys = info.system.runs[0];
  return (
    <div className="card table-wrap">
      <div className="card-pad" style={{ paddingBottom: 8 }}>
        <div className="card-head">
          <div className="card-title">Jobs</div>
          <div className="actions" style={{ flexWrap: "nowrap" }}>
            <button type="button" className="btn sm" onClick={() => onSettings("apps")}>App storage</button>
            <button type="button" className="btn sm" onClick={() => onSettings("key")}>Backup key</button>
          </div>
        </div>
      </div>
      <table className="t">
        <thead><tr><th>What</th><th>Schedule</th><th>Last run</th><th>Size</th><th></th></tr></thead>
        <tbody>
          <tr className="row-link" onClick={() => onSettings("system")}>
            <td><div className="svc-name">Passify</div><div className="svc-sub">Its database, master key and token</div></td>
            <td>{info.system.enabled ? `Daily ${hh(info.system.hour)}` : <span className="faint">Off</span>}{info.system.storage ? " · " + info.system.storage.name : ""}</td>
            <td>{lastSys ? <><RunState r={lastSys} /> <span className="muted">{ago(lastSys.startedAt)}</span></> : <span className="faint">—</span>}</td>
            <td className="muted">{lastSys ? bytes(sizeOf(lastSys)) : ""}</td>
            <td style={{ textAlign: "right" }}><Section kind="system" info={info} compact /></td>
          </tr>
          {info.apps.services.map((svc) => {
            const p = svc.policy;
            const on = !!p?.enabled && (p.databases?.length ?? 0) + (p.volumes?.length ?? 0) > 0;
            const last = lastFor(svc.serviceId);
            const [pr, en, nm] = svc.service.split(".");
            return (
              <tr key={svc.serviceId}>
                <td><Link to={`/p/${pr}/${en}/${nm}/backups`} className="svc-name">{pr} / {nm}</Link>
                  <div className="svc-sub">{[...(p?.databases ?? []).map((x) => "db " + x), ...(p?.volumes ?? []).map((x) => "vol " + x)].join(", ") || "Nothing picked"} · {en}</div></td>
                <td>{on ? `Daily ${hh(p!.hour)}` : <span className="faint">{p && !p.enabled ? "Paused" : "Off"}</span>}</td>
                <td>{last ? <><RunState r={{ ...last, state: last.items.some((it) => it.serviceId === svc.serviceId && it.error && !it.error.endsWith("not backed up")) ? "failed" : last.state }} /> <span className="muted">{ago(last.startedAt)}</span></> : <span className="faint">—</span>}</td>
                <td className="muted">{last ? bytes(sizeOf(last, svc.serviceId)) : ""}</td>
                <td style={{ textAlign: "right" }}><Link to={`/p/${pr}/${en}/${nm}/backups`} className="btn sm">Configure</Link></td>
              </tr>
            );
          })}
        </tbody>
      </table>
      {info.apps.services.length === 0 && <div className="muted" style={{ padding: "0 20px 18px", fontSize: 13 }}>No service has a database or a named volume yet.</div>}
    </div>
  );
}

function SettingsSheets({ which, info, onClose }: { which: "system" | "apps" | "key" | null; info: BackupsInfo; onClose: () => void }) {
  if (!which) return null;
  if (which === "system") return (
    <Sheet title="Passify backup" wide onClose={onClose}>
      <div className="muted" style={{ fontSize: 13 }}>Passify's own state: its database (projects, services, settings, sealed secrets), master key and API token. Your apps' data is not in it.</div>
      <SystemSchedule info={info} />
    </Sheet>
  );
  if (which === "apps") return (
    <Sheet title="App backup storage" wide onClose={onClose}>
      <div className="muted" style={{ fontSize: 13 }}>Where service backups go. What each service backs up, and when, is set on its Backups tab.</div>
      <AppDestination info={info} />
    </Sheet>
  );
  return <Sheet title="Backup key" onClose={onClose}><KeyCard /></Sheet>;
}

const capitalize = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);
const hh = (h: number) => String(h).padStart(2, "0") + ":00";
const sys = (info: BackupsInfo, kind: BackupKind) => (kind === "system" ? info.system : info.apps);

function Section({ title, kind, info, about, compact }: { title?: string; kind: BackupKind; info: BackupsInfo; about?: string; compact?: boolean }) {
  const qc = useQueryClient();
  const toast = useToast();
  const [starting, setStarting] = useState(false);
  const s = sys(info, kind);
  const nothing = kind === "apps" && !info.apps.services.some((x) => x.policy?.enabled);
  const run = async () => {
    setStarting(true);
    try {
      await api.runBackup(kind);
      toast({ title: kind === "system" ? "Backing up Passify" : "Backing up client apps" });
      await qc.invalidateQueries({ queryKey: ["backups"] });
    } catch (e) {
      toast({ title: describeError(e).title, body: describeError(e).body, bad: true });
    } finally {
      setStarting(false);
    }
  };
  if (compact) return (
    <button type="button" className="btn sm" onClick={(e) => { e.stopPropagation(); void run(); }} disabled={!!s.running || starting}>
      {starting || s.running ? <><span className="spinner" /> Backing up…</> : "Back up now"}
    </button>
  );
  return (
    <div>
      <div style={{ display: "flex", alignItems: "center", gap: 12 }}>
        <h2 style={{ margin: 0, fontSize: 18 }}>{title}</h2>
        {s.running && <span className="pill info"><span className="spinner" /> running</span>}
        <button type="button" className="btn" style={{ marginLeft: "auto" }} onClick={run} disabled={!!s.running || starting || nothing}
          title={nothing ? "Pick what to back up first" : undefined}>
          {starting || s.running ? <><span className="spinner" /> Backing up…</> : "Back up now"}
        </button>
      </div>
      <div className="muted" style={{ fontSize: 13, marginTop: 4 }}>{about}</div>
    </div>
  );
}

export function Runs({ kind, info, serviceId }: { kind: BackupKind; info: BackupsInfo; serviceId?: string }) {
  const [restore, setRestore] = useState<{ run: BackupRun; item: BackupItem } | null>(null);
  // For one service: only the runs that included it, and only its items.
  const runs = sys(info, kind).runs
    .map((r) => (serviceId ? { ...r, items: r.items.filter((it) => it.serviceId === serviceId) } : r))
    .filter((r) => !serviceId || r.items.length > 0);
  if (runs.length === 0) {
    return (
      <div className="card card-pad">
        <div className="card-title">No backups yet</div>
        <div className="muted" style={{ fontSize: 13 }}>
          {kind === "system" && info.system.enabled ? `The first runs tonight at ${hh(info.system.hour)}, server time. ` : ""}
          Use “Back up now” to make one right away and check it works.
        </div>
      </div>
    );
  }
  return (
    <div className="card table-wrap">
      <table className="t">
        <thead><tr><th>Run</th><th>Contents</th><th>Where</th></tr></thead>
        <tbody>
          {runs.map((r) => (
            <tr key={r.id}>
              <td style={{ verticalAlign: "top", whiteSpace: "nowrap" }}>
                <div><RunState r={r} /> <span title={r.startedAt}>{ago(r.startedAt)}</span></div>
                <div className="faint" style={{ fontSize: 12 }}>{r.trigger === "schedule" ? "scheduled" : `by ${r.trigger}`}</div>
              </td>
              <td style={{ verticalAlign: "top", width: "100%" }}>
                {r.items.map((it, i) => (
                  <div key={it.name || i} style={{ fontSize: 13, display: "flex", gap: 8, alignItems: "center", minHeight: 30, flexWrap: "wrap" }}>
                    <span className={it.error ? "bad-text" : ""}><ItemLabel it={it} /></span>
                    <span className="faint">{it.size ? bytes(it.size) : ""}{it.verified ? " · verified" : ""}</span>
                    {it.error && <span className={it.error.endsWith("not backed up") ? "faint" : "bad-text"} style={{ fontSize: 12 }}>{it.error}</span>}
                    <span style={{ marginLeft: "auto", display: "flex", gap: 6 }}>
                      {it.verified && r.local && (
                        <a className="btn sm" href={`/api/v1/backups/${kind}/runs/${r.id}/files/${encodeURIComponent(it.name)}`} title={`Download ${it.name} (encrypted)`}
                          aria-label={`Download ${it.name}`}>
                          <Icon name="download" size={14} />
                        </a>
                      )}
                      {it.verified && (isDump(it) || it.kind === "volume") && (
                        <button type="button" className="btn sm" onClick={() => setRestore({ run: r, item: it })}>Restore…</button>
                      )}
                    </span>
                  </div>
                ))}
                {r.state === "running" && <div className="faint" style={{ fontSize: 12 }}>working…</div>}
                {r.state === "failed" && r.items.length === 0 && <div className="bad-text" style={{ fontSize: 12 }}>{r.error}</div>}
              </td>
              <td style={{ verticalAlign: "top", fontSize: 13, whiteSpace: "nowrap" }} className="muted">
                {[r.local && "this server", r.offsite && r.items.some((i) => i.uploaded) && "bucket"].filter(Boolean).join(" + ") || "gone"}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {restore && isDump(restore.item) && <RestoreDatabase run={restore.run} item={restore.item} info={info} onClose={() => setRestore(null)} />}
      {restore && restore.item.kind === "volume" && <RestoreVolume run={restore.run} item={restore.item} onClose={() => setRestore(null)} />}
    </div>
  );
}

const isDump = (it: BackupItem) => it.kind === "postgres" || it.kind === "mysql" || it.kind === "mariadb" || it.kind === "mongo";

function ItemLabel({ it }: { it: BackupItem }) {
  switch (it.kind) {
    case "data": return <>Passify data</>;
    case "postgres": case "mysql": case "mariadb": case "mongo": return <><span className="mono">{it.service}</span> · database <span className="mono">{it.database}</span></>;
    case "volume": return <><span className="mono">{it.service}</span> · volume <span className="mono">{it.volume}</span></>;
    default: return <span className="mono">{it.service || it.serviceId}</span>;
  }
}

function RunState({ r }: { r: BackupRun }) {
  if (r.state === "running") return <span className="pill info">running</span>;
  if (r.state === "failed") return <span className="pill bad" title={r.error}>failed</span>;
  return <span className="pill ok">ok</span>;
}

function useOpenOp() {
  const nav = useNavigate();
  return (service: string, op: string) => {
    const [p, e, n] = service.split(".");
    nav(`/p/${p}/${e}/${n}/deployments?op=${op}`);
  };
}

function RestoreDatabase({ run, item, info, onClose }: { run: BackupRun; item: BackupItem; info: BackupsInfo; onClose: () => void }) {
  const openOp = useOpenOp();
  const toast = useToast();
  const pgs = info.apps.services.filter((s) => s.databases.length > 0);
  const [service, setService] = useState(pgs.find((p) => p.serviceId === item.serviceId)?.serviceId ?? pgs[0]?.serviceId ?? "");
  const [mode, setMode] = useState<"new" | "replace">("new");
  const [name, setName] = useState(`${item.database}_restored`);
  const target = pgs.find((p) => p.serviceId === service);
  // In a compose stack, a dump goes back into the same compose service.
  const part = item.database?.includes("/") ? item.database.split("/")[0] + "/" : "";
  const choices = (target?.databases ?? []).filter((d) => d.startsWith(part));
  const [replaceDb, setReplaceDb] = useState(item.database && choices.includes(item.database) ? item.database : choices[0] ?? "");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<{ title: string; body?: string } | null>(null);
  const database = mode === "new" ? name.trim() : replaceDb;
  const go = async () => {
    setBusy(true);
    setErr(null);
    try {
      const op = await api.restoreBackup({ run: run.id, file: item.name, service, database, newDatabase: mode === "new" });
      toast({ title: "Restore started", body: `${item.database} → ${database}` });
      onClose();
      if (target) openOp(target.service, op.id);
    } catch (e) {
      setErr(describeError(e));
      setBusy(false);
    }
  };
  return (
    <Dialog title={`Restore ${item.database} from ${ago(run.startedAt)}`} onClose={() => !busy && onClose()} footer={
      <>
        <button type="button" className="btn" onClick={onClose} disabled={busy}>Cancel</button>
        <button type="button" className={"btn " + (mode === "replace" ? "danger-solid" : "primary")} onClick={go} disabled={busy || !service || !database}>
          {busy ? <><span className="spinner" /> Starting…</> : mode === "replace" ? `Replace ${database}` : `Restore into ${database}`}
        </button>
      </>
    }>
      <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
        <label className="field"><span>Into</span>
          <select className="input" value={service} onChange={(e) => setService(e.target.value)}>
            {pgs.map((p) => <option key={p.serviceId} value={p.serviceId}>{p.service}</option>)}
          </select>
        </label>
        <label className="check"><input type="radio" checked={mode === "new"} onChange={() => setMode("new")} /> A new database next to the others <span className="faint">(safe: try the backup first)</span></label>
        {mode === "new" && (
          <label className="field"><span>New database name</span>
            <input className="input mono" value={name} onChange={(e) => setName(e.target.value)} />
            <small>Connect to it from the service's Terminal tab with psql, and drop it when you're done.</small>
          </label>
        )}
        <label className="check"><input type="radio" checked={mode === "replace"} onChange={() => setMode("replace")} /> Replace an existing database</label>
        {mode === "replace" && (
          <>
            <label className="field"><span>Database</span>
              <select className="input mono" value={replaceDb} onChange={(e) => setReplaceDb(e.target.value)}>
                {choices.map((db) => <option key={db} value={db}>{db}</option>)}
              </select>
            </label>
            <div className="error-box">Every table in <b className="mono">{replaceDb}</b> is dropped and recreated from the backup. Changes since {ago(run.startedAt)} are lost. Stop the apps that write to it first.</div>
          </>
        )}
        {err && <div className="error-box"><b>{err.title}</b>{err.body && <div>{err.body}</div>}</div>}
      </div>
    </Dialog>
  );
}

function RestoreVolume({ run, item, onClose }: { run: BackupRun; item: BackupItem; onClose: () => void }) {
  const openOp = useOpenOp();
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<{ title: string; body?: string } | null>(null);
  const go = async () => {
    setBusy(true);
    setErr(null);
    try {
      const op = await api.restoreBackup({ run: run.id, file: item.name, service: item.serviceId ?? "", volume: item.volume });
      toast({ title: "Restore started", body: `volume ${item.volume}` });
      onClose();
      if (item.service) openOp(item.service, op.id);
    } catch (e) {
      setErr(describeError(e));
      setBusy(false);
    }
  };
  return (
    <Dialog title={`Restore volume ${item.volume} from ${ago(run.startedAt)}`} onClose={() => !busy && onClose()} footer={
      <>
        <button type="button" className="btn" onClick={onClose} disabled={busy}>Cancel</button>
        <button type="button" className="btn danger-solid" onClick={go} disabled={busy}>
          {busy ? <><span className="spinner" /> Starting…</> : `Replace ${item.volume}`}
        </button>
      </>
    }>
      <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
        <div className="muted" style={{ fontSize: 13 }}>
          Into <span className="mono">{item.service}</span>. Stop the service first: a volume is only restored while nothing uses it. Start it again afterwards.
        </div>
        <div className="error-box">Everything in <b className="mono">{item.volume}</b> is deleted and replaced with the files from the backup. Changes since {ago(run.startedAt)} are lost.</div>
        {err && <div className="error-box"><b>{err.title}</b>{err.body && <div>{err.body}</div>}</div>}
      </div>
    </Dialog>
  );
}

function SystemSchedule({ info }: { info: BackupsInfo }) {
  const qc = useQueryClient();
  const toast = useToast();
  const s = info.system;
  const [enabled, setEnabled] = useState(s.enabled);
  const [hour, setHour] = useState(s.hour);
  const [keepLocal, setKeepLocal] = useState(s.keepLocal);
  const [keepDays, setKeepDays] = useState(s.keepDays);
  const [storage, setStorage] = useState(s.storage?.id ?? "");
  const [saving, setSaving] = useState(false);
  const dirty = enabled !== s.enabled || hour !== s.hour || keepLocal !== s.keepLocal || keepDays !== s.keepDays || storage !== (s.storage?.id ?? "");
  const save = async () => {
    setSaving(true);
    try {
      qc.setQueryData(["backups"], await api.setSystemBackups({ enabled, hour, keepLocal, keepDays, storage }));
      toast({ title: "Saved" });
    } catch (e) {
      toast({ title: describeError(e).title, bad: true });
    } finally {
      setSaving(false);
    }
  };
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Schedule</div>
          <div className="muted" style={{ fontSize: 13 }}>
            A copy always stays on this server, as a best effort against a broken setup. Copy it to a storage location so it also survives losing the server.
          </div>
        </div>
        <span className={"pill " + (s.enabled ? "ok" : "warn")}>{s.enabled ? "nightly" : "off"}</span>
      </div>
      <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
        <label className="check" style={{ height: 38 }}><input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /> Back up every night</label>
        <HourField value={hour} onChange={setHour} />
        <label className="field" style={{ width: 150 }}><span>Runs kept here</span>
          <input className="input" type="number" min={1} max={30} value={keepLocal} onChange={(e) => setKeepLocal(+e.target.value)} /></label>
      </div>
      <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
        <StorageField value={storage} onChange={setStorage} />
        {storage && <label className="field" style={{ width: 150 }}><span>Days kept there</span>
          <input className="input" type="number" min={1} max={3650} value={keepDays} onChange={(e) => setKeepDays(+e.target.value)} /></label>}
        <button type="button" className="btn primary" style={{ flex: "0 0 auto" }} disabled={!dirty || saving} onClick={save}>{saving ? "Saving…" : "Save"}</button>
      </div>
    </div>
  );
}

function HourField({ value, onChange, label = "At (server time)" }: { value: number; onChange: (h: number) => void; label?: string }) {
  return (
    <label className="field" style={{ width: 120 }}><span>{label}</span>
      <select className="input" value={value} onChange={(e) => onChange(+e.target.value)}>
        {Array.from({ length: 24 }, (_, h) => <option key={h} value={h}>{hh(h)}</option>)}
      </select>
    </label>
  );
}

export function PolicyRow({ svc }: { svc: BackupsInfo["apps"]["services"][number] }) {
  const qc = useQueryClient();
  const toast = useToast();
  const p = svc.policy;
  const [dbs, setDbs] = useState<string[]>(p?.databases ?? []);
  const [vols, setVols] = useState<string[]>(p?.volumes ?? []);
  const [enabled, setEnabled] = useState(p?.enabled ?? true);
  const [hour, setHour] = useState(p?.hour ?? 2);
  const [saving, setSaving] = useState(false);
  const same = (a: string[], b: string[] = []) => a.length === b.length && a.every((x) => b.includes(x));
  const dirty = !same(dbs, p?.databases) || !same(vols, p?.volumes) || (!!p && (enabled !== p.enabled || hour !== p.hour)) || (!p && dbs.length + vols.length > 0);
  const toggle = (list: string[], set: (v: string[]) => void, x: string) => set(list.includes(x) ? list.filter((y) => y !== x) : [...list, x]);
  const save = async () => {
    setSaving(true);
    try {
      qc.setQueryData(["backups"], await api.setBackupPolicy(svc.serviceId, { enabled, hour, databases: dbs, volumes: vols }));
      toast({ title: dbs.length + vols.length ? `${svc.service}: backups ${enabled ? "daily at " + hh(hour) : "paused"}` : `${svc.service}: not backed up` });
    } catch (e) {
      toast({ title: describeError(e).title, bad: true });
    } finally {
      setSaving(false);
    }
  };
  const picked = dbs.length + vols.length > 0;
  return (
    <div style={{ display: "flex", gap: 16, alignItems: "flex-end", flexWrap: "wrap", padding: "12px 0", borderTop: "1px solid var(--border)" }}>
      <div style={{ flex: "1 1 260px", minWidth: 0 }}>
        <div className="mono" style={{ fontSize: 13, fontWeight: 600 }}>{svc.service}</div>
        <div style={{ display: "flex", gap: 12, flexWrap: "wrap", marginTop: 6 }}>
          {svc.databases.map((db) => (
            <label key={"d" + db} className="check" style={{ fontSize: 13 }}>
              <input type="checkbox" checked={dbs.includes(db)} onChange={() => toggle(dbs, setDbs, db)} /> database <span className="mono">{db}</span>
            </label>
          ))}
          {svc.volumes.map((v) => (
            <label key={"v" + v} className="check" style={{ fontSize: 13 }}>
              <input type="checkbox" checked={vols.includes(v)} onChange={() => toggle(vols, setVols, v)} /> volume <span className="mono">{v}</span>
            </label>
          ))}
        </div>
      </div>
      {picked && (
        <>
          <label className="check" style={{ height: 38 }}><input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /> Daily</label>
          <HourField value={hour} onChange={setHour} />
        </>
      )}
      <button type="button" className="btn primary" style={{ flex: "0 0 auto" }} disabled={!dirty || saving} onClick={save}>{saving ? "Saving…" : "Save"}</button>
    </div>
  );
}

function AppDestination({ info }: { info: BackupsInfo }) {
  const qc = useQueryClient();
  const toast = useToast();
  const a = info.apps;
  const [local, setLocal] = useState(a.local);
  const [keepLocal, setKeepLocal] = useState(a.keepLocal);
  const [keepDays, setKeepDays] = useState(a.keepDays);
  const [storage, setStorage] = useState(a.storage?.id ?? "");
  const [saving, setSaving] = useState(false);
  const dirty = local !== a.local || keepLocal !== a.keepLocal || keepDays !== a.keepDays || storage !== (a.storage?.id ?? "");
  const save = async () => {
    setSaving(true);
    try {
      qc.setQueryData(["backups"], await api.setAppBackups({ local: local || !storage, keepLocal, keepDays, storage }));
      toast({ title: "Saved" });
    } catch (e) {
      toast({ title: describeError(e).title, bad: true });
    } finally {
      setSaving(false);
    }
  };
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Where app backups go</div>
          <div className="muted" style={{ fontSize: 13 }}>On this server, in a storage location, or both. Without a local copy, files are only staged here for the upload.</div>
        </div>
      </div>
      <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
        <StorageField value={storage} onChange={setStorage} />
        {storage && <label className="field" style={{ width: 150 }}><span>Days kept there</span>
          <input className="input" type="number" min={1} max={3650} value={keepDays} onChange={(e) => setKeepDays(+e.target.value)} /></label>}
      </div>
      <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
        <label className="check" style={{ height: 38 }} title={!storage ? "Pick a storage location first" : undefined}>
          <input type="checkbox" checked={local || !storage} disabled={!storage} onChange={(e) => setLocal(e.target.checked)} /> Keep copies on this server
        </label>
        {(local || !storage) && <label className="field" style={{ width: 150 }}><span>Runs kept here</span>
          <input className="input" type="number" min={1} max={30} value={keepLocal} onChange={(e) => setKeepLocal(+e.target.value)} /></label>}
        <button type="button" className="btn primary" style={{ flex: "0 0 auto" }} disabled={!dirty || saving} onClick={save}>{saving ? "Saving…" : "Save"}</button>
      </div>
    </div>
  );
}

function KeyCard() {
  const [key, setKey] = useState("");
  const [err, setErr] = useState("");
  const toast = useToast();
  const reveal = async () => {
    try {
      setKey((await api.backupKey()).backupKey);
      markKeySaved();
    } catch (e) {
      setErr(describeError(e).title);
    }
  };
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Backup key</div>
          <div className="muted" style={{ fontSize: 13 }}>
            Both kinds of backup are encrypted with this key, which never goes into a backup. If the server is lost, the backups can't be opened without it:
            keep a copy in your password manager now.
          </div>
        </div>
        <Icon name="lock" />
      </div>
      {key ? (
        <div className="row" style={{ gap: 8 }}>
          <input className="input mono" readOnly value={key} style={{ flex: 1 }} onFocus={(e) => e.target.select()} />
          <button type="button" className="btn" onClick={() => navigator.clipboard.writeText(key).then(() => toast({ title: "Backup key copied" }))}>
            <Icon name="copy" size={14} /> Copy
          </button>
        </div>
      ) : (
        <div><button type="button" className="btn" onClick={reveal}><Icon name="eye" size={14} /> Show key</button></div>
      )}
      {err && <div className="error-box">{err}</div>}
    </div>
  );
}

function RestoreHelp() {
  return (
    <div className="card card-pad">
      <div className="card-title">Restoring on a new server</div>
      <div className="muted" style={{ fontSize: 13, display: "flex", flexDirection: "column", gap: 6 }}>
        <div>1. Install Passify with <span className="mono">install.sh</span>, then <span className="mono">sudo systemctl stop passify</span>.</div>
        <div>2. Download <span className="mono">system/&lt;run&gt;/data.tar.gz.pfyb</span> from the bucket and put the backup key in a file.</div>
        <div>3. <span className="mono">sudo /opt/passify/passifyd backup restore-data -key key.txt -force data.tar.gz.pfyb /opt/passify/data</span>, then start Passify.</div>
        <div>4. Storage locations come back with it. Deploy each service, then restore its databases and volumes here with “Restore…”. Any file decrypts with <span className="mono">passifyd backup decrypt</span>.</div>
      </div>
    </div>
  );
}
