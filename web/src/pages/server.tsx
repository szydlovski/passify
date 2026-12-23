import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, ApiError } from "../api";
import { ago, Crumbs, describeError, Dialog, Empty, Help, Sheet, useConfirm, useToast } from "../ui";
import type { MeshSettings, ServerInfo } from "../api";
import { ServerHistory } from "../serverMetrics";
import { Skel, SkelCard, Waiting } from "../loading";
import { copyText } from "../clipboard";

export function ServerPage() {
  const { id } = useParams();
  const servers = useQuery({ queryKey: ["servers"], queryFn: api.servers });
  const s = servers.data?.find((x) => x.id === id);
  if (servers.data && !s) return <Empty title="Server not found" />;
  if (!s) return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Servers" }]} /></div>
      <div className="page-head"><Skel w={180} h={28} /></div>
      <Waiting q={servers} what="the server" skel={<SkelCard lines={4} />} />
    </>
  );
  const gb = (b: number) => (b / 1024 ** 3).toFixed(1) + " GB";
  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Servers" }, { label: s.name }]} /></div>
      <div className="page-head">
        <div className="title-row">
          <h1>{s.name}</h1>
          <span className={"pill " + (s.status === "online" ? "ok" : s.status === "waiting" ? "warn" : "bad")}>{STATUS[s.status] ?? "Unreachable"}</span>
        </div>
        <div style={{ display: "flex", gap: 8 }}>
          <RenameServer s={s} />
          {s.remote && <RemoveServer s={s} />}
        </div>
      </div>
      {s.remote && (
        <div className="notice quiet"><span className="muted" style={{ fontSize: 13 }}>
          {s.status === "waiting" ? "Waiting for its agent to report for the first time." : <>Runs as an agent{s.hostname ? <> on <span className="mono">{s.hostname}</span></> : ""}{s.version ? `, Passify ${s.version}` : ""}{s.lastSeen ? `, last report ${ago(s.lastSeen)}` : ""}.</>}
          {" "}{s.services ? `${s.services} service${s.services === 1 ? "" : "s"} run here.` : "No services run here yet: pick this server under a service's Settings → Server."}
        </span></div>
      )}
      <div className="card card-pad">
        <dl className="kv">
          <div><dt>Operating system</dt><dd>{s.os}</dd></div>
          <div><dt>Docker</dt><dd className="mono">{s.docker}</dd></div>
          <div><dt>CPUs</dt><dd>{s.cpus}</dd></div>
          <div><dt>Memory</dt><dd>{gb(s.memoryBytes)}</dd></div>
          <div><dt>Containers</dt><dd>{s.containersRunning} running of {s.containers}</dd></div>
          <div><dt>Images</dt><dd>{s.images} {!s.remote && <CleanupButton />}</dd></div>
        </dl>
      </div>
      {(s.remote || (servers.data?.length ?? 0) > 1) && <MeshCard s={s} />}
      <ServerHistory id={s.id} sharedHost={s.sharedHost} />
      {!s.remote && (
        <div className="muted" style={{ fontSize: 13 }}><Link to="/update">Update Passify</Link> · version and other servers: <Link to="/settings/servers">Settings → Servers & updates</Link>.</div>
      )}
    </>
  );
}

