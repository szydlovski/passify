import { useState, type ReactNode } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "./api";
import { ago, describeError, Sheet, useConfirm, useToast } from "./ui";

type Copy = (p: { label: string; value: string; hint?: string }) => ReactNode;

// DeployTokensCard: tokens for CI that can deploy chosen services and
// nothing else.
export function DeployTokensCard({ CopyField }: { CopyField: Copy }) {
  const q = useQuery({ queryKey: ["deploy-tokens"], queryFn: api.deployTokens });
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const [open, setOpen] = useState(false);
  if (!q.data) return q.error ? <div className="error-box">{describeError(q.error).title}</div> : null;
  const remove = async (id: string, name: string) => {
    const ok = await ask({
      title: `Remove ${name}?`, confirmLabel: "Remove", busyLabel: "Removing", danger: true,
      body: <>Deploys that use it fail from now on.</>,
      run: async () => { await api.removeDeployToken(id); await qc.invalidateQueries({ queryKey: ["deploy-tokens"] }); },
    });
    if (ok) toast({ title: `${name} removed` });
  };
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Deploy tokens</div>
          <div className="muted" style={{ fontSize: 13 }}>For GitHub Actions and other CI: each can deploy the services you pick and follow those deploys, nothing else.</div>
        </div>
        <button type="button" className="btn sm" onClick={() => setOpen(true)}>New token</button>
      </div>
      {q.data.map((t) => (
        <div className="op-row" key={t.id}>
          <div className="top">
            <span style={{ fontWeight: 600 }}>{t.name}</span>
            <span className="muted" style={{ fontSize: 13, flex: 1 }}>{t.names.join(", ") || "its services were deleted"} · {t.lastUsed ? `used ${ago(t.lastUsed)}` : "never used"}</span>
            <button type="button" className="btn sm danger" onClick={() => remove(t.id, t.name)}>Remove…</button>
          </div>
        </div>
      ))}
      {open && <NewTokenSheet CopyField={CopyField} onClose={() => setOpen(false)} />}
    </div>
  );
}

function NewTokenSheet({ CopyField, onClose }: { CopyField: Copy; onClose: () => void }) {
  const qc = useQueryClient();
  const services = useQuery({ queryKey: ["services"], queryFn: api.services });
  const [name, setName] = useState("GitHub Actions");
  const [find, setFind] = useState("");
  const [picked, setPicked] = useState<string[]>([]);
  const [token, setToken] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<{ title: string; body?: string } | null>(null);
  const names = (services.data ?? []).map((s) => `${s.project}.${s.environment}.${s.name}`).sort();
  const shown = names.filter((n) => n.toLowerCase().includes(find.trim().toLowerCase()));
  const create = async () => {
    setBusy(true);
    setErr(null);
    try {
      const r = await api.createDeployToken({ name: name.trim(), services: picked });
      setToken(r.token);
      await qc.invalidateQueries({ queryKey: ["deploy-tokens"] });
    } catch (e) {
      setErr(describeError(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Sheet title="New deploy token" onClose={onClose} footer={token
      ? <button type="button" className="btn primary" onClick={onClose}>Done</button>
      : <button type="button" className="btn primary" disabled={busy || !name.trim() || picked.length === 0} onClick={create}>{busy ? <><span className="spinner" /> Creating…</> : "Create token"}</button>}>
      {token ? <>
        <CopyField label="Deploy token" value={token} hint="Shown once. Save it as the secret PASSIFY_TOKEN in the repository that deploys." />
        <CopyField label="Address" value={window.location.origin} hint="Set it as PASSIFY_SERVER." />
        <CopyField label="Deploy a service" value={`passify deploy ${picked[0]}`} hint="For an image service, add --image <image:tag> to deploy the tag CI just pushed. It exits with an error when the deploy fails." />
      </> : <>
        <label className="field"><span>Name</span>
          <input className="input" value={name} maxLength={60} onChange={(e) => setName(e.target.value)} /></label>
        <div className="field"><span>May deploy{picked.length > 0 && ` (${picked.length})`}</span>
          <input className="input" type="search" aria-label="Find a service" placeholder="Find a service" value={find} onChange={(e) => setFind(e.target.value)} />
          <div style={{ maxHeight: 260, overflowY: "auto", marginTop: 8 }}>
            {shown.map((n) => (
              <label key={n} style={{ display: "flex", gap: 8, alignItems: "center", padding: "6px 2px" }}>
                <input type="checkbox" checked={picked.includes(n)} onChange={(e) => setPicked(e.target.checked ? [...picked, n] : picked.filter((x) => x !== n))} />
                <span className="mono" style={{ fontSize: 13 }}>{n}</span>
              </label>
            ))}
            {services.data && shown.length === 0 && <div className="muted" style={{ fontSize: 13 }}>{names.length ? "No service matches." : "No services yet."}</div>}
          </div>
        </div>
        {err && <div className="error-box"><b>{err.title}</b>{err.body && <div>{err.body}</div>}</div>}
      </>}
    </Sheet>
  );
}
