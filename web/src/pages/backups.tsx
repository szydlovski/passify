import { markKeySaved } from "../onboarding";
import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type BackupItem, type BackupKind, type BackupRun, type BackupPolicy, type Backups as BackupsInfo, type TargetInput } from "../api";
import { ofService, Places, RestoreFrom, sameTargets, targetInputs, TargetProblems, TargetsEditor } from "../backupTargets";
import { RestoreDrills } from "../drills";
import { bytes } from "../metrics";
import { ago, Crumbs, describeError, Dialog, Help, Icon, useToast } from "../ui";
import { StorageCard } from "../storage";
import { SkelRows, Waiting } from "../loading";
import { copyText } from "../clipboard";

// Two separate backup systems, same pattern:
//   - Passify itself: its data directory, nightly, on by default.
//   - Client apps: only the databases and volumes you pick, per service.
// Both are encrypted with the backup key and kept here and/or in storage locations.
export function Backups() {
  const q = useQuery({
    queryKey: ["backups"], queryFn: api.backups,
    refetchInterval: (query) => (isBusy(query.state.data) ? 3000 : 30_000),
  });
  const d = q.data;
  const none = d && d.system.runs.length === 0 && d.apps.runs.length === 0;
  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Backups" }]} /></div>
      <div className="page-head">
        <div className="title-row"><h1>Backups</h1></div>
        <div className="actions"><Link to="/settings/backups" className="btn">Storage, key and schedule</Link></div>
      </div>
      {!d ? <Waiting q={q} what="the backups" skel={<SkelRows />} /> : (
        <div style={{ maxWidth: 960, display: "flex", flexDirection: "column", gap: 16 }}>
          <TargetProblems info={d} />
          {d.system.warning && !d.system.warning.includes("has taken no copies") && <div className="error-box">{capitalize(d.system.warning)}. <Link to="/settings/backups">{d.system.targets.length ? "Backup settings" : "Add a storage location"}</Link></div>}
          {d.apps.warning && !d.apps.warning.includes("has taken no copies") && <div className="error-box">{capitalize(d.apps.warning)}.</div>}
          <JobList info={d} />
          <RestoreDrills />
          <div className="list-head"><span className="section-label">Recent runs</span></div>
          {none ? (
            <div className="card card-pad muted" style={{ fontSize: 13 }}>No backups yet. {d.system.enabled ? `Passify's own backup runs daily at ${hh(d.system.hour)}; ` : ""}use “Back up now” to make one right away.</div>
          ) : (
            <>
              <Runs kind="system" info={d} />
              <Runs kind="apps" info={d} />
            </>
          )}
        </div>
      )}
    </>
  );
}

// keyOf starts a form afresh when its settings changed elsewhere.
const keyOf = (s: BackupsInfo["system"] | BackupsInfo["apps"]) =>
  JSON.stringify([s.local, s.keepLocal, targetInputs(s.targets), "hour" in s ? [s.enabled, s.hour] : 0]);

// BackupSettings is Settings → Backups: where backups go, the key that opens
// them, Passify's own schedule, and how to restore on a new server.
export function BackupSettings() {
  const q = useQuery({ queryKey: ["backups"], queryFn: api.backups });
  const d = q.data;
  return (
    <>
      <StorageCard />
      {!d ? <Waiting q={q} what="the backup schedule" /> : (
        <>
          <SystemSchedule key={keyOf(d.system)} info={d} />
          <AppDestination key={"a" + keyOf(d.apps)} info={d} />
        </>
      )}
      <KeyCard />
      <RestoreHelp />
    </>
  );
}

const isBusy = (d?: BackupsInfo) => !!d && (!!d.system.running || !!d.apps.running || [d.system.runs[0], d.apps.runs[0]].some((r) => r?.state === "copying"));

