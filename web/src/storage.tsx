import "./backupTargets.css";
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, ApiError, type StorageInput, type StorageLocation, type StorageType } from "./api";
import { ago, describeError, Sheet, useConfirm, useToast } from "./ui";
import { Waiting } from "./loading";

// Storage locations: buckets, SFTP servers and mounted folders, defined once
// (Settings → Backups) and picked by Passify's backups and by app backups.

export const useStorage = () => useQuery({ queryKey: ["storage"], queryFn: api.storage });

const USED: Record<string, string> = { system: "Passify's backups", apps: "App backups" };

const where = (l: StorageLocation) =>
  l.type === "folder" ? l.folder?.path : l.type === "sftp" ? `${l.sftp?.host}:${l.sftp?.path}` : `${l.bucket}/${l.prefix}`;

export function StorageCard() {
  const st = useStorage();
  const [open, setOpen] = useState<StorageLocation | "new" | null>(null);
  if (!st.data) return <Waiting q={st} what="the storage locations" />;
  const ls = st.data.locations;
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div className="card-title">Storage</div>
        <button type="button" className="btn sm" onClick={() => setOpen("new")}>Add location</button>
      </div>
      <div style={{ fontSize: 14, lineHeight: 1.6, color: "var(--text-2)" }}>
        Places outside this server that backups are copied to. Use two, so losing one loses nothing.
      </div>
      {ls.map((l) => (
        <button key={l.id} type="button" className="op-row" onClick={() => setOpen(l)}>
          <div className="top">
            <span style={{ fontWeight: 600 }}>{l.name}</span>
            <span className="muted mono" style={{ fontSize: 12, overflowWrap: "anywhere", textAlign: "right" }}>{where(l)}</span>
          </div>
          <div className="muted" style={{ fontSize: 13 }}>{l.usedBy.length ? l.usedBy.map((k) => USED[k]).join(" · ") : "Not used"}
            {l.status?.failingSince ? <span className="bad-text"> · Takes no copies</span> : l.status?.lastOk ? ` · Last copy ${ago(l.status.lastOk)}` : ""}</div>
        </button>
      ))}
      {open && <LocationSheet loc={open === "new" ? null : open} onClose={() => setOpen(null)} />}
    </div>
  );
}

type Form = {
  name: string; type: StorageType; endpoint: string; region: string; bucket: string; prefix: string; accessKeyId: string; secretAccessKey: string;
  path: string; sameDisk: boolean; host: string; port: string; user: string; auth: "password" | "key"; password: string; privateKey: string;
  remotePath: string; hostKey: string; fingerprint: string;
};

const formOf = (l: StorageLocation | null): Form => ({
  name: l?.name ?? "", type: l?.type ?? "s3",
  endpoint: l?.endpoint ?? "", region: l?.region || "auto", bucket: l?.bucket ?? "", prefix: l ? l.prefix : "passify/", accessKeyId: l?.accessKeyId ?? "", secretAccessKey: "",
  path: l?.folder?.path ?? "", sameDisk: !!l?.folder?.sameDisk,
  host: l?.sftp?.host ?? "", port: String(l?.sftp?.port ?? 22), user: l?.sftp?.user ?? "", auth: l?.sftp?.hasKey ? "key" : "password", password: "", privateKey: "",
  remotePath: l?.sftp?.path ?? "", hostKey: l?.sftp?.hostKey ?? "", fingerprint: l?.sftp?.fingerprint ?? "",
});

function inputOf(f: Form): StorageInput {
  switch (f.type) {
    case "folder": return { name: f.name, type: f.type, folder: { path: f.path.trim(), sameDisk: f.sameDisk } };
    case "sftp": return { name: f.name, type: f.type, sftp: { host: f.host, port: +f.port || 22, user: f.user.trim(), path: f.remotePath.trim(), hostKey: f.hostKey,
      ...(f.auth === "key" ? { privateKey: f.privateKey } : { password: f.password }) } };
    default: return { name: f.name, type: f.type, endpoint: f.endpoint, region: f.region, bucket: f.bucket, prefix: f.prefix, accessKeyId: f.accessKeyId, secretAccessKey: f.secretAccessKey };
  }
}

const TYPES: { type: StorageType; label: string; about: string }[] = [
  { type: "s3", label: "S3 bucket", about: "Cloudflare R2, Backblaze B2, AWS S3 or anything S3-compatible. Use a key that only opens this bucket." },
  { type: "sftp", label: "SFTP", about: "A NAS or another server, reached over SSH. Turn on SFTP there and make a user just for backups." },
  { type: "folder", label: "Mounted folder", about: "A network share (SMB, NFS) that you mounted on this server." },
];

