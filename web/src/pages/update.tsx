import { useRef, useState } from "react";
import { Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, ApiError } from "../api";
import type { ReleaseInfo, SystemInfo, VersionNote } from "../api";
import { ago, Crumbs, describeError, useConfirm, useReadOnly, useToast } from "../ui";
import { startUpdating } from "../updating";
import { SkelCard, Waiting } from "../loading";
import { VersionNotes } from "../notes";

// UpdatePage is the one place to update Passify: is there a new release,
// what's in it, install it, and how it updates by itself. It has no menu
// entry: the sidebar's "Update to …" notice, Settings → Servers & updates
// and search lead here.
export function UpdatePage() {
  const sys = useQuery({ queryKey: ["system"], queryFn: api.system, refetchInterval: (q) => (q.state.data?.lastUpdate?.state === "restarting" ? 2000 : false) });
  const i = sys.data;
  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Settings", to: "/settings/servers" }, { label: "Update Passify" }]} /></div>
      <div className="page-head"><h1>Update Passify</h1></div>
      {!i && <Waiting q={sys} what="this installation" />}
      {i && !i.canUpdate && (
        <div className="notice">
          <div className="notice-title">This Passify can't update itself</div>
          <div style={{ fontSize: 13 }}>{i.why ? <>{i.why[0].toUpperCase() + i.why.slice(1)}.</> : "Replace its binary by hand and restart it."} You're on <span className="mono">{i.version}</span>.</div>
        </div>
      )}
      {i?.canUpdate && <ReleaseCard sys={i} />}
      {i?.canUpdate && <AutoUpdateCard />}
      {i && <ThisInstallCard sys={i} />}
    </>
  );
}

// releaseNotes is what updating brings, version by version.
const releaseNotes = (r: ReleaseInfo): VersionNote[] =>
  r.versions?.length ? r.versions : [{ version: r.latest ?? "", publishedAt: r.publishedAt, notes: r.notes ?? "" }];

// VersionsPage is the notes of every version up to the one that runs. They
// are part of Passify itself, so they show without internet.
export function VersionsPage() {
  const q = useQuery({ queryKey: ["changelog"], queryFn: api.changelog });
  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Settings", to: "/settings/servers" }, { label: "Update Passify", to: "/update" }, { label: "Versions" }]} /></div>
      <div className="page-head"><h1>What every version changed</h1></div>
      {!q.data ? <Waiting q={q} what="the versions" skel={<SkelCard lines={6} />} /> : (
        <div className="card card-pad"><VersionNotes versions={q.data.versions} current={q.data.version} /></div>
      )}
    </>
  );
}