// JobList is the summary: Passify's own job first, then one row per
// service job, each linking to where it is configured.
function JobList({ info }: { info: BackupsInfo }) {
  const nav = useNavigate();
  const lastFor = (id: string) => info.apps.runs.find((r) => r.items.some((it) => it.serviceId === id));
  const sizeOf = (r: BackupRun | undefined, id?: string) => r ? r.items.filter((it) => !id || it.serviceId === id).reduce((n, it) => n + (it.size ?? 0), 0) : 0;
  const lastSys = info.system.runs[0];
  return (
    <div className="card table-wrap">
      <div className="card-pad" style={{ paddingBottom: 8 }}>
        <div className="card-title">Jobs</div>
      </div>
      <table className="t">
        <thead><tr><th>What</th><th>Schedule</th><th>Last run</th><th>Size</th><th></th></tr></thead>
        <tbody>
          <tr className="row-link" onClick={() => nav("/settings/backups")}>
            <td><div className="svc-name">Passify</div><div className="svc-sub">Its database, master key and token</div></td>
            <td>{info.system.enabled ? `Daily ${hh(info.system.hour)}` : <span className="faint">Off</span>}{info.system.targets.length ? " · " + info.system.targets.map((t) => t.storage.name).join(", ") : ""}</td>
            <td>{lastSys ? <><RunState r={lastSys} /> <span className="muted">{ago(lastSys.startedAt)}</span></> : <span className="faint">—</span>}</td>
            <td className="muted">{lastSys ? bytes(sizeOf(lastSys)) : ""}</td>
            <td style={{ textAlign: "right" }}><Section kind="system" info={info} compact /></td>
          </tr>
          {info.apps.services.map((svc) => {
            const p = svc.policy;
            const on = !!p?.enabled && pickedNames(p).length > 0;
            const last = lastFor(svc.serviceId);
            const [pr, en, nm] = svc.service.split(".");
            return (
              <tr key={svc.serviceId}>
                <td><Link to={`/p/${pr}/${en}/${nm}/backups`} className="svc-name">{pr} / {nm}</Link>
                  <div className="svc-sub">{[...[...(p?.databases ?? []), ...(p?.sqlite ?? [])].map((x) => "db " + x), ...(p?.volumes ?? []).map((x) => "vol " + x), ...(p?.bucket ? ["files"] : [])].join(", ") || "Nothing picked"} · {en}</div></td>
                <td>{on ? `Daily ${hh(p!.hour)}` : <span className="faint">{p && !p.enabled ? "Paused" : "Off"}</span>}</td>
                <td>{last ? <><RunState r={ofService(last, svc.serviceId)} /> <span className="muted">{ago(last.startedAt)}</span></> : <span className="faint">—</span>}</td>
                <td className="muted">{last ? bytes(sizeOf(last, svc.serviceId)) : ""}</td>
                <td style={{ textAlign: "right" }}><Link to={`/p/${pr}/${en}/${nm}/backups`} className="btn sm">Configure</Link></td>
              </tr>
            );
          })}
        </tbody>
      </table>
      {info.apps.services.length === 0 && <div className="muted" style={{ padding: "0 20px 18px", fontSize: 13 }}>No service has a database, a bucket or a named volume yet.</div>}
    </div>
  );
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
    <button type="button" className="btn sm ro-hide" onClick={(e) => { e.stopPropagation(); void run(); }} disabled={!!s.running || starting}>
      {starting || s.running ? <><span className="spinner" /> Backing up…</> : "Back up now"}
    </button>
  );
  return (
    <div>
      <div style={{ display: "flex", alignItems: "center", gap: 12 }}>
        <h2 style={{ margin: 0, fontSize: 18 }}>{title}</h2>
        {s.running && <span className="pill info"><span className="spinner" /> running</span>}
        <button type="button" className="btn ro-hide" style={{ marginLeft: "auto" }} onClick={run} disabled={!!s.running || starting || nothing}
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
  const [older, setOlder] = useState<BackupRun[]>([]);
  const [more, setMore] = useState<"" | "busy" | "end">("");
  const toast = useToast();
  const newest = sys(info, kind).runs;
  const last = older.at(-1) ?? newest.at(-1);
  const loadOlder = async () => {
    setMore("busy");
    try {
      const { runs: next } = await api.backupRuns(kind, last!.id, serviceId);
      // With what is newest now: later backups push some of it out.
      setOlder([...older, ...newest.filter((r) => !older.some((o) => o.id === r.id)), ...next].sort((a, b) => (a.id < b.id ? 1 : -1)));
      setMore(next.length < PAGE ? "end" : "");
    } catch (e) {
      toast({ ...describeError(e), bad: true });
      setMore("");
    }
  };
  const runs = [...newest, ...older.filter((r) => !newest.some((n) => n.id === r.id))]
    .map((r) => (serviceId ? ofService(r, serviceId) : r))
    .filter((r) => !serviceId || r.items.length > 0);
  const olderButton = newest.length >= PAGE && more !== "end" && (
    <button type="button" className="btn sm" disabled={more === "busy"} onClick={loadOlder}>{more === "busy" ? <><span className="spinner" /> Loading…</> : "Show older"}</button>
  );
  if (runs.length === 0) {
    return (
      <div className="card card-pad">
        <div className="card-title">{olderButton ? "No recent backups" : "No backups yet"}</div>
        <div className="muted" style={{ fontSize: 13 }}>
          {kind === "system" && info.system.enabled ? `The first runs tonight at ${hh(info.system.hour)}, server time. ` : ""}
          Use “Back up now” to make one right away and check it works.
        </div>
        {olderButton && <div style={{ marginTop: 10 }}>{olderButton}</div>}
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
                      {it.verified && it.local && (
                        <a className="btn sm" href={`/api/v1/backups/${kind}/runs/${r.id}/files/${encodeURIComponent(it.name)}`} title={`Download ${it.name} (encrypted)`}
                          aria-label={`Download ${it.name}`}>
                          <Icon name="download" size={14} />
                        </a>
                      )}
                      {it.verified && (isDump(it) || it.kind === "volume" || it.kind === "sqlite" || it.kind === "bucket") && (
                        <button type="button" className="btn sm ro-hide" onClick={() => setRestore({ run: r, item: it })}>Restore…</button>
                      )}
                    </span>
                  </div>
                ))}
                {r.state === "running" && <div className="faint" style={{ fontSize: 12 }}>Working…</div>}
                {r.state === "failed" && r.items.length === 0 && <div className="bad-text" style={{ fontSize: 12 }}>{r.error}</div>}
              </td>
              <td style={{ verticalAlign: "top" }}><Places r={r} /></td>
            </tr>
          ))}
        </tbody>
      </table>
      {olderButton && <div style={{ padding: "10px 20px 14px" }}>{olderButton}</div>}
      {restore && isDump(restore.item) && <RestoreDatabase run={restore.run} item={restore.item} info={info} onClose={() => setRestore(null)} />}
      {restore && (restore.item.kind === "volume" || restore.item.kind === "sqlite") && <RestoreVolume run={restore.run} item={restore.item} onClose={() => setRestore(null)} />}
      {restore?.item.kind === "bucket" && <RestoreFiles run={restore.run} item={restore.item} info={info} onClose={() => setRestore(null)} />}
    </div>
  );
}

