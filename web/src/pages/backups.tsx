import { useState } from "react";
import { useNavigate } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type BackupItem, type BackupRun, type Backups as BackupsInfo, type S3Config } from "../api";
import { bytes } from "../metrics";
import { ago, Crumbs, describeError, Dialog, Icon, useConfirm, useToast } from "../ui";

// Backups: the data directory (database, master key, API token) and every
// Postgres database, encrypted, nightly, kept here and copied to S3.
export function Backups() {
  const q = useQuery({
    queryKey: ["backups"], queryFn: api.backups,
    refetchInterval: (query) => (query.state.data?.running ? 3000 : 30_000),
  });
  const qc = useQueryClient();
  const toast = useToast();
  const [starting, setStarting] = useState(false);
  const d = q.data;
  const run = async () => {
    setStarting(true);
    try {
      await api.runBackup();
      toast({ title: "Backup started" });
      await qc.invalidateQueries({ queryKey: ["backups"] });
    } catch (e) {
      toast({ title: describeError(e).title, bad: true });
    } finally {
      setStarting(false);
    }
  };
  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Backups" }]} /></div>
      <div className="page-head">
        <div className="title-row">
          <h1>Backups</h1>
          {d && (d.running ? <span className="pill info"><span className="spinner" /> running</span> : null)}
        </div>
        <button type="button" className="btn primary" onClick={run} disabled={!d || !!d.running || starting}>
          {starting || d?.running ? <><span className="spinner" /> Backing up…</> : "Back up now"}
        </button>
      </div>
      {q.error && <div className="error-box">{describeError(q.error).title}</div>}
      {d && (
        <div style={{ maxWidth: 900, display: "flex", flexDirection: "column", gap: 16 }}>
          {d.warning && <div className="error-box">{capitalize(d.warning)}.</div>}
          <Runs info={d} />
          <ScheduleCard info={d} />
          <S3Card info={d} />
          <KeyCard />
          <RestoreHelp />
        </div>
      )}
    </>
  );
}

const capitalize = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