// ReleaseCard: is there a newer Passify on GitHub, what changed, install it.
function ReleaseCard({ sys }: { sys: SystemInfo }) {
  const rel = useQuery({ queryKey: ["release"], queryFn: () => api.release(), staleTime: 10 * 60_000, meta: { quiet: true } });
  const ask = useConfirm();
  const qc = useQueryClient();
  const toast = useToast();
  const [checking, setChecking] = useState(false);
  const [editing, setEditing] = useState(false);
  const [repo, setRepo] = useState("");
  const r = rel.data;
  const check = async () => {
    setChecking(true);
    try {
      qc.setQueryData(["release"], await api.release(true));
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    } finally {
      setChecking(false);
    }
  };
  const install = async () => {
    if (!r?.latest) return;
    const ok = await ask({
      title: `Update Passify to ${r.latest}?`, confirmLabel: "Update and restart", busyLabel: "Downloading",
      body: <>Downloads {r.asset} from the <a href={r.url} target="_blank" rel="noreferrer">{r.latest} release</a>, checks its checksum and that it runs, then restarts Passify.
        Services keep running; the panel reloads by itself once the new version is up. If the new version doesn't start, the previous one comes back by itself.</>,
      run: async () => { await api.installRelease(r.latest!); },
    });
    if (ok) startUpdating(sys.startedAt, releaseNotes(r));
  };
  const saveRepo = async () => {
    try {
      qc.setQueryData(["release"], await api.setReleaseRepo(repo.trim()));
      setEditing(false);
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    }
  };
  if (rel.isLoading) return <div className="card card-pad"><div className="muted" style={{ fontSize: 13 }}><span className="spinner" /> Checking GitHub for a newer Passify…</div></div>;
  if (!r) return <Waiting q={rel} what="the newest release" />;
  const source = editing ? (
    <span style={{ display: "inline-flex", gap: 6, alignItems: "center" }}>
      <input className="input mono" style={{ height: 28, width: 220 }} value={repo} placeholder="owner/name (empty: default)" onChange={(e) => setRepo(e.target.value)} />
      <button type="button" className="btn sm" onClick={saveRepo}>Save</button>
      <button type="button" className="btn sm" onClick={() => setEditing(false)}>Cancel</button>
    </span>
  ) : (
    <>from <a href={`https://github.com/${r.repo}/releases`} target="_blank" rel="noreferrer" className="mono">{r.repo}</a>{" "}
      <button type="button" className="linkish ro-hide" onClick={() => { setRepo(r.repo); setEditing(true); }}>change</button></>
  );
  const footer = (
    <div className="muted" style={{ fontSize: 12, display: "flex", gap: 6, alignItems: "center", flexWrap: "wrap" }}>
      Releases {source} · checked {ago(r.checkedAt)}
      <button type="button" className="linkish" disabled={checking} onClick={check}>{checking ? "checking…" : "check now"}</button>
    </div>
  );
  if (r.error) return (
    <div className="notice">
      <div className="notice-title">Can't check for updates</div>
      <div style={{ fontSize: 13 }}>{r.error}</div>
      {footer}
    </div>
  );
  if (!r.available) return (
    <div className="card card-pad update-hero">
      <div className="update-hero-title"><span className="pill ok">Up to date</span> Passify {r.current}</div>
      <div className="muted" style={{ fontSize: 13 }}>This is the latest release.</div>
      {footer}
    </div>
  );
  return (
    <div className="card card-pad update-hero available">
      <div className="update-hero-title"><span className="pill info">New</span> Passify {r.latest} is available</div>
      <div style={{ fontSize: 13, color: "var(--text-2)" }}>
        {r.devBuild ? <>This is a development build (<span className="mono">{r.current}</span>); the {r.latest} release replaces it.</> : <>You're on {r.current}.</>}
        {r.publishedAt && <> Released {ago(r.publishedAt)}.</>}
        {" "}Updating takes about a minute. Services keep running, and if the new version doesn't start the previous one comes back by itself.
      </div>
      <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
        <button type="button" className="btn primary" onClick={install}>Update to {r.latest}</button>
        {r.url && <a className="btn" href={r.url} target="_blank" rel="noreferrer">Release on GitHub</a>}
      </div>
      <div className="update-notes">
        <div className="card-title" style={{ fontSize: 13 }}>What's new</div>
        <VersionNotes versions={releaseNotes(r)} />
      </div>
      {footer}
    </div>
  );
}

// AutoUpdateCard: install new releases by themselves, once a day in a
// chosen hour, behind the restore-drill gate.
function AutoUpdateCard() {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["auto-update"], queryFn: api.autoUpdate });
  const readOnly = useReadOnly();
  const [err, setErr] = useState("");
  const v = q.data;
  if (!v) return <Waiting q={q} what="automatic updates" />;
  const save = async (next: { enabled: boolean; hour: number }) => {
    setErr("");
    try { qc.setQueryData(["auto-update"], await api.setAutoUpdate(next)); } catch (e) { setErr(describeError(e).title); }
  };
  const st = v.status;
  return (
    <div className="card card-pad">
      <div className="card-head"><div className="card-title">Automatic updates</div></div>
      <div style={{ display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap", fontSize: 13 }}>
        <label className="check"><input type="checkbox" checked={v.enabled} disabled={readOnly} onChange={(e) => save({ enabled: e.target.checked, hour: v.hour })} /> Install new releases automatically</label>
        <span className="muted">daily at</span>
        <select className="select sm" style={{ width: "auto" }} value={v.hour} disabled={readOnly} aria-label="Update hour" onChange={(e) => save({ enabled: v.enabled, hour: +e.target.value })}>
          {Array.from({ length: 24 }, (_, h) => <option key={h} value={h}>{String(h).padStart(2, "0")}:00</option>)}
        </select>
      </div>
      <div className="muted" style={{ fontSize: 12 }}>
        Only when nothing is running, the last <Link to="/backups">restore drill</Link> passed and a fresh backup of Passify succeeds first. A version that doesn't start is rolled back.
        {!v.gate.ok && <> <b style={{ color: "var(--warn)" }}>On hold now:</b> {v.gate.why}.</>}
      </div>
      {st.state && st.at && (
        <div className="muted" style={{ fontSize: 12 }}>
          Last check {ago(st.at)}: <span className={"pill " + (st.state === "current" ? "ok" : st.state === "waiting" ? "warn" : st.state === "failed" ? "bad" : "info")}>{st.state}</span> {st.message}
        </div>
      )}
      {err && <div className="error-box">{err}</div>}
    </div>
  );
}

// ThisInstallCard: the running version, the last update, and installing a
// binary by hand (a build from scripts/release.sh).
function ThisInstallCard({ sys: i }: { sys: SystemInfo }) {
  const ask = useConfirm();
  const input = useRef<HTMLInputElement>(null);
  const u = i.lastUpdate;
  const pick = async (f: File) => {
    let older = ""; // why the server refused it, when it is an older version
    const ok = await ask({
      title: "Install this Passify?", confirmLabel: "Install and restart", busyLabel: "Uploading",
      body: <>Uploads <span className="mono">{f.name}</span> ({(f.size / 1024 / 1024).toFixed(1)} MB), checks it runs, swaps it in and restarts Passify.
        Services keep running; the panel reloads by itself once the new version is up. If the new version doesn't start, the previous one comes back by itself.</>,
      run: async () => {
        try { await api.updatePassify(f); } catch (e) {
          if (!(e instanceof ApiError && e.code === "older_version")) throw e;
          older = e.message;
        }
      },
    });
    if (!ok || (older && !await ask({
      title: "Go back to an older version?", danger: true, confirmLabel: "Install the older version", busyLabel: "Uploading",
      body: <>{older}.</>, run: () => api.updatePassify(f, true),
    }))) return;
    startUpdating(i.startedAt);
  };
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div className="card-title">This installation</div>
        {i.canUpdate && (
          <>
            <input ref={input} type="file" hidden onChange={(e) => { const f = e.target.files?.[0]; e.target.value = ""; if (f) pick(f); }} />
            <button type="button" className="btn sm ro-hide" title="Install a passifyd binary built with scripts/release.sh" onClick={() => input.current?.click()}>Install from file…</button>
          </>
        )}
      </div>
      <dl className="kv">
        <div><dt>Version</dt><dd><span className="mono">{i.version}</span> · <Link to="/update/versions">what every version changed</Link></dd></div>
        <div><dt>Running since</dt><dd>{ago(i.startedAt)}</dd></div>
        <div><dt>Platform</dt><dd className="mono">{i.os}/{i.arch}{i.systemd ? " · systemd" : ""}</dd></div>
        <div><dt>Last update</dt><dd>{u ? <>
          <span className="mono">{u.from} → {u.to}</span> <span className={"pill " + (u.state === "done" ? "ok" : u.state === "restarting" ? "warn" : "bad")}>{u.state.replace("_", " ")}</span>
          <div className="muted" style={{ fontSize: 12 }}>{u.actor} · {ago(u.at)}{u.message ? ` · ${u.message}` : ""}</div>
        </> : <span className="muted">None yet</span>}</dd></div>
      </dl>
    </div>
  );
}