// ServersSettings is Settings → Servers & updates: which Passify runs here,
// updating it, and the servers joined to it.
export function ServersSettings() {
  const servers = useQuery({ queryKey: ["servers"], queryFn: api.servers });
  return (
    <>
      <PassifyCard />
      {servers.data ? <OtherServers servers={servers.data.filter((x) => x.remote)} /> : <Waiting q={servers} what="the servers" />}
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
    body: <>Removes built images except the one each service runs and its two newest, copies kept for other servers, images of deleted services, dangling images and build cache unused for a week. This also runs by itself every day.</>,
    run: async () => {
      const r = await api.pruneImages();
      const gb = ((r.spaceReclaimed + r.registryReclaimed) / 1024 ** 3).toFixed(2);
      const shipped = r.registryRemoved ? `, ${r.registryRemoved} from the registry for other servers (${(r.registryReclaimed / 1024 ** 3).toFixed(2)} GB)` : "";
      toast({ title: `Freed ${gb} GB`, body: `${r.imagesRemoved.length} image${r.imagesRemoved.length === 1 ? "" : "s"} removed${shipped}${r.errors?.length ? `; ${r.errors.length} couldn't be` : ""}.` });
      qc.invalidateQueries({ queryKey: ["servers"] });
    },
  });
  return <button type="button" className="btn sm ro-hide" style={{ marginLeft: 8 }} onClick={run}>Clean up…</button>;
}

// PassifyCard shows which Passify runs here and links to the update
// screen, which holds everything about updating it.
function PassifyCard() {
  const sys = useQuery({ queryKey: ["system"], queryFn: api.system });
  const tunnel = useQuery({ queryKey: ["tunnel"], queryFn: api.tunnel });
  const rel = useQuery({ queryKey: ["release"], queryFn: () => api.release(), staleTime: 10 * 60_000, retry: false, meta: { quiet: true }, enabled: !!sys.data?.canUpdate });
  const i = sys.data;
  if (!i) return <Waiting q={sys} what="the Passify version" />;
  const r = rel.data;
  return (
    <div className="card card-pad">
      <div className="card-head"><div className="card-title">Passify</div></div>
      <Link to="/update" className={"update-link" + (r?.available ? " available" : "")}>
        <span>
          {!i.canUpdate ? <>Updates: {i.why ?? "not available here"}</>
            : r?.available ? <><b>Passify {r.latest} is available.</b> You're on {r.current}.</>
            : r?.error ? <>Can't check for updates right now.</>
            : r ? <>Up to date: {r.current} is the latest release.</>
            : <>Checking for updates…</>}
        </span>
        <span className="update-link-go">{r?.available ? "Update" : "Updates"} →</span>
      </Link>
      <dl className="kv">
        <div><dt>Version</dt><dd className="mono">{i.version}</dd></div>
        <div><dt>Running since</dt><dd>{ago(i.startedAt)}</dd></div>
        <div><dt>Platform</dt><dd className="mono">{i.os}/{i.arch}{i.systemd ? " · systemd" : ""}</dd></div>
        <div><dt>Proxy</dt><dd>Caddy <span className="muted">(passify-caddy)</span></dd></div>
        <div><dt>Cloudflare Tunnel</dt><dd>{tunnel.data?.enabled
          ? <>{tunnel.data.status ?? "unknown"} · <span className="muted">passify-cloudflared</span></>
          : <Link to="/settings/network">off</Link>}</dd></div>
      </dl>
    </div>
  );
}

const STATUS: Record<string, string> = { online: "Online", offline: "Offline", waiting: "Waiting", unreachable: "Unreachable" };

// OtherServers lists remote servers and adds one: its passifyd runs as an
// agent and reports here.
function OtherServers({ servers }: { servers: ServerInfo[] }) {
  const [adding, setAdding] = useState(false);
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Other servers <Help>Servers joined over a WireGuard mesh. Services run on them when their settings say so; this server still builds images and serves every domain.</Help></div>
        </div>
        <button type="button" className="btn sm" onClick={() => setAdding(true)}>Add server</button>
      </div>
      {servers.map((x) => (
        <Link key={x.id} to={`/servers/${x.id}`} className="op-row">
          <div className="top"><span style={{ fontWeight: 600 }}>{x.name}</span><span className={"pill " + (x.status === "online" ? "ok" : x.status === "waiting" ? "warn" : "bad")}>{STATUS[x.status] ?? x.status}</span></div>
          <div className="muted" style={{ fontSize: 13 }}>{x.lastSeen
            ? `${x.hostname ?? ""} · last report ${ago(x.lastSeen)} · ${meshLine(x)} · ${x.services ?? 0} service${x.services === 1 ? "" : "s"}`
            : "No report yet"}</div>
          {x.problem && <div style={{ fontSize: 13, color: "var(--bad)" }}>{x.problem.charAt(0).toUpperCase() + x.problem.slice(1)}</div>}
        </Link>
      ))}
      {adding && <AddServer onClose={() => setAdding(false)} />}
    </div>
  );
}

