import { Fragment, useRef, useState, type ReactNode } from "react";
import { Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import type { SystemInfo } from "../api";
import { ago, Crumbs, describeError, useConfirm } from "../ui";
import { startUpdating } from "../updating";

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
      {sys.error && <div className="error-box">{describeError(sys.error).title}</div>}
      {i && !i.canUpdate && (
        <div className="notice">
          <div className="notice-title">This Passify can't update itself</div>
          <div style={{ fontSize: 13 }}>{i.why ? <>{i.why[0].toUpperCase() + i.why.slice(1)}.</> : "Replace its binary by hand and restart it."} You're on <span className="mono">{i.version}</span>.</div>
        </div>
      )}
      {i?.canUpdate && <RequestCard sys={i} />}
      {i?.canUpdate && <ReleaseCard sys={i} />}
      {i?.canUpdate && <AutoUpdateCard />}
      {i && <ThisInstallCard sys={i} />}
    </>
  );
}

// RequestCard: an update an assistant (or a script with the API token)
// asked for. Only a person approves it, here.
function RequestCard({ sys }: { sys: SystemInfo }) {
  const q = useQuery({ queryKey: ["update-request"], queryFn: api.updateRequest, refetchInterval: 15_000 });
  const rel = useQuery({ queryKey: ["release"], queryFn: () => api.release(), staleTime: 10 * 60_000 });
  const qc = useQueryClient();
  const ask = useConfirm();
  const [err, setErr] = useState("");
  const req = q.data?.request;
  if (!req) return null;
  const what = req.source.release || req.source.url || "a new version";
  const approve = async () => {
    const ok = await ask({
      title: `Update Passify to ${what}?`, confirmLabel: "Approve and update", busyLabel: "Downloading",
      body: <>{req.actor} asked for this {ago(req.at)}. Passify downloads {req.source.release ? <>the {req.source.release} release from <span className="mono">{rel.data?.repo ?? "GitHub"}</span></> : <span className="mono">{req.source.url}</span>}, checks it runs, then restarts.
        Services keep running, and if the new version doesn't start the previous one comes back by itself.</>,
      run: async () => { await api.approveUpdate(req.id); },
    });
    if (ok) startUpdating(sys.startedAt);
  };
  const decline = async () => {
    setErr("");
    try { await api.declineUpdate(req.id); qc.setQueryData(["update-request"], { request: null }); } catch (e) { setErr(describeError(e).title); }
  };
  return (
    <div className="card card-pad update-hero available">
      <div className="update-hero-title"><span className="pill warn">Needs you</span> {req.actor} asks to update Passify to {what}</div>
      <div style={{ fontSize: 13, color: "var(--text-2)" }}>
        Assistants and API tokens can ask for an update but never install one: nothing happens until you approve. You're on {sys.version}. The request expires in {Math.max(1, Math.round((new Date(req.expiresAt).getTime() - Date.now()) / 60_000))} min.
      </div>
      <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
        <button type="button" className="btn primary" onClick={approve}>Approve and update</button>
        <button type="button" className="btn" onClick={decline}>Decline</button>
      </div>
      {err && <div className="error-box">{err}</div>}
    </div>
  );
}

// ReleaseCard: is there a newer Passify on GitHub, what changed, install it.
function ReleaseCard({ sys }: { sys: SystemInfo }) {
  const rel = useQuery({ queryKey: ["release"], queryFn: () => api.release(), staleTime: 10 * 60_000 });
  const ask = useConfirm();
  const qc = useQueryClient();
  const [checking, setChecking] = useState(false);
  const [editing, setEditing] = useState(false);
  const [repo, setRepo] = useState("");
  const r = rel.data;
  const check = async () => {
    setChecking(true);
    try { qc.setQueryData(["release"], await api.release(true)); } finally { setChecking(false); }
  };
  const install = async () => {
    if (!r?.latest) return;
    const ok = await ask({
      title: `Update Passify to ${r.latest}?`, confirmLabel: "Update and restart", busyLabel: "Downloading",
      body: <>Downloads {r.asset} from the <a href={r.url} target="_blank" rel="noreferrer">{r.latest} release</a>, checks its checksum and that it runs, then restarts Passify.
        Services keep running; the panel reloads by itself once the new version is up. If the new version doesn't start, the previous one comes back by itself.</>,
      run: async () => { await api.installRelease(r.latest!); },
    });
    if (ok) startUpdating(sys.startedAt);
  };
  const saveRepo = async () => {
    qc.setQueryData(["release"], await api.setReleaseRepo(repo.trim()));
    setEditing(false);
  };
  if (rel.isLoading) return <div className="card card-pad"><div className="muted" style={{ fontSize: 13 }}><span className="spinner" /> Checking GitHub for a newer Passify…</div></div>;
  if (rel.error) return <div className="error-box">{describeError(rel.error).title}</div>;
  if (!r) return null;
  const source = editing ? (
    <span style={{ display: "inline-flex", gap: 6, alignItems: "center" }}>
      <input className="input mono" style={{ height: 28, width: 220 }} value={repo} placeholder="owner/name (empty: default)" onChange={(e) => setRepo(e.target.value)} />
      <button type="button" className="btn sm" onClick={saveRepo}>Save</button>
      <button type="button" className="btn sm" onClick={() => setEditing(false)}>Cancel</button>
    </span>
  ) : (
    <>from <a href={`https://github.com/${r.repo}/releases`} target="_blank" rel="noreferrer" className="mono">{r.repo}</a>{" "}
      <button type="button" className="linkish" onClick={() => { setRepo(r.repo); setEditing(true); }}>change</button></>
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
      {r.notes?.trim() && (
        <div className="update-notes">
          <div className="card-title" style={{ fontSize: 13 }}>What's new in {r.name || r.latest}</div>
          <Notes md={r.notes} />
        </div>
      )}
      {footer}
    </div>
  );
}

