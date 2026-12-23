import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type OIDCInfo, type PanelSession } from "../../api";
import { ago as agoTime, describeError, useConfirm, useToast } from "../../ui";
import { ago } from "./github";
import { CopyField } from "./copyField";

// SignInCard connects any OpenID Connect provider as a way to sign in to
// the panel. The API token keeps working, so the panel stays reachable
// when the provider (which Passify may host) is down.
export function SignInCard() {
  const q = useQuery({ queryKey: ["oidc"], queryFn: api.oidc });
  const [editing, setEditing] = useState(false);
  if (!q.data) return q.error ? <div className="error-box">{describeError(q.error).title}</div> : null;
  const d = q.data;
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">{d.configured ? `Sign-in with ${d.name}` : "Sign-in with an identity provider"}</div>
          <div className="muted" style={{ fontSize: 13 }}>
            Any OpenID Connect provider. The API token keeps working when the provider is down.
          </div>
        </div>
        {d.configured && <span className="pill ok">on</span>}
      </div>
      {editing || !d.configured
        ? <OIDCForm info={d} onDone={() => setEditing(false)} canCancel={d.configured} />
        : <OIDCSummary info={d} onEdit={() => setEditing(true)} />}
    </div>
  );
}

function groupNames(gs: string[]) {
  return gs.map((g, i) => <span key={g}>{i ? ", " : ""}<span className="mono">{g}</span></span>);
}

function OIDCSummary({ info, onEdit }: { info: OIDCInfo; onEdit: () => void }) {
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const remove = async () => {
    const ok = await ask({
      title: `Turn off sign-in with ${info.name}?`, confirmLabel: "Turn off", busyLabel: "Turning off", danger: true,
      body: <>The sign-in screen stops offering {info.name}; the API token still works. People signed in through it stay signed in until their session ends or the API token is rotated.</>,
      run: async () => {
        qc.setQueryData(["oidc"], await api.removeOIDC());
        qc.invalidateQueries({ queryKey: ["session"] });
      },
    });
    if (ok) toast({ title: `Sign-in with ${info.name} turned off` });
  };
  const viaProvider = info.signedInAs && !["password", "token"].includes(info.signedInAs);
  return (
    <>
      <dl className="kv">
        <div><dt>Issuer</dt><dd className="mono">{info.issuer}</dd></div>
        <div><dt>Client ID</dt><dd className="mono">{info.clientId}</dd></div>
        <div><dt>Who may sign in</dt>
          <dd>{info.groups.length ? <>Members of {groupNames(info.groups)}</>
            : info.allowAnyone ? <>Anyone {info.name} lets into this app</> : info.readOnlyGroups.length ? <>Nobody with full access</> : <>Nobody: no groups are set</>}</dd></div>
        {info.readOnlyGroups.length > 0 && <div><dt>Read-only</dt><dd>Members of {groupNames(info.readOnlyGroups)}</dd></div>}
        <div><dt>You</dt>
          <dd>{viaProvider ? <>Signed in as <b>{info.signedInAs}</b></> : <>Signed in with the API token · <a href="/api/v1/auth/oidc/start">try {info.name}</a></>}</dd></div>
      </dl>
      {info.warning && <div className="error-box">{info.warning.charAt(0).toUpperCase() + info.warning.slice(1)}.</div>}
      <CopyField label="Redirect URI" value={info.redirectUri} hint={`Registered for this app in ${info.name}.`} />
      <div style={{ display: "flex", gap: 8 }}>
        <button type="button" className="btn" onClick={onEdit}>Edit</button>
        <button type="button" className="btn danger" onClick={remove}>Turn off…</button>
      </div>
    </>
  );
}