function AddServer({ onClose }: { onClose: () => void }) {
  const qc = useQueryClient();
  const toast = useToast();
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [cmd, setCmd] = useState("");
  const [install, setInstall] = useState("");
  const add = async () => {
    setBusy(true);
    setErr("");
    try {
      const r = await api.addServer(name.trim());
      setCmd(r.command);
      setInstall(r.install);
      qc.invalidateQueries({ queryKey: ["servers"] });
    } catch (e) {
      setErr(describeError(e).title);
    } finally {
      setBusy(false);
    }
  };
  return (
    <Sheet title="Add server" onClose={onClose} footer={cmd
      ? <button type="button" className="btn primary" onClick={onClose}>Done</button>
      : <button type="button" className="btn primary" disabled={busy || !name.trim()} onClick={add}>{busy ? "Adding…" : "Add"}</button>}>
      {!cmd ? (
        <>
          <label className="field"><span>Name</span><input className="input" value={name} onChange={(e) => setName(e.target.value.toLowerCase())} placeholder="edge-1" autoFocus /></label>
          {err && <div className="error-box">{err}</div>}
        </>
      ) : (
        <>
          <div className="muted" style={{ fontSize: 13 }}>
            On the new server (Ubuntu or Debian with Docker), run this as root. It installs the same Passify release as an agent under systemd.
            The token is shown only now.
          </div>
          <pre className="diff code" style={{ whiteSpace: "pre-wrap", wordBreak: "break-all", margin: 0 }}>{install}</pre>
          <button type="button" className="btn sm" onClick={() => { copyText(install).then(() => toast({ title: "Copied" })); }}>Copy install command</button>
          <div className="muted" style={{ fontSize: 13 }}>
            Or, with <span className="mono">passifyd</span> already there: <span className="mono" style={{ wordBreak: "break-all" }}>{cmd}</span>
          </div>
          <div className="muted" style={{ fontSize: 13 }}>
            The servers connect over WireGuard on UDP port {MESH_PORT}. Open it on both sides (or at least on one: a server behind NAT calls out and stays connected).
            Behind NAT with forwarded ports, set the forwarded port under the server's Mesh card once it reports.
          </div>
        </>
      )}
    </Sheet>
  );
}

// RenameServer: a remote server's name is what services' specs say, so
// they follow it; the main server's only changes how it is shown.
function RenameServer({ s }: { s: ServerInfo }) {
  const qc = useQueryClient();
  const toast = useToast();
  const [name, setName] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const clean = (v: string) => (s.remote ? v.toLowerCase().replace(/[^a-z0-9-]/g, "-") : v);
  const save = async () => {
    if (name === null || busy) return;
    setBusy(true);
    setErr("");
    try {
      const r = await api.renameServer(s.id, name.trim());
      await qc.invalidateQueries({ queryKey: ["servers"] });
      await qc.invalidateQueries({ queryKey: ["services"] });
      setName(null);
      toast({ title: `Renamed to ${r.name || "its host name"}`, body: r.warning ?? (r.services ? `${r.services} service(s) there follow the new name; nothing redeploys.` : undefined) });
    } catch (e) {
      setErr(describeError(e).title);
    } finally {
      setBusy(false);
    }
  };
  return (
    <>
      <button type="button" className="btn ro-hide" onClick={() => setName(s.name)}>Rename…</button>
      {name !== null && (
        <Dialog title={`Rename ${s.name}`} size="sm" onClose={() => !busy && setName(null)} footer={
          <>
            <button type="button" className="btn" onClick={() => setName(null)} disabled={busy}>Cancel</button>
            <button type="button" className="btn primary" onClick={save} disabled={busy || (s.remote && !name.trim())}>{busy ? <><span className="spinner" /> Renaming…</> : "Rename"}</button>
          </>
        }>
          <label className="field"><span>Name</span>
            <input className={"input" + (s.remote ? " mono" : "")} value={name} autoFocus onChange={(e) => setName(clean(e.target.value))}
              onKeyDown={(e) => e.key === "Enter" && save()} placeholder={s.remote ? "node2" : "its host name"} />
            <small>{s.remote
              ? "Services that run there follow the new name in every revision; nothing moves or redeploys. A stack file (passify.json) that names it needs the new name too."
              : "How the main server is shown. Empty: its host name."}</small></label>
          {err && <div className="error-box">{err}</div>}
        </Dialog>
      )}
    </>
  );
}