const PAGE = 60; // runs the server sends at once

// pickedNames lists everything a backup policy names.
export const pickedNames = (p?: BackupPolicy) => [...(p?.databases ?? []), ...(p?.sqlite ?? []), ...(p?.volumes ?? []), ...(p?.bucket ? ["files"] : [])];

const isDump = (it: BackupItem) => it.kind === "postgres" || it.kind === "mysql" || it.kind === "mariadb" || it.kind === "mongo";

function ItemLabel({ it }: { it: BackupItem }) {
  switch (it.kind) {
    case "data": return <>Passify data</>;
    case "postgres": case "mysql": case "mariadb": case "mongo": return <><span className="mono">{it.service}</span> · database <span className="mono">{it.database}</span></>;
    case "sqlite": return <><span className="mono">{it.service}</span> · SQLite <span className="mono">{it.database}</span></>;
    case "volume": return <><span className="mono">{it.service}</span> · volume <span className="mono">{it.volume}</span></>;
    case "bucket": return <><span className="mono">{it.service}</span> · files</>;
    default: return <span className="mono">{it.service || it.serviceId}</span>;
  }
}

export function RunState({ r }: { r: Pick<BackupRun, "state" | "error"> }) {
  if (r.state === "running") return <span className="pill info">Running</span>;
  if (r.state === "failed") return <span className="pill bad" title={r.error}>Failed</span>;
  if (r.state === "copying") return <span className="pill info" title="The backup is made and is being copied">Copying</span>;
  if (r.state === "partial") return <span className="pill warn" title={r.error}>Copy missing</span>;
  return <span className="pill ok">OK</span>;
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
  const [picked, setReplaceDb] = useState(item.database ?? "");
  const replaceDb = choices.includes(picked) ? picked : choices[0] ?? ""; // another service has other databases
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<{ title: string; body?: string } | null>(null);
  const [from, setFrom] = useState("");
  const database = mode === "new" ? name.trim() : replaceDb;
  const go = async () => {
    setBusy(true);
    setErr(null);
    try {
      const op = await api.restoreBackup({ run: run.id, file: item.name, service, database, newDatabase: mode === "new", from });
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
        <RestoreFrom item={item} value={from} onChange={setFrom} />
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
  const [from, setFrom] = useState("");
  const sqlite = item.kind === "sqlite";
  const name = (sqlite ? item.database : item.volume) ?? "";
  const go = async () => {
    setBusy(true);
    setErr(null);
    try {
      const op = await api.restoreBackup({ run: run.id, file: item.name, service: item.serviceId ?? "", from, ...(sqlite ? { database: name } : { volume: name }) });
      toast({ title: "Restore started", body: `${sqlite ? "SQLite database" : "volume"} ${name}` });
      onClose();
      if (item.service) openOp(item.service, op.id);
    } catch (e) {
      setErr(describeError(e));
      setBusy(false);
    }
  };
  return (
    <Dialog title={`Restore ${sqlite ? "SQLite database" : "volume"} ${name} from ${ago(run.startedAt)}`} onClose={() => !busy && onClose()} footer={
      <>
        <button type="button" className="btn" onClick={onClose} disabled={busy}>Cancel</button>
        <button type="button" className="btn danger-solid" onClick={go} disabled={busy}>
          {busy ? <><span className="spinner" /> Starting…</> : `Replace ${name}`}
        </button>
      </>
    }>
      <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
        <div className="muted" style={{ fontSize: 13 }}>
          Into <span className="mono">{item.service}</span>. Stop the service first: {sqlite ? "a SQLite database" : "a volume"} is only restored while nothing uses it. Start it again afterwards.
        </div>
        <RestoreFrom item={item} value={from} onChange={setFrom} />
        <div className="error-box">{sqlite
          ? <><b className="mono">{name}</b> is replaced with the copy from the backup; the volume's other files stay.</>
          : <>Everything in <b className="mono">{name}</b> is deleted and replaced with the files from the backup.</>} Changes since {ago(run.startedAt)} are lost.</div>
        {err && <div className="error-box"><b>{err.title}</b>{err.body && <div>{err.body}</div>}</div>}
      </div>
    </Dialog>
  );
}

// RestoreFiles writes a bucket's files back while it runs, into the same
// bucket or another one.
function RestoreFiles({ run, item, info, onClose }: { run: BackupRun; item: BackupItem; info: BackupsInfo; onClose: () => void }) {
  const openOp = useOpenOp();
  const toast = useToast();
  const buckets = info.apps.services.filter((s) => s.kind === "bucket");
  const [service, setService] = useState(buckets.find((b) => b.serviceId === item.serviceId)?.serviceId ?? "");
  const [from, setFrom] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<{ title: string; body?: string } | null>(null);
  const target = buckets.find((b) => b.serviceId === service);
  const go = async () => {
    setBusy(true);
    setErr(null);
    try {
      const op = await api.restoreBackup({ run: run.id, file: item.name, service, from });
      toast({ title: "Restore started", body: `Files of ${item.service}` });
      onClose();
      if (target) openOp(target.service, op.id);
    } catch (e) {
      setErr(describeError(e));
      setBusy(false);
    }
  };
  return (
    <Dialog title={`Restore files from ${ago(run.startedAt)}`} onClose={() => !busy && onClose()} footer={
      <>
        <button type="button" className="btn" onClick={onClose} disabled={busy}>Cancel</button>
        <button type="button" className="btn danger-solid" onClick={go} disabled={busy || !service}>
          {busy ? <><span className="spinner" /> Starting…</> : "Restore files"}
        </button>
      </>
    }>
      <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
        <RestoreFrom item={item} value={from} onChange={setFrom} />
        <label className="field"><span>Into</span>
          <select className="input" value={service} onChange={(e) => setService(e.target.value)}>
            {!service && <option value="">Pick a bucket</option>}
            {buckets.map((b) => <option key={b.serviceId} value={b.serviceId}>{b.service}</option>)}
          </select>
        </label>
        <div className="error-box">Files with the same name are replaced with the ones from the backup. Other files stay.</div>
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
  const [targets, setTargets] = useState(() => targetInputs(s.targets));
  const [saving, setSaving] = useState(false);
  const dirty = enabled !== s.enabled || hour !== s.hour || keepLocal !== s.keepLocal || !sameTargets(targets, targetInputs(s.targets));
  const save = async () => {
    setSaving(true);
    try {
      qc.setQueryData(["backups"], await api.setSystemBackups({ enabled, hour, keepLocal, targets }));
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
          <div className="card-title">Passify's own backup <Help>Passify's state: its database (projects, services, settings, sealed secrets), master key and API token. Your apps' data is not in it: each service picks what it backs up under its Settings → Backups. A copy always stays on this server; copy it to storage locations so it also survives losing the server.</Help></div>
        </div>
        <span className={"pill " + (s.enabled ? "ok" : "warn")}>{s.enabled ? "Nightly" : "Off"}</span>
      </div>
      <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
        <label className="check" style={{ height: 38 }}><input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /> Back up every night</label>
        <HourField value={hour} onChange={setHour} />
        <label className="field" style={{ width: 150 }}><span>Runs kept here</span>
          <input className="input" type="number" min={1} max={30} value={keepLocal} onChange={(e) => setKeepLocal(+e.target.value)} /></label>
      </div>
      <TargetsEditor value={targets} onChange={setTargets} empty="Copies stay on this server only." />
      <div><button type="button" className="btn primary" disabled={!dirty || saving} onClick={save}>{saving ? "Saving…" : "Save"}</button></div>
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

export function PolicyRow({ svc, usual }: { svc: BackupsInfo["apps"]["services"][number]; usual: string[] }) {
  const qc = useQueryClient();
  const toast = useToast();
  const p = svc.policy;
  const [dbs, setDbs] = useState<string[]>(p?.databases ?? []);
  const [vols, setVols] = useState<string[]>(p?.volumes ?? []);
  const [lites, setLites] = useState<string[]>(p?.sqlite ?? []);
  const found = useQuery({ queryKey: ["sqlite", svc.serviceId], queryFn: () => api.sqliteFiles(svc.serviceId), enabled: svc.volumes.length > 0, staleTime: 60_000, retry: false });
  const sizes = new Map((found.data?.files ?? []).map((f) => [f.name, f.size]));
  const liteNames = [...new Set([...sizes.keys(), ...(p?.sqlite ?? [])])].sort();
  const [files, setFiles] = useState(!!p?.bucket);
  const [enabled, setEnabled] = useState(p?.enabled ?? true);
  const [hour, setHour] = useState(p?.hour ?? 2);
  // The service's own places; null: the usual ones.
  const own = p?.targets ? targetInputs(svc.targets) : null;
  const [targets, setTargets] = useState<TargetInput[] | null>(own);
  const [saving, setSaving] = useState(false);
  const same = (a: string[], b: string[] = []) => a.length === b.length && a.every((x) => b.includes(x));
  const picked = dbs.length + vols.length + lites.length > 0 || files;
  const dirty = !same(dbs, p?.databases) || !same(vols, p?.volumes) || !same(lites, p?.sqlite) || files !== !!p?.bucket || (!!p && ((targets === null) !== (own === null) || !sameTargets(targets ?? [], own ?? []))) || (!!p && (enabled !== p.enabled || hour !== p.hour)) || (!p && picked);
  const toggle = (list: string[], set: (v: string[]) => void, x: string) => set(list.includes(x) ? list.filter((y) => y !== x) : [...list, x]);
  const save = async () => {
    setSaving(true);
    try {
      qc.setQueryData(["backups"], await api.setBackupPolicy(svc.serviceId, { enabled, hour, databases: dbs, volumes: vols, sqlite: lites, bucket: files, targets }));
      toast({ title: picked ? `${svc.service}: backups ${enabled ? "daily at " + hh(hour) : "paused"}` : `${svc.service}: not backed up` });
    } catch (e) {
      toast({ title: describeError(e).title, bad: true });
    } finally {
      setSaving(false);
    }
  };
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
          {liteNames.map((f) => (
            <label key={"s" + f} className="check" style={{ fontSize: 13 }} title="Only this file, copied safely while the app runs">
              <input type="checkbox" checked={lites.includes(f)} onChange={() => toggle(lites, setLites, f)} /> SQLite database <span className="mono" style={{ overflowWrap: "anywhere" }}>{f}</span>
              {found.data && <span className="faint">{sizes.has(f) ? bytes(sizes.get(f)!) : "not found"}</span>}
            </label>
          ))}
          {svc.volumes.map((v) => (
            <label key={"v" + v} className="check" style={{ fontSize: 13 }}>
              <input type="checkbox" checked={vols.includes(v)} onChange={() => toggle(vols, setVols, v)} /> volume <span className="mono">{v}</span>
            </label>
          ))}
          {(svc.bucket || files) && (
            <label className="check" style={{ fontSize: 13 }}>
              <input type="checkbox" checked={files} onChange={(e) => setFiles(e.target.checked)} /> Files
            </label>
          )}
          {found.isFetching && !found.data && <span className="faint" style={{ fontSize: 13 }}><span className="spinner" /> Looking for SQLite databases…</span>}
        </div>
        {found.error && <div className="faint" style={{ fontSize: 12, marginTop: 6 }}>Couldn't look for SQLite databases: {describeError(found.error).title}</div>}
        {vols.some((v) => liteNames.some((f) => f.startsWith(v + "/") && !lites.includes(f))) && (
          <div className="faint" style={{ fontSize: 12, marginTop: 6 }}>The volume holds a SQLite database. Copied with the volume while the app writes, it may be damaged: tick the database too.</div>
        )}
      </div>
      {picked && (
        <>
          <label className="check" style={{ height: 38 }}><input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /> Daily</label>
          <HourField value={hour} onChange={setHour} />
        </>
      )}
      {picked && (
        <div className="places" style={{ flex: "1 1 100%" }}>
          <label className="check" style={{ fontSize: 13 }}>
            <input type="checkbox" checked={targets === null} onChange={(e) => setTargets(e.target.checked ? null : targetInputs(svc.targets))} /> Copy to the usual places
            <span className="faint">{targets === null ? usual.join(", ") || "this server only" : ""}</span>
          </label>
          {targets !== null && <TargetsEditor value={targets} onChange={setTargets} empty="Copies of this service stay on this server only." />}
        </div>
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
  const [targets, setTargets] = useState(() => targetInputs(a.targets));
  const none = targets.length === 0;
  const [saving, setSaving] = useState(false);
  const dirty = local !== a.local || keepLocal !== a.keepLocal || !sameTargets(targets, targetInputs(a.targets));
  const save = async () => {
    setSaving(true);
    try {
      qc.setQueryData(["backups"], await api.setAppBackups({ local: local || none, keepLocal, targets }));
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
          <div className="card-title">Where app backups go <Help>On this server, in storage locations, or both. Without a local copy, files stay here only until every location has them, 14 days at most. What each service backs up, and when, is set on its Backups tab, where it can also have places of its own.</Help></div>
        </div>
      </div>
      <TargetsEditor value={targets} onChange={setTargets} empty="Copies stay on this server only." />
      <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
        <label className="check" style={{ height: 38 }} title={none ? "Pick a storage location first" : undefined}>
          <input type="checkbox" checked={local || none} disabled={none} onChange={(e) => setLocal(e.target.checked)} /> Keep copies on this server
        </label>
        {(local || none) && <label className="field" style={{ width: 150 }}><span>Runs kept here</span>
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
          <button type="button" className="btn" onClick={() => copyText(key).then(() => toast({ title: "Backup key copied" }))}>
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
    <details className="card card-pad">
      <summary style={{ cursor: "pointer", fontWeight: 600 }}>Restoring on a new server</summary>
      <div className="muted" style={{ fontSize: 13, display: "flex", flexDirection: "column", gap: 6 }}>
        <div>1. Install Passify with <span className="mono">install.sh</span>, then <span className="mono">sudo systemctl stop passify</span>.</div>
        <div>2. Download <span className="mono">system/&lt;run&gt;/data.tar.gz.pfyb</span> from a storage location and put the backup key in a file.</div>
        <div>3. <span className="mono">sudo /opt/passify/passifyd backup restore-data -key key.txt -force data.tar.gz.pfyb /opt/passify/data</span>, then start Passify.</div>
        <div>4. Storage locations come back with it. Deploy each service, then restore its databases and volumes here with “Restore…”. Any file decrypts with <span className="mono">passifyd backup decrypt</span>.</div>
      </div>
    </details>
  );
}