function OIDCForm({ info, onDone, canCancel }: { info: OIDCInfo; onDone: () => void; canCancel: boolean }) {
  const qc = useQueryClient();
  const toast = useToast();
  const [name, setName] = useState(info.name ?? "");
  const [issuer, setIssuer] = useState(info.issuer ?? "");
  const [clientId, setClientId] = useState(info.clientId ?? "");
  const [secret, setSecret] = useState("");
  const [groups, setGroups] = useState(info.groups.join(", "));
  const [roGroups, setROGroups] = useState((info.readOnlyGroups ?? []).join(", "));
  const [anyone, setAnyone] = useState(info.allowAnyone);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<{ title: string; body?: string } | null>(null);
  const keepSecret = info.hasSecret && clientId === info.clientId && issuer === info.issuer;
  const groupList = groups.split(",").map((g) => g.trim()).filter(Boolean);
  const roList = roGroups.split(",").map((g) => g.trim()).filter(Boolean);
  const noGroups = groupList.length === 0 && roList.length === 0;
  const ready = issuer.trim() && clientId.trim() && (secret.trim() || keepSecret) && (!noGroups || anyone);

  const save = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!ready || saving) return;
    setSaving(true);
    setError(null);
    try {
      const out = await api.setOIDC({ name, issuer, clientId, clientSecret: secret, groups: groupList, readOnlyGroups: roList, allowAnyone: noGroups && anyone });
      qc.setQueryData(["oidc"], out);
      qc.invalidateQueries({ queryKey: ["session"] });
      toast({ title: `Sign-in with ${out.name} saved`, body: "Sign out to try it; the API token still works." });
      onDone();
    } catch (err) {
      setError(describeError(err));
    } finally {
      setSaving(false);
    }
  };

  return (
    <form onSubmit={save} style={{ display: "flex", flexDirection: "column", gap: 12 }}>
      <CopyField label="Redirect URI" value={info.redirectUri}
        hint="Create a confidential app for Passify in the provider with this redirect URI, and grant it the groups that may sign in." />
      <div className="row">
        <label className="field" style={{ flex: 1 }}><span>Provider name</span>
          <input className="input" value={name} onChange={(e) => setName(e.target.value)} placeholder="e.g. Company SSO" /></label>
        <label className="field" style={{ flex: 2 }}><span>Issuer</span>
          <input className="input mono" value={issuer} onChange={(e) => setIssuer(e.target.value.trim())} placeholder="https://id.example.com" /></label>
      </div>
      <div className="row">
        <label className="field" style={{ flex: 1 }}><span>Client ID</span>
          <input className="input mono" value={clientId} onChange={(e) => setClientId(e.target.value.trim())} /></label>
        <label className="field" style={{ flex: 1 }}><span>Client secret</span>
          <input className="input mono" type="password" autoComplete="off" value={secret} onChange={(e) => setSecret(e.target.value)}
            placeholder={keepSecret ? "unchanged" : ""} /></label>
      </div>
      <label className="field"><span>Groups that may sign in</span>
        <input className="input mono" value={groups} onChange={(e) => setGroups(e.target.value)} placeholder="admin" />
        <small>Comma-separated. Members control this server.</small></label>
      <label className="field"><span>Read-only groups</span>
        <input className="input mono" value={roGroups} onChange={(e) => setROGroups(e.target.value)} placeholder="staff" />
        <small>Members can look at everything (secret values hidden) but change nothing. Someone in both lists gets full access.</small></label>
      {noGroups && (
        <label className="check"><input type="checkbox" checked={anyone} onChange={(e) => setAnyone(e.target.checked)} />
          Let in anyone {name || "the provider"} lets in, without a group</label>
      )}
      {error && <div className="error-box"><b>{error.title}</b>{error.body && <div style={{ marginTop: 4 }}>{error.body}</div>}</div>}
      <div style={{ display: "flex", gap: 8 }}>
        <button type="submit" className="btn primary" disabled={!ready || saving}>
          {saving ? <><span className="spinner" /> Checking {issuer}…</> : "Save"}
        </button>
        {canCancel && <button type="button" className="btn" onClick={onDone} disabled={saving}>Cancel</button>}
      </div>
    </form>
  );
}

// ReadOnlyTokenCard makes a second token that signs in read-only: for a
// teammate who should see but not touch, a status screen, or a CLI or
// agent that only reads.
export function ReadOnlyTokenCard() {
  const q = useQuery({ queryKey: ["viewer-token"], queryFn: api.viewerToken });
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const [shown, setShown] = useState<string | null>(null);
  if (!q.data) return q.error ? <div className="error-box">{describeError(q.error).title}</div> : null;
  const d = q.data;
  const make = async () => {
    const run = async () => {
      const r = await api.createViewerToken();
      setShown(r.token);
      qc.setQueryData(["viewer-token"], { exists: true, createdAt: r.createdAt });
      qc.invalidateQueries({ queryKey: ["sessions"] });
    };
    if (!d.exists) {
      await run().catch((e) => toast({ ...describeError(e), bad: true }));
      return;
    }
    await ask({
      title: "Replace the read-only token?", confirmLabel: "Replace", busyLabel: "Replacing", danger: true,
      body: <>The old token stops working, and everyone signed in with it is signed out.</>, run,
    });
  };
  const remove = async () => {
    const ok = await ask({
      title: "Turn off the read-only token?", confirmLabel: "Turn off", busyLabel: "Turning off", danger: true,
      body: <>It stops working, and everyone signed in with it is signed out.</>,
      run: async () => {
        qc.setQueryData(["viewer-token"], await api.removeViewerToken());
        qc.invalidateQueries({ queryKey: ["sessions"] });
        setShown(null);
      },
    });
    if (ok) toast({ title: "Read-only token turned off" });
  };
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Read-only token</div>
          <div className="muted" style={{ fontSize: 13 }}>
            Signs in to the panel, the CLI or an agent with read-only access: everything is visible except secret values, and nothing can be changed.
          </div>
        </div>
        {d.exists && <span className="pill ok">on</span>}
      </div>
      {shown && <CopyField label="New read-only token" value={shown} hint="Shown once. Paste it on the sign-in screen, or use passify login --token." />}
      {d.exists && !shown && d.createdAt && <div className="muted" style={{ fontSize: 13 }}>Made {agoTime(d.createdAt)}.</div>}
      <div style={{ display: "flex", gap: 8 }}>
        <button type="button" className="btn" onClick={make}>{d.exists ? "Replace…" : "Create a read-only token"}</button>
        {d.exists && <button type="button" className="btn danger" onClick={remove}>Turn off…</button>}
      </div>
    </div>
  );
}