function RemoveServer({ s }: { s: ServerInfo }) {
  const ask = useConfirm();
  const qc = useQueryClient();
  const nav = useNavigate();
  const remove = async (force: boolean) => { await api.removeServer(s.id, force); await qc.invalidateQueries({ queryKey: ["servers"] }); nav("/servers/local"); };
  const run = () => ask({
    title: `Remove ${s.name}?`, danger: true, confirmLabel: "Remove", busyLabel: "Removing",
    body: <>Its agent token stops working, it leaves the mesh and its metrics are deleted. Services must move off it first. Stop <span className="mono">passifyd agent</span> on that server too.</>,
    run: async () => {
      try {
        await remove(false);
      } catch (e) {
        if (!(e instanceof ApiError) || e.code !== "leftovers") throw e;
        const why = e.message;
        setTimeout(() => ask({
          title: `Remove ${s.name} anyway?`, danger: true, confirmLabel: "Remove anyway", busyLabel: "Removing",
          body: <>{why}. Passify removes them when the server answers again. If you remove the server now, they stay there until you clean them up by hand.</>,
          run: () => remove(true),
        }));
      }
    },
  });
  return <button type="button" className="btn" onClick={run}>Remove…</button>;
}

const MESH_PORT = 51820;

function meshLine(x: ServerInfo): string {
  const m = x.mesh;
  if (!m?.joined) return "not in the mesh";
  if (m.error) return "mesh error";
  if (m.handshake === undefined || m.handshake < 0) return "mesh: no handshake yet";
  return m.handshake < 180 ? "mesh connected" : `mesh: last handshake ${Math.round(m.handshake / 60)} min ago`;
}

