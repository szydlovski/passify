import { useState } from "react";
import { Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type StorageLocation, type StorageInput } from "./api";
import { describeError, Sheet, useConfirm, useToast } from "./ui";
import { Waiting } from "./loading";

// Storage locations: S3 buckets defined once (Settings → Integrations) and
// picked by Passify's backups and by app backups.

export const useStorage = () => useQuery({ queryKey: ["storage"], queryFn: api.storage });

const USED: Record<string, string> = { system: "Passify's backups", apps: "App backups" };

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
        S3-compatible buckets that backups are copied to. Each backup system picks one on the Backups page; both can share a bucket.
      </div>
      {ls.map((l) => (
        <button key={l.id} type="button" className="op-row" onClick={() => setOpen(l)}>
          <div className="top">
            <span style={{ fontWeight: 600 }}>{l.name}</span>
            <span className="muted mono" style={{ fontSize: 12 }}>{l.bucket}/{l.prefix}</span>
          </div>
          <div className="muted" style={{ fontSize: 13 }}>{l.usedBy.length ? l.usedBy.map((k) => USED[k]).join(" · ") : "Not used"}</div>
        </button>
      ))}
      {open && <LocationSheet loc={open === "new" ? null : open} onClose={() => setOpen(null)} />}
    </div>
  );
}

function LocationSheet({ loc, onClose }: { loc: StorageLocation | null; onClose: () => void }) {
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const [f, setF] = useState<StorageInput>({
    name: loc?.name ?? "", endpoint: loc?.endpoint ?? "", region: loc?.region ?? "auto", bucket: loc?.bucket ?? "",
    prefix: loc?.prefix ?? "passify/", accessKeyId: loc?.accessKeyId ?? "", secretAccessKey: "",
  });
  const [busy, setBusy] = useState<"" | "test" | "save">("");
  const [err, setErr] = useState<{ title: string; body?: string } | null>(null);
  const keepSecret = !!loc?.hasSecret && f.accessKeyId === loc.accessKeyId;
  const ready = f.name.trim() && f.endpoint && f.bucket && f.accessKeyId && (f.secretAccessKey || keepSecret);
  const set = (k: keyof StorageInput) => (e: React.ChangeEvent<HTMLInputElement>) =>
    setF({ ...f, [k]: k === "name" ? e.target.value : e.target.value.trim() });
  const go = async (what: "test" | "save") => {
    setBusy(what);
    setErr(null);
    try {
      if (what === "test") {
        await api.testStorage({ ...f, id: loc?.id });
        toast({ title: "The bucket accepts backups" });
      } else {
        await api.saveStorage(loc?.id ?? null, f);
        await qc.invalidateQueries({ queryKey: ["storage"] });
        await qc.invalidateQueries({ queryKey: ["backups"] });
        toast({ title: loc ? "Location saved" : "Location added", body: loc ? undefined : "Pick it for a backup system on the Backups page." });
        onClose();
      }
    } catch (e) {
      setErr(describeError(e));
    } finally {
      setBusy("");
    }
  };
  const remove = async () => {
    if (!loc) return;
    const ok = await ask({
      title: `Remove ${loc.name}?`, danger: true, confirmLabel: "Remove", busyLabel: "Removing",
      body: <>Passify forgets this bucket. Files already in it are left alone.</>,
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
        <button type="button" className="btn" disabled={!ready || !!busy} onClick={() => go("test")}>{busy === "test" ? <><span className="spinner" /> Testing…</> : "Test"}</button>
        <button type="button" className="btn primary" disabled={!ready || !!busy} onClick={() => go("save")}>{busy === "save" ? <><span className="spinner" /> Checking…</> : "Check and save"}</button>
      </>}>
      <div className="muted" style={{ fontSize: 13 }}>
        Cloudflare R2, Backblaze B2, AWS S3, or RustFS/MinIO on another machine. Use a key that can only write to this bucket.
        Saving uploads, lists and deletes a small file first.
      </div>
      <label className="field"><span>Name</span><input className="input" value={f.name} onChange={set("name")} placeholder="R2 backups" /></label>
      <label className="field"><span>Endpoint</span>
        <input className="input mono" value={f.endpoint} onChange={set("endpoint")} placeholder="https://<account>.r2.cloudflarestorage.com" /></label>
      <div className="row">
        <label className="field" style={{ flex: 1 }}><span>Bucket</span><input className="input mono" value={f.bucket} onChange={set("bucket")} /></label>
        <label className="field" style={{ flex: 1 }}><span>Folder</span><input className="input mono" value={f.prefix} onChange={set("prefix")} placeholder="passify/" /></label>
        <label className="field" style={{ width: 110 }}><span>Region</span><input className="input mono" value={f.region} onChange={set("region")} placeholder="auto" /></label>
      </div>
      <label className="field"><span>Access key ID</span><input className="input mono" value={f.accessKeyId} onChange={set("accessKeyId")} /></label>
      <label className="field"><span>Secret access key</span>
        <input className="input mono" type="password" autoComplete="off" value={f.secretAccessKey} onChange={set("secretAccessKey")} placeholder={keepSecret ? "unchanged" : ""} /></label>
      {err && <div className="error-box"><b>{err.title}</b>{err.body && <div>{err.body}</div>}</div>}
    </Sheet>
  );
}

// StorageField picks where a backup system copies its files.
export function StorageField({ value, onChange }: { value: string; onChange: (id: string) => void }) {
  const st = useStorage();
  const ls = st.data?.locations ?? [];
  return (
    <label className="field" style={{ minWidth: 200, flex: "1 1 200px" }}><span>Copy to</span>
      <select className="input" value={value} onChange={(e) => onChange(e.target.value)}>
        <option value="">Nowhere else</option>
        {ls.map((l) => <option key={l.id} value={l.id}>{l.name}</option>)}
      </select>
      <small>{ls.length ? <>Locations are managed in <Link to="/settings/backups">Settings → Backups</Link>.</> : <>No storage yet: <Link to="/settings/backups">add a location</Link>.</>}</small>
    </label>
  );
}
