import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "./api";
import { ago, describeError, Sheet, useConfirm, useToast } from "./ui";
import { Waiting } from "./loading";

// RegistriesCard: logins for private image registries.
export function RegistriesCard() {
  const q = useQuery({ queryKey: ["registries"], queryFn: api.registries });
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const [edit, setEdit] = useState<{ host: string; username: string } | null>(null);
  if (!q.data) return <Waiting q={q} what="the registry logins" />;
  const remove = async (host: string) => {
    const ok = await ask({
      title: `Remove the ${host} login?`, confirmLabel: "Remove", busyLabel: "Removing", danger: true,
      body: <>Running services keep running. The next deploy that pulls a private image from {host} fails until you add a login again.</>,
      run: async () => { await api.removeRegistry(host); await qc.invalidateQueries({ queryKey: ["registries"] }); },
    });
    if (ok) toast({ title: `${host} login removed` });
  };
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div className="card-title">Image registries</div>
        <button type="button" className="btn sm" onClick={() => setEdit({ host: q.data.length ? "" : "ghcr.io", username: "" })}>Add login</button>
      </div>
      <div style={{ fontSize: 14, lineHeight: 1.6, color: "var(--text-2)" }}>
        Logins for private images, used whenever Passify pulls: image services, base images of builds and compose stacks.
      </div>
      {q.data.map((x) => (
        <div className="op-row" key={x.host}>
          <div className="top">
            <span className="mono" style={{ fontWeight: 600 }}>{x.host}</span>
            <span className="muted" style={{ fontSize: 13, flex: 1 }}>{x.username} · added {ago(x.createdAt)}</span>
            <button type="button" className="btn sm" onClick={() => setEdit(x)}>Change</button>
            <button type="button" className="btn sm danger" onClick={() => remove(x.host)}>Remove…</button>
          </div>
        </div>
      ))}
      {edit && <RegistrySheet start={edit} onClose={() => setEdit(null)} />}
    </div>
  );
}

function RegistrySheet({ start, onClose }: { start: { host: string; username: string }; onClose: () => void }) {
  const qc = useQueryClient();
  const toast = useToast();
  const [host, setHost] = useState(start.host);
  const [username, setUsername] = useState(start.username);
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<{ title: string; body?: string } | null>(null);
  const save = async () => {
    setBusy(true);
    setErr(null);
    try {
      qc.setQueryData(["registries"], await api.setRegistry(host.trim(), { username: username.trim(), password }));
      toast({ title: `Signed in to ${host.trim()}` });
      onClose();
    } catch (e) {
      setErr(describeError(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Sheet title="Registry login" onClose={onClose} footer={
      <button type="button" className="btn primary" disabled={busy || !host.trim() || !username.trim() || !password} onClick={save}>
        {busy ? <><span className="spinner" /> Signing in…</> : "Check and save"}
      </button>
    }>
      <label className="field"><span>Registry</span>
        <input className="input mono" value={host} onChange={(e) => setHost(e.target.value)} placeholder="ghcr.io" />
        <small>docker.io for Docker Hub, or your own, like registry.example.com:5000.</small></label>
      <label className="field"><span>User name</span>
        <input className="input mono" autoComplete="off" value={username} onChange={(e) => setUsername(e.target.value)} /></label>
      <label className="field"><span>Password or token</span>
        <input className="input mono" type="password" autoComplete="new-password" value={password} onChange={(e) => setPassword(e.target.value)} />
        {host.trim() === "ghcr.io" && <small>For GitHub: a personal access token (classic) with only <span className="mono">read:packages</span>. <a href="https://github.com/settings/tokens/new?scopes=read:packages&description=Passify" target="_blank" rel="noreferrer">Create one</a></small>}</label>
      {err && <div className="error-box"><b>{err.title}</b>{err.body && <div>{err.body}</div>}</div>}
    </Sheet>
  );
}