// MeshCard: how this server takes part in the WireGuard mesh, and the
// addresses other servers use to reach it.
function MeshCard({ s }: { s: ServerInfo }) {
  const qc = useQueryClient();
  const toast = useToast();
  const m = s.mesh;
  const [edit, setEdit] = useState<MeshSettings | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  if (!m) return null;
  const save = async () => {
    if (!edit) return;
    setBusy(true);
    setErr("");
    try {
      await api.setServerMesh(s.id, { ...edit, listenPort: edit.listenPort || undefined });
      await qc.invalidateQueries({ queryKey: ["servers"] });
      setEdit(null);
      toast({ title: "Mesh settings saved", body: s.remote ? "The agent picks them up with its next report." : undefined });
    } catch (e) {
      setErr(describeError(e).title);
    } finally {
      setBusy(false);
    }
  };
  let state: React.ReactNode;
  if (!s.remote) state = m.error ? <span className="pill bad">error</span> : m.mode ? <span className="pill ok">up</span> : <span className="pill">off</span>;
  else if (!m.joined) state = <span className="pill warn">not joined</span>;
  else if (m.error) state = <span className="pill bad">error</span>;
  else if (m.handshake === undefined || m.handshake < 0) state = <span className="pill warn">no handshake</span>;
  else state = <span className={"pill " + (m.handshake < 180 ? "ok" : "warn")}>{m.handshake < 180 ? "connected" : "stale"}</span>;
  const port = m.settings.listenPort || MESH_PORT;
  return (
    <div className="card card-pad" style={{ marginTop: 16 }}>
      <div className="card-head">
        <div>
          <div className="card-title">Mesh {state}</div>
          <div className="muted" style={{ fontSize: 13 }}>WireGuard between this Passify's servers{m.mode ? ` (${m.mode === "kernel" ? "kernel" : "built into passifyd"})` : ""}.</div>
        </div>
        {!edit && <button type="button" className="btn sm" onClick={() => setEdit({ ...m.settings })}>Edit</button>}
      </div>
      {m.error && <div className="error-box" style={{ marginBottom: 12 }}>{m.error}</div>}
      {s.remote && !m.joined && <div className="muted" style={{ fontSize: 13, marginBottom: 12 }}>
        Its agent doesn't take part in the mesh: update it to this Passify's version, run it as root, and without <span className="mono">-no-mesh</span>.
      </div>}
      {s.remote && m.joined && (m.handshake === undefined || m.handshake < 0) && <div className="muted" style={{ fontSize: 13, marginBottom: 12 }}>
        The servers haven't reached each other yet. Check that UDP {port} is open on this server (or on the main server), and that the addresses below are right; behind NAT, set the forwarded port.
      </div>}
      {!edit ? (
        <dl className="kv">
          <div><dt>Mesh address</dt><dd className="mono">{m.address}</dd></div>
          <div><dt>WireGuard port</dt><dd className="mono">UDP {port}</dd></div>
          <div><dt>Reached over IPv4 at</dt><dd className="mono">{m.endpoint4 || <span className="muted">unknown (it connects out)</span>}{m.settings.endpoint4 ? "" : m.endpoint4 ? <span className="muted"> · detected</span> : ""}</dd></div>
          <div><dt>Reached over IPv6 at</dt><dd className="mono">{m.endpoint6 || <span className="muted">—</span>}{m.settings.endpoint6 ? "" : m.endpoint6 ? <span className="muted"> · detected</span> : ""}</dd></div>
          {m.publicKey && <div><dt>Public key</dt><dd className="mono" style={{ fontSize: 12, wordBreak: "break-all" }}>{m.publicKey}</dd></div>}
        </dl>
      ) : (
        <>
          <div className="row" style={{ flexWrap: "wrap" }}>
            <label className="field" style={{ flex: "1 1 120px" }}><span>WireGuard port (UDP)</span>
              <input className="input mono" value={edit.listenPort ?? ""} placeholder={String(MESH_PORT)} inputMode="numeric"
                onChange={(e) => setEdit({ ...edit, listenPort: Number(e.target.value.replace(/\D/g, "")) || undefined })} />
              <small>What WireGuard listens on here.</small></label>
            <label className="field" style={{ flex: "2 1 220px" }}><span>IPv4 address:port others send to</span>
              <input className="input mono" value={edit.endpoint4 ?? ""} placeholder={m.endpoint4 || "203.0.113.7:51820"}
                onChange={(e) => setEdit({ ...edit, endpoint4: e.target.value || undefined })} />
              <small>Behind NAT: the public address and the forwarded port. Empty: detected.</small></label>
          </div>
          <div className="row" style={{ flexWrap: "wrap" }}>
            <label className="field" style={{ flex: "2 1 220px" }}><span>IPv6 [address]:port</span>
              <input className="input mono" value={edit.endpoint6 ?? ""} placeholder={m.endpoint6 || "[2001:db8::7]:51820"}
                onChange={(e) => setEdit({ ...edit, endpoint6: e.target.value || undefined })} />
              <small>Empty: its first public IPv6 address. Used whenever both sides have IPv6.</small></label>
          </div>
          <label className="check"><input type="checkbox" checked={!!edit.noIPv6} onChange={(e) => setEdit({ ...edit, noIPv6: e.target.checked || undefined })} /> Don't use IPv6 for the mesh</label>
          {err && <div className="error-box">{err}</div>}
          <div style={{ display: "flex", gap: 8, marginTop: 8 }}>
            <button type="button" className="btn primary sm" disabled={busy} onClick={save}>{busy ? "Saving…" : "Save"}</button>
            <button type="button" className="btn sm" onClick={() => { setEdit(null); setErr(""); }}>Cancel</button>
          </div>
        </>
      )}
    </div>
  );
}
