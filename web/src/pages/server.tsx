import { useRef, useState } from "react";
import { Link, useParams } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import { ago, Crumbs, Empty, useConfirm, useToast } from "../ui";
import { ServerHistory } from "../serverMetrics";

export function ServerPage() {
  const { id } = useParams();
  const servers = useQuery({ queryKey: ["servers"], queryFn: api.servers });
  const s = servers.data?.find((x) => x.id === id);
  if (servers.data && !s) return <Empty title="Server not found" />;
  if (!s) return null;
  const gb = (b: number) => (b / 1024 ** 3).toFixed(1) + " GB";
  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Servers" }, { label: s.name }]} /></div>
      <div className="page-head">
        <div className="title-row">
          <h1>{s.name}</h1>
          <span className={"pill " + (s.status === "online" ? "ok" : "bad")}>{s.status === "online" ? "Online" : "Unreachable"}</span>
        </div>
      </div>
      <div className="card card-pad">
        <dl className="kv">
          <div><dt>Operating system</dt><dd>{s.os}</dd></div>
          <div><dt>Docker</dt><dd className="mono">{s.docker}</dd></div>
          <div><dt>CPUs</dt><dd>{s.cpus}</dd></div>
          <div><dt>Memory</dt><dd>{gb(s.memoryBytes)}</dd></div>
          <div><dt>Containers</dt><dd>{s.containersRunning} running of {s.containers}</dd></div>
          <div><dt>Images</dt><dd>{s.images} <CleanupButton /></dd></div>
        </dl>
      </div>
      <ServerHistory id={s.id} />
      <PassifyCard />
    </>
  );
}

// CleanupButton removes old built images and stale build cache now; it
// also runs by itself once a day.
function CleanupButton() {
  const ask = useConfirm();
  const toast = useToast();
  const qc = useQueryClient();
  const run = () => ask({
    title: "Clean up images?", confirmLabel: "Clean up", busyLabel: "Cleaning up",
    body: <>Removes built images except the one each service runs and its two newest, images of deleted services, dangling images and build cache unused for a week. This also runs by itself every day.</>,
    run: async () => {
      const r = await api.pruneImages();
      const gb = (r.spaceReclaimed / 1024 ** 3).toFixed(2);
      toast({ title: `Freed ${gb} GB`, body: `${r.imagesRemoved.length} image${r.imagesRemoved.length === 1 ? "" : "s"} removed${r.errors?.length ? `; ${r.errors.length} couldn't be` : ""}.` });
      qc.invalidateQueries({ queryKey: ["servers"] });
    },
  });
  return <button type="button" className="btn sm" style={{ marginLeft: 8 }} onClick={run}>Clean up…</button>;
}

// ReleaseBlock: is there a newer Passify on GitHub, and install it.
function ReleaseBlock() {
  const rel = useQuery({ queryKey: ["release"], queryFn: () => api.release(), staleTime: 10 * 60_000 });
  const ask = useConfirm();
  const toast = useToast();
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
        Services keep running; the panel reconnects in a few seconds. If the new version doesn't start, the previous one comes back by itself.</>,
      run: async () => { await api.installRelease(r.latest!); },
    });
    if (ok) {
      toast({ title: "Passify is restarting" });
      setTimeout(() => { qc.invalidateQueries({ queryKey: ["system"] }); qc.invalidateQueries({ queryKey: ["release"] }); }, 4000);
    }
  };
  const saveRepo = async () => {
    qc.setQueryData(["release"], await api.setReleaseRepo(repo.trim()));
    setEditing(false);
  };
  if (rel.isLoading) return <div className="muted" style={{ fontSize: 13 }}><span className="spinner" /> Checking GitHub for a newer Passify…</div>;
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
  return (
    <div className={"notice" + (r.available ? "" : " quiet")} style={{ margin: "0 0 12px" }}>
      {r.error ? (
        <>
          <div className="notice-title">Can't check for updates</div>
          <div style={{ fontSize: 13 }}>{r.error}</div>
        </>
      ) : r.available ? (
        <>
          <div className="notice-title">Passify {r.latest} is available</div>
          <div style={{ fontSize: 13 }}>
            {r.devBuild ? <>This is a development build (<span className="mono">{r.current}</span>); the {r.latest} release replaces it.</> : <>You're on {r.current}.</>}
            {r.publishedAt && <> Released {ago(r.publishedAt)}.</>} <a href={r.url} target="_blank" rel="noreferrer">Release notes</a>
          </div>
          <div><button type="button" className="btn primary sm" onClick={install}>Update to {r.latest}</button></div>
        </>
      ) : (
        <div style={{ fontSize: 13 }}><b>Up to date.</b> {r.current} is the latest release.</div>
      )}
      <div className="muted" style={{ fontSize: 12, display: "flex", gap: 6, alignItems: "center", flexWrap: "wrap" }}>
        Releases {source} · checked {ago(r.checkedAt)}
        <button type="button" className="linkish" disabled={checking} onClick={check}>{checking ? "checking…" : "check now"}</button>
      </div>
    </div>
  );
}