// AutoUpdateCard: install new releases by themselves, once a day in a
// chosen hour, behind the restore-drill gate.
function AutoUpdateCard() {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["auto-update"], queryFn: api.autoUpdate });
  const [err, setErr] = useState("");
  const v = q.data;
  if (!v) return null;
  const save = async (next: { enabled: boolean; hour: number }) => {
    setErr("");
    try { qc.setQueryData(["auto-update"], await api.setAutoUpdate(next)); } catch (e) { setErr(describeError(e).title); }
  };
  const st = v.status;
  return (
    <div className="card card-pad">
      <div className="card-head"><div className="card-title">Automatic updates</div></div>
      <div style={{ display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap", fontSize: 13 }}>
        <label className="check"><input type="checkbox" checked={v.enabled} onChange={(e) => save({ enabled: e.target.checked, hour: v.hour })} /> Install new releases automatically</label>
        <span className="muted">daily at</span>
        <select className="select sm" style={{ width: "auto" }} value={v.hour} aria-label="Update hour" onChange={(e) => save({ enabled: v.enabled, hour: +e.target.value })}>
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
    const ok = await ask({
      title: "Install this Passify?", confirmLabel: "Install and restart", busyLabel: "Uploading",
      body: <>Uploads <span className="mono">{f.name}</span> ({(f.size / 1024 / 1024).toFixed(1)} MB), checks it runs, swaps it in and restarts Passify.
        Services keep running; the panel reloads by itself once the new version is up. If the new version doesn't start, the previous one comes back by itself.</>,
      run: async () => { await api.updatePassify(f); },
    });
    if (ok) startUpdating(i.startedAt);
  };
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div className="card-title">This installation</div>
        {i.canUpdate && (
          <>
            <input ref={input} type="file" hidden onChange={(e) => { const f = e.target.files?.[0]; e.target.value = ""; if (f) pick(f); }} />
            <button type="button" className="btn sm" title="Install a passifyd binary built with scripts/release.sh" onClick={() => input.current?.click()}>Install from file…</button>
          </>
        )}
      </div>
      <dl className="kv">
        <div><dt>Version</dt><dd className="mono">{i.version}</dd></div>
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

// Notes renders a release body: headings, bullets and paragraphs, with
// `code`, **bold** and [links](…). Everything is text; no HTML is injected.
function Notes({ md }: { md: string }) {
  const blocks: ReactNode[] = [];
  let list: string[] = [];
  let para: string[] = [];
  const flush = () => {
    if (list.length) blocks.push(<ul key={blocks.length}>{list.map((x, k) => <li key={k}>{inline(x)}</li>)}</ul>);
    if (para.length) blocks.push(<p key={blocks.length}>{inline(para.join(" "))}</p>);
    list = []; para = [];
  };
  for (const raw of md.replace(/\r/g, "").split("\n")) {
    const line = raw.trim();
    const h = /^#{1,6}\s+(.*)$/.exec(line);
    const li = /^[-*+]\s+(.*)$/.exec(line);
    if (!line) flush();
    else if (h) { flush(); blocks.push(<div key={blocks.length} className="update-notes-h">{inline(h[1])}</div>); }
    else if (li) { if (para.length) flush(); list.push(li[1]); }
    else if (list.length && /^\s{2,}/.test(raw)) list[list.length - 1] += " " + line;
    else { if (list.length) flush(); para.push(line); }
  }
  flush();
  return <div className="update-notes-body">{blocks}</div>;
}

function inline(s: string): ReactNode {
  const out: ReactNode[] = [];
  const re = /`([^`]+)`|\*\*([^*]+)\*\*|\[([^\]]+)\]\((https?:\/\/[^)\s]+)\)/g;
  let last = 0;
  let m: RegExpExecArray | null;
  while ((m = re.exec(s))) {
    if (m.index > last) out.push(s.slice(last, m.index));
    if (m[1]) out.push(<code key={m.index}>{m[1]}</code>);
    else if (m[2]) out.push(<b key={m.index}>{m[2]}</b>);
    else out.push(<a key={m.index} href={m[4]} target="_blank" rel="noreferrer">{m[3]}</a>);
    last = re.lastIndex;
  }
  if (last < s.length) out.push(s.slice(last));
  return <Fragment>{out}</Fragment>;
}