function LocationSheet({ loc, onClose }: { loc: StorageLocation | null; onClose: () => void }) {
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const [f, setF] = useState<Form>(() => formOf(loc));
  const [busy, setBusy] = useState<"" | "test" | "save" | "key">("");
  const [err, setErr] = useState<{ title: string; body?: string } | null>(null);
  // The server's identity, shown for a person to compare before it is trusted.
  const [seen, setSeen] = useState<{ hostKey: string; fingerprint: string } | null>(null);
  const keepSecret = !!loc?.hasSecret && f.accessKeyId === loc.accessKeyId;
  const sameServer = !!loc?.sftp && f.host === loc.sftp.host && +f.port === loc.sftp.port;
  const keepLogin = sameServer && f.user.trim() === loc!.sftp!.user && (f.auth === "key" ? loc!.sftp!.hasKey : loc!.sftp!.hasPassword);
  const ready = !!f.name.trim() && (f.type === "s3" ? !!(f.endpoint && f.bucket && f.accessKeyId && (f.secretAccessKey || keepSecret))
    : f.type === "folder" ? !!f.path
      : !!(f.host && f.user && f.remotePath && ((f.auth === "key" ? f.privateKey : f.password) || keepLogin)));
  const put = (v: Partial<Form>) => { setF({ ...f, ...v }); setErr(null); };
  const set = (k: keyof Form) => (e: React.ChangeEvent<HTMLInputElement>) => put({ [k]: ["name", "password", "path", "remotePath", "user"].includes(k) ? e.target.value : e.target.value.trim() });
  const setServer = (k: "host" | "port") => (e: React.ChangeEvent<HTMLInputElement>) => { setSeen(null); put({ [k]: e.target.value.trim(), hostKey: "", fingerprint: "" }); };
  const look = async () => {
    setBusy("key");
    setErr(null);
    try {
      setSeen(await api.hostKey(f.host, +f.port || 22));
    } catch (e) {
      setErr(describeError(e));
    } finally {
      setBusy("");
    }
  };
  const go = async (what: "test" | "save") => {
    if (f.type === "sftp" && !f.hostKey) return look();
    setBusy(what);
    setErr(null);
    try {
      if (what === "test") {
        await api.testStorage({ ...inputOf(f), id: loc?.id });
        toast({ title: "It works", body: "A small file was written, listed, read back and deleted." });
      } else {
        await api.saveStorage(loc?.id ?? null, inputOf(f));
        await qc.invalidateQueries({ queryKey: ["storage"] });
        await qc.invalidateQueries({ queryKey: ["backups"] });
        toast({ title: loc ? "Location saved" : "Location added", body: loc ? undefined : "Now pick it below, for Passify's backup, for app backups or both." });
        onClose();
      }
    } catch (e) {
      setErr(describeError(e));
      // The server's key is not the confirmed one any more.
      if (f.type === "sftp" && e instanceof ApiError && /host key/.test(e.message)) {
        try { setSeen(await api.hostKey(f.host, +f.port || 22)); } catch { /* the first error says enough */ }
      }
    } finally {
      setBusy("");
    }
  };
  const remove = async () => {
    if (!loc) return;
    const ok = await ask({
      title: `Remove ${loc.name}?`, danger: true, confirmLabel: "Remove", busyLabel: "Removing",
      body: <>Passify forgets this place and its copies. Files already there are left alone.</>,
      run: async () => {
        await api.deleteStorage(loc.id);
        await qc.invalidateQueries({ queryKey: ["storage"] });
      },
    });
    if (ok) {
      toast({ title: "Location removed" });
      onClose();
    }
  };
  return (
    <Sheet title={loc ? loc.name : "Add storage location"} onClose={onClose}
      footer={<>
        {loc && <button type="button" className="btn danger" style={{ marginRight: "auto" }} disabled={!!busy || loc.usedBy.length > 0}
          title={loc.usedBy.length ? "In use by " + loc.usedBy.map((k) => USED[k]).join(" and ") : undefined} onClick={remove}>Remove…</button>}
        <button type="button" className="btn ro-hide" disabled={!ready || !!busy} onClick={() => go("test")}>{busy === "test" ? <><span className="spinner" /> Testing…</> : "Test"}</button>
        <button type="button" className="btn primary" disabled={!ready || !!busy} onClick={() => go("save")}>{busy === "save" ? <><span className="spinner" /> Checking…</> : "Check and save"}</button>
      </>}>
      {!loc && (
        <div className="seg sm" style={{ flexShrink: 0 }} role="radiogroup" aria-label="Kind of storage">
          {TYPES.map((t) => <button key={t.type} type="button" role="radio" aria-checked={f.type === t.type} className={f.type === t.type ? "on" : ""} onClick={() => put({ type: t.type })}>{t.label}</button>)}
        </div>
      )}
      <div className="muted" style={{ fontSize: 13 }}>{TYPES.find((t) => t.type === f.type)!.about} Give each Passify its own folder.</div>
      <label className="field"><span>Name</span><input className="input" value={f.name} onChange={set("name")} placeholder={f.type === "s3" ? "Cloud backups" : "NAS"} /></label>
      {f.type === "s3" && <>
        <label className="field"><span>Endpoint</span>
          <input className="input mono" value={f.endpoint} onChange={set("endpoint")} placeholder="https://<account>.r2.cloudflarestorage.com" /></label>
        <div className="row">
          <label className="field" style={{ flex: 1 }}><span>Bucket</span><input className="input mono" value={f.bucket} onChange={set("bucket")} /></label>
          <label className="field" style={{ flex: 1 }}><span>Folder</span><input className="input mono" value={f.prefix} onChange={set("prefix")} placeholder="passify/" /></label>
          <label className="field" style={{ width: 110 }}><span>Region</span><input className="input mono" value={f.region} onChange={set("region")} placeholder="auto" /></label>
        </div>
        <label className="field"><span>Access key ID</span><input className="input mono" value={f.accessKeyId} onChange={set("accessKeyId")} /></label>
        <label className="field"><span>Secret access key</span>
          <input className="input mono" type="password" autoComplete="off" value={f.secretAccessKey} onChange={set("secretAccessKey")} placeholder={keepSecret ? "Unchanged" : ""} /></label>
      </>}
      {f.type === "folder" && <>
        <label className="field"><span>Folder on this server</span>
          <input className="input mono" value={f.path} onChange={set("path")} placeholder="/mnt/nas/passify" />
          <small>Passify leaves a small marker file there. Without it, the share counts as not mounted and nothing is written.</small></label>
        <label className="check"><input type="checkbox" checked={f.sameDisk} onChange={(e) => put({ sameDisk: e.target.checked })} /> Allow a folder on this server's own disk</label>
        {f.sameDisk && <div className="error-box">Copies on this server's own disk are lost together with the server.</div>}
      </>}
      {f.type === "sftp" && <>
        <div className="row">
          <label className="field" style={{ flex: 1 }}><span>Host</span><input className="input mono" value={f.host} onChange={setServer("host")} placeholder="nas.example.com" /></label>
          <label className="field" style={{ flex: "0 0 90px" }}><span>Port</span><input className="input mono" inputMode="numeric" value={f.port} onChange={(e) => { e.target.value = e.target.value.replace(/\D/g, ""); setServer("port")(e); }} /></label>
        </div>
        <label className="field"><span>User</span><input className="input mono" autoComplete="off" value={f.user} onChange={set("user")} placeholder="passify" /></label>
        <div className="seg sm" style={{ flexShrink: 0 }} role="radiogroup" aria-label="Sign in with">
          {(["password", "key"] as const).map((a) => <button key={a} type="button" role="radio" aria-checked={f.auth === a} className={f.auth === a ? "on" : ""} onClick={() => put({ auth: a })}>{a === "key" ? "Private key" : "Password"}</button>)}
        </div>
        {f.auth === "password"
          ? <label className="field"><span>Password</span><input className="input mono" type="password" autoComplete="new-password" value={f.password} onChange={set("password")} placeholder={keepLogin ? "Unchanged" : ""} /></label>
          : <label className="field"><span>Private key</span>
            <textarea className="input mono" rows={5} spellCheck={false} value={f.privateKey} onChange={(e) => put({ privateKey: e.target.value })} placeholder={keepLogin ? "Unchanged" : "-----BEGIN OPENSSH PRIVATE KEY-----"} />
            <small>Without a passphrase, made just for backups.</small></label>}
        <label className="field"><span>Folder there</span><input className="input mono" value={f.remotePath} onChange={set("remotePath")} placeholder="backups/passify" />
          <small>Made if it's missing. A path without a leading / starts where the user lands.</small></label>
        {f.fingerprint && !seen && <div className="muted" style={{ fontSize: 13 }}>Confirmed server <span className="mono finger">{f.fingerprint}</span></div>}
        {seen && (
          <div className="notice" style={{ flexDirection: "column", alignItems: "flex-start", gap: 8, fontSize: 13 }}>
            <b>Is this your server?</b>
            <span className="mono finger">{seen.fingerprint}</span>
            <span className="muted">Compare it with the fingerprint your NAS shows, or run <span className="mono">ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub</span> on it. Any other server is refused from then on.</span>
            <button type="button" className="btn sm primary" onClick={() => { put({ hostKey: seen.hostKey, fingerprint: seen.fingerprint }); setSeen(null); }}>Yes, trust it</button>
          </div>
        )}
        {!f.hostKey && !seen && <div><button type="button" className="btn sm ro-hide" disabled={!f.host || !!busy} onClick={look}>{busy === "key" ? <><span className="spinner" /> Looking…</> : "Show the server's fingerprint"}</button></div>}
      </>}
      {err && <div className="error-box"><b>{err.title}</b>{err.body && <div>{err.body}</div>}</div>}
    </Sheet>
  );
}