// PassifyCard shows which Passify runs here and installs a new one.
function PassifyCard() {
  const sys = useQuery({ queryKey: ["system"], queryFn: api.system, refetchInterval: (q) => (q.state.data?.lastUpdate?.state === "restarting" ? 2000 : false) });
  const tunnel = useQuery({ queryKey: ["tunnel"], queryFn: api.tunnel });
  const ask = useConfirm();
  const toast = useToast();
  const qc = useQueryClient();
  const input = useRef<HTMLInputElement>(null);
  const i = sys.data;
  if (!i) return null;
  const u = i.lastUpdate;

  const pick = async (f: File) => {
    const ok = await ask({
      title: "Install this Passify?", confirmLabel: "Install and restart", busyLabel: "Uploading",
      body: <>Uploads <span className="mono">{f.name}</span> ({(f.size / 1024 / 1024).toFixed(1)} MB), checks it runs, swaps it in and restarts Passify.
        Services keep running; the panel reconnects in a few seconds. If the new version doesn't start, the previous one comes back by itself.</>,
      run: async () => { await api.updatePassify(f); },
    });
    if (ok) {
      toast({ title: "Passify is restarting" });
      setTimeout(() => qc.invalidateQueries({ queryKey: ["system"] }), 3000);
    }
  };

  return (
    <div className="card card-pad" style={{ marginTop: 16 }}>
      <div className="card-head">
        <div className="card-title">Passify</div>
        {i.canUpdate && (
          <>
            <input ref={input} type="file" hidden onChange={(e) => { const f = e.target.files?.[0]; e.target.value = ""; if (f) pick(f); }} />
            <button type="button" className="btn sm" title="Install a passifyd binary built with scripts/release.sh" onClick={() => input.current?.click()}>Install from file…</button>
          </>
        )}
      </div>
      {i.canUpdate && <ReleaseBlock />}
      <dl className="kv">
        <div><dt>Version</dt><dd className="mono">{i.version}</dd></div>
        <div><dt>Running since</dt><dd>{ago(i.startedAt)}</dd></div>
        <div><dt>Platform</dt><dd className="mono">{i.os}/{i.arch}{i.systemd ? " · systemd" : ""}</dd></div>
        <div><dt>Proxy</dt><dd>Caddy <span className="muted">(passify-caddy)</span></dd></div>
        <div><dt>Cloudflare Tunnel</dt><dd>{tunnel.data?.enabled
          ? <>{tunnel.data.status ?? "unknown"} · <span className="muted">passify-cloudflared</span></>
          : <Link to="/settings/integrations">off</Link>}</dd></div>
        {u && <div><dt>Last update</dt><dd>
          <span className="mono">{u.from} → {u.to}</span> <span className={"pill " + (u.state === "done" ? "ok" : u.state === "restarting" ? "warn" : "bad")}>{u.state.replace("_", " ")}</span>
          <div className="muted" style={{ fontSize: 12 }}>{u.actor} · {ago(u.at)}{u.message ? ` · ${u.message}` : ""}</div>
        </dd></div>}
      </dl>
      {!i.canUpdate && i.why && <div className="muted" style={{ fontSize: 12 }}>Updates: {i.why}.</div>}
    </div>
  );
}