function device(ua: string) {
  const browser = /Edg\//.test(ua) ? "Edge" : /Firefox\//.test(ua) ? "Firefox" : /Chrome\//.test(ua) ? "Chrome" : /Safari\//.test(ua) ? "Safari" : /curl|Go-http/.test(ua) ? "Script" : "Browser";
  const os = /Windows/.test(ua) ? "Windows" : /Mac OS X/.test(ua) ? "macOS" : /Android/.test(ua) ? "Android" : /iPhone|iPad/.test(ua) ? "iOS" : /Linux/.test(ua) ? "Linux" : "";
  return os ? `${browser} on ${os}` : browser;
}

// SessionsCard lists signed-in browsers and signs them out.
export function SessionsCard() {
  const q = useQuery({ queryKey: ["sessions"], queryFn: api.sessions });
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  if (!q.data) return q.error ? <div className="error-box">{describeError(q.error).title}</div> : null;
  const others = q.data.filter((x) => !x.current);
  const revoke = async (x: PanelSession) => {
    await api.revokeSession(x.id).catch((e) => toast({ title: describeError(e).title, bad: true }));
    qc.invalidateQueries({ queryKey: ["sessions"] });
  };
  const everywhere = async (keepCurrent: boolean) => {
    const ok = await ask({
      title: keepCurrent ? "Sign out every other browser?" : "Sign out everywhere?", danger: true,
      confirmLabel: "Sign out", busyLabel: "Signing out",
      body: keepCurrent
        ? <>Every other browser has to sign in again. Agents using the API token are not affected; rotate <span className="mono">data/api-token</span> for that.</>
        : <>Every browser, this one included, has to sign in again. Agents using the API token are not affected.</>,
      run: async () => {
        const r = await api.revokeSessions(keepCurrent);
        toast({ title: `${r.revoked} session${r.revoked === 1 ? "" : "s"} signed out` });
      },
    });
    if (!ok) return;
    if (keepCurrent) qc.invalidateQueries({ queryKey: ["sessions"] });
    else qc.invalidateQueries({ queryKey: ["session"] });
  };
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Signed-in browsers</div>
          <div className="muted" style={{ fontSize: 13 }}>Sessions last 30 days (12 hours when signed in with the identity provider, so its groups are checked again). Sign out one you don't recognise, or all of them.</div>
        </div>
      </div>
      <div className="table-wrap">
        <table className="t">
          <thead><tr><th>Who</th><th>Device</th><th>From</th><th>Last seen</th><th /></tr></thead>
          <tbody>
            {q.data.map((x) => (
              <tr key={x.id}>
                <td>{x.method === "oidc" ? x.who : x.method === "token" ? "API token" : x.method === "viewer-token" ? "Read-only token" : "Password"}
                  {x.role === "viewer" && <> <span className="pill">read-only</span></>}</td>
                <td className="muted" title={x.userAgent}>{device(x.userAgent)}</td>
                <td className="mono muted" style={{ fontSize: 12 }}>{x.ip}</td>
                <td className="muted" title={x.lastSeen}>{x.current ? "this browser" : ago(x.lastSeen)}</td>
                <td style={{ textAlign: "right" }}>{!x.current && <button type="button" className="btn sm" onClick={() => revoke(x)}>Sign out</button>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <div style={{ display: "flex", gap: 8 }}>
        <button type="button" className="btn" disabled={others.length === 0} onClick={() => everywhere(true)}>Sign out other browsers…</button>
        <button type="button" className="btn danger" onClick={() => everywhere(false)}>Sign out everywhere…</button>
      </div>
    </div>
  );
}