function Runs({ info }: { info: BackupsInfo }) {
  const [restore, setRestore] = useState<{ run: BackupRun; item: BackupItem } | null>(null);
  if (info.runs.length === 0) {
    return (
      <div className="card card-pad">
        <div className="card-title">No backups yet</div>
        <div className="muted" style={{ fontSize: 13 }}>
          {info.enabled ? `The first runs tonight at ${hh(info.hour)}, server time. ` : ""}Use “Back up now” to make one right away and check it works.
        </div>
      </div>
    );
  }
  return (
    <div className="card table-wrap">
      <table className="t">
        <thead><tr><th>Run</th><th>Contents</th><th>Where</th></tr></thead>
        <tbody>
          {info.runs.map((r) => (
            <tr key={r.id}>
              <td style={{ verticalAlign: "top", whiteSpace: "nowrap" }}>
                <div><RunState r={r} /> <span title={r.startedAt}>{ago(r.startedAt)}</span></div>
                <div className="faint" style={{ fontSize: 12 }}>{r.trigger === "schedule" ? "nightly" : `by ${r.trigger}`}</div>
              </td>
              <td style={{ verticalAlign: "top", width: "100%" }}>
                {r.items.map((it) => (
                  <div key={it.name} style={{ fontSize: 13, display: "flex", gap: 8, alignItems: "center", minHeight: 30, flexWrap: "wrap" }}>
                    <span className={it.error ? "bad-text" : ""}>
                      {it.kind === "data" ? "Passify data" : <><span className="mono">{it.service}</span> · <span className="mono">{it.database}</span></>}
                    </span>
                    <span className="faint">{it.size ? bytes(it.size) : ""}{it.verified ? " · verified" : ""}</span>
                    {it.error && <span className="bad-text" style={{ fontSize: 12 }}>{it.error}</span>}
                    <span style={{ marginLeft: "auto", display: "flex", gap: 6 }}>
                      {it.verified && r.local && (
                        <a className="btn sm" href={`/api/v1/backups/runs/${r.id}/files/${encodeURIComponent(it.name)}`} title={`Download ${it.name} (encrypted)`}
                          aria-label={`Download ${it.name}`}>
                          <Icon name="download" size={14} />
                        </a>
                      )}
                      {it.verified && it.kind === "postgres" && <button type="button" className="btn sm" onClick={() => setRestore({ run: r, item: it })}>Restore…</button>}
                    </span>
                  </div>
                ))}
                {r.state === "running" && <div className="faint" style={{ fontSize: 12 }}>working…</div>}
              </td>
              <td style={{ verticalAlign: "top", fontSize: 13, whiteSpace: "nowrap" }} className="muted">
                {[r.local && "this server", r.offsite && r.items.some((i) => i.uploaded) && "S3"].filter(Boolean).join(" + ") || "gone"}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {restore && <RestoreDialog run={restore.run} item={restore.item} info={info} onClose={() => setRestore(null)} />}
    </div>
  );
}

function RunState({ r }: { r: BackupRun }) {
  if (r.state === "running") return <span className="pill info">running</span>;
  if (r.state === "failed") return <span className="pill bad" title={r.error}>failed</span>;
  return <span className="pill ok">ok</span>;
}

const hh = (h: number) => String(h).padStart(2, "0") + ":00";

function RestoreDialog({ run, item, info, onClose }: { run: BackupRun; item: BackupItem; info: BackupsInfo; onClose: () => void }) {
  const nav = useNavigate();
  const toast = useToast();
  const pg = info.postgres.find((p) => p.serviceId === item.serviceId) ?? info.postgres[0];
  const [service, setService] = useState(pg?.serviceId ?? "");
  const [mode, setMode] = useState<"new" | "replace">("new");
  const [name, setName] = useState(`${item.database}_restored`);
  const target = info.postgres.find((p) => p.serviceId === service);
  const [replaceDb, setReplaceDb] = useState(item.database && target?.databases.includes(item.database) ? item.database : target?.databases[0] ?? "");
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
      if (target) {
        const [p, e, n] = target.service.split(".");
        nav(`/p/${p}/${e}/${n}/deployments?op=${op.id}`);
      }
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
            {info.postgres.map((p) => <option key={p.serviceId} value={p.serviceId}>{p.service}</option>)}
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
                {target?.databases.map((db) => <option key={db} value={db}>{db}</option>)}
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

function ScheduleCard({ info }: { info: BackupsInfo }) {
  const qc = useQueryClient();
  const toast = useToast();
  const [enabled, setEnabled] = useState(info.enabled);
  const [hour, setHour] = useState(info.hour);
  const [keepLocal, setKeepLocal] = useState(info.keepLocal);
  const [keepDays, setKeepDays] = useState(info.keepDays);
  const [saving, setSaving] = useState(false);
  const dirty = enabled !== info.enabled || hour !== info.hour || keepLocal !== info.keepLocal || keepDays !== info.keepDays;
  const save = async () => {
    setSaving(true);
    try {
      // The S3 destination stays as it is: a blank secret keeps the stored one.
      const s3 = info.s3 ? { endpoint: info.s3.endpoint, region: info.s3.region, bucket: info.s3.bucket, prefix: info.s3.prefix, accessKeyId: info.s3.accessKeyId } : null;
      qc.setQueryData(["backups"], await api.setBackupConfig({ enabled, hour, keepLocal, keepDays, s3 }));
      toast({ title: "Backup schedule saved" });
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
            Each run saves Passify's data directory (database, master key, API token) and a <span className="mono">pg_dump</span> of every
            Postgres database, encrypted. Each file is read back and checked before it counts.
            {info.postgres.length > 0 && <> Databases: {info.postgres.map((p) => `${p.service} (${p.databases.join(", ")})`).join("; ")}.</>}
          </div>
        </div>
        <span className={"pill " + (info.enabled ? "ok" : "warn")}>{info.enabled ? "nightly" : "off"}</span>
      </div>
      <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
        <label className="check" style={{ height: 38 }}><input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /> Back up every night</label>
        <label className="field" style={{ width: 120 }}><span>At (server time)</span>
          <select className="input" value={hour} onChange={(e) => setHour(+e.target.value)}>
            {Array.from({ length: 24 }, (_, h) => <option key={h} value={h}>{hh(h)}</option>)}
          </select>
        </label>
        <label className="field" style={{ width: 150 }}><span>Runs kept here</span>
          <input className="input" type="number" min={1} max={30} value={keepLocal} onChange={(e) => setKeepLocal(+e.target.value)} /></label>
        <label className="field" style={{ width: 150 }}><span>Days kept in S3</span>
          <input className="input" type="number" min={1} max={3650} value={keepDays} onChange={(e) => setKeepDays(+e.target.value)} /></label>
        <button type="button" className="btn primary" style={{ flex: "0 0 auto" }} disabled={!dirty || saving} onClick={save}>{saving ? "Saving…" : "Save"}</button>
      </div>
    </div>
  );
}

function S3Card({ info }: { info: BackupsInfo }) {
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const cur = info.s3;
  const [editing, setEditing] = useState(!cur);
  const [f, setF] = useState<S3Config>({
    endpoint: cur?.endpoint ?? "", region: cur?.region ?? "auto", bucket: cur?.bucket ?? "", prefix: cur?.prefix ?? "passify/",
    accessKeyId: cur?.accessKeyId ?? "", secretAccessKey: "",
  });
  const [busy, setBusy] = useState<"" | "test" | "save">("");
  const [err, setErr] = useState<{ title: string; body?: string } | null>(null);
  const keepSecret = !!cur?.hasSecret && f.accessKeyId === cur.accessKeyId;
  const ready = f.endpoint && f.bucket && f.accessKeyId && (f.secretAccessKey || keepSecret);
  const set = (k: keyof S3Config) => (e: React.ChangeEvent<HTMLInputElement>) => setF({ ...f, [k]: e.target.value.trim() });
  const cfg = { enabled: info.enabled, hour: info.hour, keepLocal: info.keepLocal, keepDays: info.keepDays };
  const test = async () => {
    setBusy("test");
    setErr(null);
    try {
      await api.testBackupS3(f);
      toast({ title: "The bucket accepts backups" });
    } catch (e) {
      setErr(describeError(e));
    } finally {
      setBusy("");
    }
  };
  const save = async () => {
    setBusy("save");
    setErr(null);
    try {
      await api.testBackupS3(f);
      qc.setQueryData(["backups"], await api.setBackupConfig({ ...cfg, s3: f }));
      toast({ title: "S3 destination saved", body: "The next run uploads there. Run one now to check." });
      setEditing(false);
    } catch (e) {
      setErr(describeError(e));
    } finally {
      setBusy("");
    }
  };
  const remove = async () => {
    const ok = await ask({
      title: "Stop copying backups off this server?", danger: true, confirmLabel: "Remove", busyLabel: "Removing",
      body: <>Backups stay on this server only, so losing the server loses them too. Files already in the bucket are left alone.</>,
      run: async () => { qc.setQueryData(["backups"], await api.setBackupConfig({ ...cfg, s3: null })); },
    });
    if (ok) setEditing(true);
  };
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Off-server copy (S3)</div>
          <div className="muted" style={{ fontSize: 13 }}>
            Any S3-compatible storage: Cloudflare R2, Backblaze B2, AWS S3, or RustFS/MinIO on another machine. Use a key that can only write to this bucket.
          </div>
        </div>
        {cur ? <span className="pill ok">on</span> : <span className="pill warn">not set</span>}
      </div>
      {!editing && cur ? (
        <>
          <dl className="kv">
            <div><dt>Endpoint</dt><dd className="mono">{cur.endpoint}</dd></div>
            <div><dt>Bucket</dt><dd className="mono">{cur.bucket}/{cur.prefix}</dd></div>
            <div><dt>Region</dt><dd className="mono">{cur.region || "us-east-1"}</dd></div>
            <div><dt>Access key</dt><dd className="mono">{cur.accessKeyId}</dd></div>
          </dl>
          <div style={{ display: "flex", gap: 8 }}>
            <button type="button" className="btn" onClick={() => setEditing(true)}>Edit</button>
            <button type="button" className="btn danger" onClick={remove}>Remove…</button>
          </div>
        </>
      ) : (
        <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
          <div className="row">
            <label className="field" style={{ flex: 2 }}><span>Endpoint</span>
              <input className="input mono" value={f.endpoint} onChange={set("endpoint")} placeholder="https://<account>.r2.cloudflarestorage.com" /></label>
            <label className="field" style={{ flex: 1 }}><span>Region</span>
              <input className="input mono" value={f.region} onChange={set("region")} placeholder="auto" /></label>
          </div>
          <div className="row">
            <label className="field" style={{ flex: 1 }}><span>Bucket</span>
              <input className="input mono" value={f.bucket} onChange={set("bucket")} /></label>
            <label className="field" style={{ flex: 1 }}><span>Folder</span>
              <input className="input mono" value={f.prefix} onChange={set("prefix")} placeholder="passify/" /></label>
          </div>
          <div className="row">
            <label className="field" style={{ flex: 1 }}><span>Access key ID</span>
              <input className="input mono" value={f.accessKeyId} onChange={set("accessKeyId")} /></label>
            <label className="field" style={{ flex: 1 }}><span>Secret access key</span>
              <input className="input mono" type="password" autoComplete="off" value={f.secretAccessKey} onChange={set("secretAccessKey")} placeholder={keepSecret ? "unchanged" : ""} /></label>
          </div>
          {err && <div className="error-box"><b>{err.title}</b>{err.body && <div>{err.body}</div>}</div>}
          <div style={{ display: "flex", gap: 8 }}>
            <button type="button" className="btn primary" disabled={!ready || !!busy} onClick={save}>{busy === "save" ? <><span className="spinner" /> Checking…</> : "Check and save"}</button>
            <button type="button" className="btn" disabled={!ready || !!busy} onClick={test}>{busy === "test" ? <><span className="spinner" /> Testing…</> : "Test"}</button>
            {cur && <button type="button" className="btn" onClick={() => setEditing(false)} disabled={!!busy}>Cancel</button>}
          </div>
        </div>
      )}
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
            Backups are encrypted with this key, which never goes into a backup. If the server is lost, the backups can't be opened without it:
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
        <div>2. Download <span className="mono">&lt;run&gt;/data.tar.gz.pfyb</span> from the bucket and put the backup key in a file.</div>
        <div>3. <span className="mono">sudo /opt/passify/passifyd backup restore-data -key key.txt -force data.tar.gz.pfyb /opt/passify/data</span>, then start Passify.</div>
        <div>4. Deploy each service, then restore each database here with “Restore…”. Any file decrypts with <span className="mono">passifyd backup decrypt</span>.</div>
      </div>
    </div>
  );
}
