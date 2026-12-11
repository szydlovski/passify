import { useEffect, useRef, useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Alerts, type GitHubInfo, type OIDCInfo, type PanelSession, type ZoneRecord } from "../api";
import { Crumbs, describeError, Dialog, Icon, useConfirm, useToast } from "../ui";
import { useDNS } from "../dns";

export function Settings() {
  const [params, setParams] = useSearchParams();
  const qc = useQueryClient();
  const toast = useToast();
  const gh = useQuery({ queryKey: ["github"], queryFn: api.github });

  // GitHub sends people back here after they install or change the App.
  useEffect(() => {
    if (params.get("installed") || params.get("installation_id")) {
      qc.invalidateQueries({ queryKey: ["github"] });
      qc.invalidateQueries({ queryKey: ["github", "repos"] });
      toast({ title: "GitHub access updated" });
      setParams({}, { replace: true });
    }
  }, [params, qc, setParams, toast]);

  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Settings" }]} /></div>
      <div className="page-head"><h1>Settings</h1></div>
      <div style={{ maxWidth: 760, display: "flex", flexDirection: "column", gap: 16 }}>
        {gh.data && (gh.data.connected ? <Connected info={gh.data} /> : <Connect />)}
        <SignInCard />
        <SessionsCard />
        <AlertsCard />
        <DNSCard />
        <TunnelCard />
        <PanelDomainCard />
        <AddressCard />
        {gh.error && <div className="error-box">{describeError(gh.error).title}</div>}
      </div>
    </>
  );
}

function Connect() {
  const toast = useToast();
  const [name, setName] = useState("Passify");
  const [org, setOrg] = useState("");
  const [publicUrl, setPublicUrl] = useState("");
  const [sending, setSending] = useState(false);
  const local = /^(localhost|127\.|\[::1\])/.test(window.location.hostname);

  const start = async () => {
    if (sending) return;
    setSending(true);
    try {
      const form = await api.githubManifest({ origin: window.location.origin, name, org, publicUrl });
      // GitHub's manifest flow is a form POST from the browser.
      const f = document.createElement("form");
      f.method = "post";
      f.action = form.action;
      const input = document.createElement("input");
      input.type = "hidden";
      input.name = "manifest";
      input.value = form.manifest;
      f.appendChild(input);
      document.body.appendChild(f);
      f.submit();
    } catch (e) {
      toast({ ...describeError(e), bad: true });
      setSending(false);
    }
  };

  return (
    <div className="card card-pad">
      <div className="card-head">
        <div className="card-title">GitHub</div>
        <span className="pill idle">Not connected</span>
      </div>
      <div style={{ fontSize: 14, lineHeight: 1.6, color: "var(--text-2)" }}>
        Connect GitHub to deploy private repositories and pick repositories from a list. Passify creates a
        GitHub App that only you own. You choose which accounts and repositories it can read, and it gets
        read-only access to their code. There are no personal tokens to copy or rotate.
      </div>
      <div className="row">
        <label className="field" style={{ flex: 2 }}>
          <span>App name</span>
          <input className="input" value={name} onChange={(e) => setName(e.target.value)} />
          <small>Names are unique across GitHub. If this one is taken, GitHub asks you to change it.</small>
        </label>
        <label className="field">
          <span>Organization <span className="faint">(optional)</span></span>
          <input className="input" value={org} placeholder="your account" onChange={(e) => setOrg(e.target.value)} />
        </label>
      </div>
      <label className="field">
        <span>Public URL of this Passify <span className="faint">(optional, for deploy on push)</span></span>
        <input className="input mono" value={publicUrl} placeholder="https://passify.example.com" onChange={(e) => setPublicUrl(e.target.value)} />
        <small>
          GitHub sends push events here. {local ? "This Passify runs on your computer, which GitHub can't reach, so leave it empty: you can still deploy private repositories by hand." : "Leave it empty to deploy by hand."}
        </small>
      </label>
      <div>
        <button type="button" className="btn primary" disabled={sending || !name.trim()} onClick={start}>
          {sending ? <><span className="spinner" /> Opening GitHub…</> : <>Create GitHub App <Icon name="external" size={14} /></>}
        </button>
      </div>
      <div className="muted" style={{ fontSize: 12 }}>
        You'll confirm on GitHub, come back here, then pick the repositories it can read.
      </div>
    </div>
  );
}

function Connected({ info }: { info: GitHubInfo }) {
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const none = info.installations.length === 0;

  const disconnect = async () => {
    const ok = await ask({
      title: "Disconnect GitHub?", danger: true, confirmLabel: "Disconnect", busyLabel: "Disconnecting",
      body: <>Passify forgets the App <b>{info.name}</b>. Private repositories stop deploying, and pushes stop triggering deploys, until you connect again.</>,
      run: async () => { await api.githubDisconnect(); await qc.invalidateQueries({ queryKey: ["github"] }); },
    });
    if (ok) toast({ title: "GitHub disconnected", body: "Delete the App on GitHub too if you don't plan to reconnect it." });
  };

  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">GitHub</div>
          <div className="muted" style={{ fontSize: 13 }}>
            <a href={info.htmlUrl} target="_blank" rel="noreferrer">{info.name}</a> · owned by {info.owner}
          </div>
        </div>
        <span className={"pill " + (none ? "warn" : "ok")}>{none ? "Not installed yet" : "Connected"}</span>
      </div>

      {none ? (
        <div className="notice" style={{ margin: 0 }}>
          <div className="notice-title">One more step: choose what it can read</div>
          <div style={{ fontSize: 13 }}>Install the App on your account or an organization and pick the repositories Passify may deploy.</div>
          <div><a className="btn warn sm" href={info.installUrl}>Install on GitHub <Icon name="external" size={13} /></a></div>
        </div>
      ) : (
        <>
          <table className="t">
            <thead><tr><th>Account</th><th>Repositories</th><th /></tr></thead>
            <tbody>
              {info.installations.map((i) => (
                <tr key={i.id}>
                  <td style={{ fontWeight: 600, color: "#fff" }}>{i.account} {i.suspended && <span className="pill bad">Suspended</span>}</td>
                  <td className="muted">{i.allRepos ? "All repositories" : "Selected repositories"}</td>
                  <td style={{ textAlign: "right" }}><a href={i.manageUrl} target="_blank" rel="noreferrer">Change <Icon name="external" size={12} /></a></td>
                </tr>
              ))}
            </tbody>
          </table>
          <div><a className="btn sm" href={info.installUrl}>Add another account <Icon name="external" size={13} /></a></div>
          <RepoCount />
        </>
      )}

      <DeployOnPush info={info} />
      {info.error && <div className="error-box">{info.error}</div>}

      <div style={{ borderTop: "1px solid var(--line)", paddingTop: 14, display: "flex", gap: 10, alignItems: "center", flexWrap: "wrap" }}>
        <button type="button" className="btn sm" onClick={disconnect}>Disconnect GitHub</button>
      </div>
    </div>
  );
}

// Deploy on push: GitHub's API sets the webhook's address and secret, but
// the Active box and the Push event are only on GitHub's pages, so those are
// steps with links, checked against what GitHub reports.
function DeployOnPush({ info }: { info: GitHubInfo }) {
  const qc = useQueryClient();
  const toast = useToast();
  const sys = useQuery({ queryKey: ["system"], queryFn: api.system });
  const [busy, setBusy] = useState<"" | "set" | "check">("");
  const [err, setErr] = useState("");
  const h = info.hook;
  const panel = sys.data?.panelDomain;
  const want = panel ? `https://${panel}/api/v1/hooks/github` : "";
  const delivered = h?.lastDelivery;
  const deliveredOK = !!delivered && delivered.statusCode >= 200 && delivered.statusCode < 300;

  const point = async () => {
    setBusy("set"); setErr("");
    try {
      qc.setQueryData(["github"], await api.githubWebhook());
      toast({ title: "Webhook address set", body: "Finish the two steps on GitHub." });
    } catch (e) { setErr(String((e as Error).message ?? e)); }
    setBusy("");
  };
  const check = async () => {
    setBusy("check"); setErr("");
    try { qc.setQueryData(["github"], await api.githubFresh()); } catch (e) { setErr(String((e as Error).message ?? e)); }
    setBusy("");
  };

  const state = deliveredOK && info.webhooks ? "on" : h?.url ? "setup" : "off";
  return (
    <div className="hook-box">
      <div style={{ display: "flex", alignItems: "center", gap: 10, justifyContent: "space-between" }}>
        <div style={{ fontWeight: 600, color: "#fff" }}>Deploy on push</div>
        <span className={"pill " + (state === "on" ? "ok" : state === "setup" ? "warn" : "")}>
          {state === "on" ? "On" : state === "setup" ? "Finish on GitHub" : "Off"}
        </span>
      </div>
      {!h?.url ? (
        panel ? (
          <>
            <div className="muted" style={{ fontSize: 13 }}>GitHub can send pushes to <code>{want}</code>, through this panel's domain. Services with auto-deploy then deploy on every push to their branch.</div>
            <div><button type="button" className="btn sm primary" disabled={!!busy} onClick={point}>{busy === "set" ? <><span className="spinner" /> Setting…</> : "Send pushes to this Passify"}</button></div>
          </>
        ) : (
          <div className="muted" style={{ fontSize: 13 }}>GitHub needs a public address to send pushes to. Set a <b>Panel domain</b> below, then come back here. Until then, deploy changes by hand.</div>
        )
      ) : (
        <ol className="checklist">
          <li className="done">
            <span>Webhook address: <code>{h.url}</code></span>
            {want && h.url !== want && <button type="button" className="btn sm" disabled={!!busy} onClick={point}>Use {panel}</button>}
          </li>
          <li className={deliveredOK ? "done" : ""}>
            <span>
              {deliveredOK ? <>GitHub delivered a <b>{delivered!.event}</b> event {ago(delivered!.at)}.</>
                : delivered ? <>GitHub's last <b>{delivered.event}</b> delivery failed ({delivered.statusCode || delivered.status}). Check the address, then redeliver it on GitHub.</>
                : <>On the App's page, tick <b>Active</b> under “Webhook” and save. GitHub confirms it with the next delivery.</>}
            </span>
            {!deliveredOK && <a className="btn sm" href={h.settingsUrl} target="_blank" rel="noreferrer">Open <Icon name="external" size={12} /></a>}
          </li>
          <li className={h.push ? "done" : ""}>
            <span>{h.push ? "Subscribed to Push events" : <>Then on <b>Permissions &amp; events</b>, scroll below the permissions to “Subscribe to events”, tick <b>Push</b>, and save. That section only shows once the webhook is Active.</>}</span>
            {!h.push && <a className="btn sm" href={h.eventsUrl} target="_blank" rel="noreferrer">Open <Icon name="external" size={12} /></a>}
          </li>
        </ol>
      )}
      {h?.url && <div><button type="button" className="btn sm" disabled={!!busy} onClick={check}>{busy === "check" ? <><span className="spinner" /> Checking…</> : "Check again"}</button></div>}
      {(err || h?.error) && <div className="error-box">{err || h?.error}</div>}
    </div>
  );
}

function ago(at: string) {
  const s = Math.max(0, (Date.now() - new Date(at).getTime()) / 1000);
  if (s < 90) return "just now";
  if (s < 5400) return `${Math.round(s / 60)} minutes ago`;
  if (s < 129600) return `${Math.round(s / 3600)} hours ago`;
  return `${Math.round(s / 86400)} days ago`;
}

function RepoCount() {
  const repos = useQuery({ queryKey: ["github", "repos"], queryFn: api.githubRepos });
  if (repos.error) return <div className="error-box">{describeError(repos.error).title}</div>;
  if (!repos.data) return <div className="muted" style={{ fontSize: 13 }}><span className="spinner" /> Loading repositories…</div>;
  const priv = repos.data.filter((r) => r.private).length;
  return (
    <div className="muted" style={{ fontSize: 13 }}>
      Passify can read {repos.data.length} repositor{repos.data.length === 1 ? "y" : "ies"} ({priv} private). Pick one under <b>New service</b> in a project.
    </div>
  );
}

// GitHub's state and code are single-use; StrictMode mounts twice.
const handled = new Set<string>();

export function GitHubCallback() {
  const [params] = useSearchParams();
  const nav = useNavigate();
  const qc = useQueryClient();
  const [error, setError] = useState<{ title: string; body?: string } | null>(null);
  const code = params.get("code") ?? "";
  const state = params.get("state") ?? "";
  const started = useRef(false);

  useEffect(() => {
    if (started.current || handled.has(code)) return;
    started.current = true;
    handled.add(code);
    if (!code) {
      setError({ title: "GitHub didn't send a code", body: "Start again from Settings." });
      return;
    }
    api.githubConnect(code, state)
      .then((info) => {
        qc.setQueryData(["github"], info);
        nav("/settings", { replace: true });
      })
      .catch((e) => setError(describeError(e)));
  }, [code, state, nav, qc]);

  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Settings", to: "/settings" }, { label: "GitHub" }]} /></div>
      <div style={{ maxWidth: 560, marginTop: 40 }}>
        {error ? (
          <div className="error-box">
            <b>{error.title}</b>
            {error.body && <div style={{ marginTop: 4 }}>{error.body}</div>}
            <div style={{ marginTop: 10 }}><Link to="/settings">Back to Settings</Link></div>
          </div>
        ) : (
          <div className="muted"><span className="spinner" /> Finishing the GitHub connection…</div>
        )}
      </div>
    </>
  );
}

// ---------- Sign-in ----------

// SignInCard connects an OpenID Connect provider (Pipeville ID) as a way to
// sign in to the panel. The password and API token keep working, so the
// panel stays reachable when the provider (which Passify may host) is down.
function SignInCard() {
  const q = useQuery({ queryKey: ["oidc"], queryFn: api.oidc });
  const [editing, setEditing] = useState(false);
  if (!q.data) return q.error ? <div className="error-box">{describeError(q.error).title}</div> : null;
  const d = q.data;
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Sign-in with {d.configured ? d.name : "Pipeville ID"}</div>
          <div className="muted" style={{ fontSize: 13 }}>
            Sign in to this panel through an OpenID Connect provider. The password and API token keep working, for when the provider is down.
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

function CopyField({ label, value, hint }: { label: string; value: string; hint?: string }) {
  const toast = useToast();
  return (
    <label className="field"><span>{label}</span>
      <div className="row" style={{ gap: 8 }}>
        <input className="input mono" readOnly value={value} style={{ flex: 1 }} onFocus={(e) => e.target.select()} />
        <button type="button" className="btn" style={{ flex: "0 0 auto" }} title="Copy" aria-label={`Copy ${label}`}
          onClick={() => navigator.clipboard.writeText(value).then(() => toast({ title: "Copied", body: value }))}>
          <Icon name="copy" size={14} />
        </button>
      </div>
      {hint && <small>{hint}</small>}
    </label>
  );
}

function OIDCSummary({ info, onEdit }: { info: OIDCInfo; onEdit: () => void }) {
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const remove = async () => {
    const ok = await ask({
      title: `Turn off sign-in with ${info.name}?`, confirmLabel: "Turn off", busyLabel: "Turning off", danger: true,
      body: <>The sign-in screen stops offering {info.name}; the password and API token still work. People signed in through it stay signed in until their session ends or the API token is rotated.</>,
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
          <dd>{info.groups.length ? <>Members of {info.groups.map((g, i) => <span key={g}>{i ? ", " : ""}<span className="mono">{g}</span></span>)}</>
            : info.allowAnyone ? <>Anyone {info.name} lets into this app</> : <>Nobody: no groups are set</>}</dd></div>
        <div><dt>You</dt>
          <dd>{viaProvider ? <>Signed in as <b>{info.signedInAs}</b></> : <>Signed in with the {info.signedInAs ?? "API token"} · <a href="/api/v1/auth/oidc/start">try {info.name}</a></>}</dd></div>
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
  const [name, setName] = useState(info.name ?? "Pipeville ID");
  const [issuer, setIssuer] = useState(info.issuer ?? "https://id.pipeville.dev");
  const [clientId, setClientId] = useState(info.clientId ?? "");
  const [secret, setSecret] = useState("");
  const [groups, setGroups] = useState(info.groups.join(", "));
  const [anyone, setAnyone] = useState(info.allowAnyone);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<{ title: string; body?: string } | null>(null);
  const keepSecret = info.hasSecret && clientId === info.clientId && issuer === info.issuer;
  const groupList = groups.split(",").map((g) => g.trim()).filter(Boolean);
  const ready = issuer.trim() && clientId.trim() && (secret.trim() || keepSecret) && (groupList.length > 0 || anyone);

  const save = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!ready || saving) return;
    setSaving(true);
    setError(null);
    try {
      const out = await api.setOIDC({ name, issuer, clientId, clientSecret: secret, groups: groupList, allowAnyone: groupList.length === 0 && anyone });
      qc.setQueryData(["oidc"], out);
      qc.invalidateQueries({ queryKey: ["session"] });
      toast({ title: `Sign-in with ${out.name} saved`, body: "Sign out to try it; the password and token still work." });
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
          <input className="input" value={name} onChange={(e) => setName(e.target.value)} /></label>
        <label className="field" style={{ flex: 2 }}><span>Issuer</span>
          <input className="input mono" value={issuer} onChange={(e) => setIssuer(e.target.value.trim())} placeholder="https://id.pipeville.dev" /></label>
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
        <small>Comma-separated. Whoever signs in here controls this server, so name the group of people who should.</small></label>
      {groupList.length === 0 && (
        <label className="check"><input type="checkbox" checked={anyone} onChange={(e) => setAnyone(e.target.checked)} />
          Let in anyone {name || "the provider"} lets into this app, without a group</label>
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

// ---------- sessions ----------

function device(ua: string) {
  const browser = /Edg\//.test(ua) ? "Edge" : /Firefox\//.test(ua) ? "Firefox" : /Chrome\//.test(ua) ? "Chrome" : /Safari\//.test(ua) ? "Safari" : /curl|Go-http/.test(ua) ? "Script" : "Browser";
  const os = /Windows/.test(ua) ? "Windows" : /Mac OS X/.test(ua) ? "macOS" : /Android/.test(ua) ? "Android" : /iPhone|iPad/.test(ua) ? "iOS" : /Linux/.test(ua) ? "Linux" : "";
  return os ? `${browser} on ${os}` : browser;
}

// SessionsCard lists signed-in browsers and signs them out.
function SessionsCard() {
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
          <div className="muted" style={{ fontSize: 13 }}>Sessions last 30 days. Sign out one you don't recognise, or all of them.</div>
        </div>
      </div>
      <div className="table-wrap">
        <table className="t">
          <thead><tr><th>Who</th><th>Device</th><th>From</th><th>Last seen</th><th /></tr></thead>
          <tbody>
            {q.data.map((x) => (
              <tr key={x.id}>
                <td>{x.method === "oidc" ? x.who : x.method === "token" ? "API token" : "Password"}</td>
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

// ---------- alerts ----------

function AlertsCard() {
  const q = useQuery({ queryKey: ["alerts"], queryFn: api.alerts });
  if (!q.data) return q.error ? <div className="error-box">{describeError(q.error).title}</div> : null;
  return <AlertsForm a={q.data} />;
}

function AlertsForm({ a }: { a: Alerts }) {
  const qc = useQueryClient();
  const toast = useToast();
  const [ntfyUrl, setNtfyUrl] = useState(a.ntfyUrl);
  const [ntfyToken, setNtfyToken] = useState("");
  const [webhookUrl, setWebhookUrl] = useState(a.webhookUrl);
  const [failed, setFailed] = useState(a.failedOperations);
  const [disk, setDisk] = useState(a.diskFreePercent);
  const [busy, setBusy] = useState<"" | "save" | "test">("");
  const [err, setErr] = useState<{ title: string; body?: string } | null>(null);
  const dirty = ntfyUrl !== a.ntfyUrl || !!ntfyToken || webhookUrl !== a.webhookUrl || failed !== a.failedOperations || disk !== a.diskFreePercent;
  const save = async () => {
    setBusy("save");
    setErr(null);
    try {
      qc.setQueryData(["alerts"], await api.setAlerts({ ntfyUrl, ntfyToken, webhookUrl, failedOperations: failed, diskFreePercent: disk }));
      setNtfyToken("");
      toast({ title: "Alert settings saved" });
    } catch (e) {
      setErr(describeError(e));
    } finally {
      setBusy("");
    }
  };
  const test = async () => {
    setBusy("test");
    setErr(null);
    try {
      await api.testAlert();
      toast({ title: "Test alert sent" });
    } catch (e) {
      setErr(describeError(e));
    } finally {
      setBusy("");
      qc.invalidateQueries({ queryKey: ["alerts"] });
    }
  };
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Alerts</div>
          <div className="muted" style={{ fontSize: 13 }}>Hear about failed deploys, failed backups and a filling disk, instead of finding out later.</div>
        </div>
        <span className={"pill " + (a.configured ? "ok" : "warn")}>{a.configured ? "on" : "not set"}</span>
      </div>
      <div className="row">
        <label className="field" style={{ flex: 2 }}><span>ntfy topic URL</span>
          <input className="input mono" value={ntfyUrl} onChange={(e) => setNtfyUrl(e.target.value.trim())} placeholder="https://ntfy.example.com/passify" /></label>
        <label className="field" style={{ flex: 1 }}><span>ntfy access token <span className="faint">(optional)</span></span>
          <input className="input mono" type="password" autoComplete="off" value={ntfyToken} onChange={(e) => setNtfyToken(e.target.value.trim())}
            placeholder={a.hasNtfyToken ? "unchanged" : "tk_…"} /></label>
      </div>
      <label className="field"><span>Webhook URL <span className="faint">(optional)</span></span>
        <input className="input mono" value={webhookUrl} onChange={(e) => setWebhookUrl(e.target.value.trim())} placeholder="https://hooks.example.com/…" />
        <small>Gets a JSON POST with title, message, severity and kind (and "text", for Slack-style receivers).</small></label>
      <div className="row" style={{ alignItems: "flex-end" }}>
        <label className="check" style={{ height: 38 }}><input type="checkbox" checked={failed} onChange={(e) => setFailed(e.target.checked)} /> Failed deploys, rollbacks and restarts</label>
        <label className="field" style={{ width: 210 }}><span>Disk alert below (% free, 0 = off)</span>
          <input className="input" type="number" min={0} max={90} value={disk} onChange={(e) => setDisk(+e.target.value)} /></label>
      </div>
      {err && <div className="error-box"><b>{err.title}</b>{err.body && <div>{err.body}</div>}</div>}
      <div style={{ display: "flex", gap: 8 }}>
        <button type="button" className="btn primary" disabled={!dirty || !!busy} onClick={save}>{busy === "save" ? "Saving…" : "Save"}</button>
        <button type="button" className="btn" disabled={dirty || !a.configured || !!busy} onClick={test} title={dirty ? "Save first" : ""}>
          {busy === "test" ? <><span className="spinner" /> Sending…</> : "Send a test"}
        </button>
      </div>
      {a.recent.length > 0 && (
        <div style={{ fontSize: 12 }} className="muted">
          Latest: {a.recent.slice(0, 3).map((x, i) => (
            <span key={i}>{i ? " · " : ""}<span title={x.message}>{x.title}</span> ({ago(x.at)}){x.error && <span className="bad-text"> not delivered</span>}</span>
          ))}
        </div>
      )}
    </div>
  );
}

// ---------- DNS ----------

// PanelDomainCard gives the panel a domain of its own, routed by the proxy
// like any service's (so DNS and the tunnel follow it).
function PanelDomainCard() {
  const sys = useQuery({ queryKey: ["system"], queryFn: api.system });
  const dns = useDNS().data;
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const [host, setHost] = useState<string | null>(null);
  if (!sys.data) return null;
  const cur = sys.data.panelDomain ?? "";
  const val = host ?? cur;
  const st = dns?.hosts.find((h) => h.host === cur);
  const save = async (next: string) => {
    const ok = await ask({
      title: next ? `Serve the panel at ${next}?` : "Remove the panel's domain?",
      confirmLabel: next ? "Save" : "Remove", busyLabel: "Saving", danger: !next,
      body: next
        ? <>The proxy routes <span className="mono">{next}</span> to this panel, and its DNS record (or tunnel route) is made like a service's.
          Anyone who reaches it still has to sign in, so set <span className="mono">PASSIFY_PASSWORD</span> or keep the API token safe.</>
        : <>The panel stays reachable at its own address ({location.host}); the record for {cur} is removed.</>,
      run: async () => {
        qc.setQueryData(["system"], await api.setPanelDomain(next));
        qc.invalidateQueries({ queryKey: ["dns"] });
        qc.invalidateQueries({ queryKey: ["routes"] });
      },
    });
    if (ok) { setHost(null); toast({ title: next ? "Panel domain saved" : "Panel domain removed" }); }
  };
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Panel domain</div>
          <div className="muted" style={{ fontSize: 13 }}>Reach this panel at a domain of its own, through the proxy (and the tunnel, when it's on). Also gives GitHub a public address for push webhooks.</div>
        </div>
        {cur && <span className={"pill " + (st?.state === "ok" ? "ok" : "warn")}>{st?.state === "ok" ? (st.tunnel ? "via tunnel" : "DNS ok") : st?.state ?? "pending"}</span>}
      </div>
      {sys.data.panelDomainBlocked ? <div className="error-box">{sys.data.panelDomainBlocked}</div> : (
        <div className="row" style={{ alignItems: "flex-end" }}>
          <label className="field" style={{ flex: 1 }}><span>Domain</span>
            <input className="input mono" value={val} placeholder="passify.example.com" onChange={(e) => setHost(e.target.value.trim().toLowerCase())} /></label>
          <button type="button" className="btn primary" disabled={!val || val === cur} onClick={() => save(val)}>Save</button>
          {cur && <button type="button" className="btn" onClick={() => save("")}>Remove…</button>}
        </div>
      )}
      {cur && <div className="muted" style={{ fontSize: 12 }}>
        Open <a href={`https://${cur}`} target="_blank" rel="noreferrer">https://{cur}</a>{st && st.state !== "ok" ? ` · ${st.message}` : ""}
      </div>}
    </div>
  );
}

function AddressCard() {
  const dns = useDNS().data;
  const qc = useQueryClient();
  const toast = useToast();
  const [ipv4, setIpv4] = useState<string | null>(null);
  const [ipv6, setIpv6] = useState<string | null>(null);
  const [busy, setBusy] = useState<"" | "save" | "detect">("");
  if (!dns) return null;
  const v4 = ipv4 ?? dns.address.ipv4;
  const v6 = ipv6 ?? dns.address.ipv6;
  const dirty = v4 !== dns.address.ipv4 || v6 !== dns.address.ipv6;

  const save = async () => {
    setBusy("save");
    try {
      qc.setQueryData(["dns"], await api.setDNSAddress(v4, v6));
      setIpv4(null);
      setIpv6(null);
      toast({ title: "Address saved", body: "Managed DNS records now point here." });
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    }
    setBusy("");
  };
  const detect = async () => {
    setBusy("detect");
    try {
      setIpv4((await api.detectDNSAddress()).ipv4);
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    }
    setBusy("");
  };

  return (
    <div className="card card-pad">
      <div className="card-head">
        <div className="card-title">This server's public address</div>
        {!dns.address.ipv4 && !dns.address.ipv6 && <span className="pill warn">Not set</span>}
      </div>
      <div className="muted" style={{ fontSize: 13 }}>Managed DNS records point at these addresses.</div>
      <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
        <label className="field" style={{ flex: "2 1 180px" }}>
          <span>IPv4</span>
          <input className="input mono" value={v4} placeholder="203.0.113.10" onChange={(e) => setIpv4(e.target.value)} />
        </label>
        <label className="field" style={{ flex: "3 1 220px" }}>
          <span>IPv6 <span className="faint">(optional)</span></span>
          <input className="input mono" value={v6} placeholder="2001:db8::10" onChange={(e) => setIpv6(e.target.value)} />
        </label>
        <button type="button" className="btn" style={{ flex: "0 0 auto" }} disabled={!!busy} onClick={detect}>
          {busy === "detect" ? <><span className="spinner" /> Detecting…</> : "Detect"}
        </button>
        <button type="button" className="btn primary" style={{ flex: "0 0 auto" }} disabled={!dirty || !!busy} onClick={save}>
          {busy === "save" ? <><span className="spinner" /> Saving…</> : "Save"}
        </button>
      </div>
      {/^(localhost|127\.)/.test(window.location.hostname) && (
        <div className="muted" style={{ fontSize: 12 }}>
          This Passify runs on your computer. An address set here makes real domains point at it, which only helps if the internet can reach this machine.
        </div>
      )}
    </div>
  );
}

function DNSCard() {
  const dns = useDNS();
  const qc = useQueryClient();
  const toast = useToast();
  const [adding, setAdding] = useState(false);
  const [name, setName] = useState("");
  const [token, setToken] = useState("");
  const [busy, setBusy] = useState(false);
  const ask = useConfirm();
  const [opened, setOpened] = useState(false);
  const [zone, setZone] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  if (!dns.data) return null;

  const add = async (value = token) => {
    if (busy || !value.trim()) return;
    setBusy(true);
    setError(null);
    try {
      qc.setQueryData(["dns"], await api.addDNSConnection("cloudflare", name, value.trim()));
      setAdding(false);
      setName("");
      setToken("");
      toast({ title: "Cloudflare connected" });
    } catch (e) {
      const d = describeError(e);
      setError(d.title + (d.body ? ` ${d.body}` : ""));
    }
    setBusy(false);
  };
  const remove = async (c: { id: string; name: string; zones: string[] }) => {
    const ok = await ask({
      title: `Remove ${c.name}?`, danger: true, confirmLabel: "Remove", busyLabel: "Removing",
      body: <>Passify stops managing DNS in {c.zones.length === 1 ? <span className="mono">{c.zones[0]}</span> : `${c.zones.length} zones`}. Records it already made stay in Cloudflare and keep working; delete them there if you no longer need them.</>,
      run: async () => qc.setQueryData(["dns"], await api.removeDNSConnection(c.id)),
    });
    if (ok) toast({ title: "Connection removed" });
  };

  return (
    <div className="card card-pad">
      <div className="card-head">
        <div className="card-title">DNS providers</div>
        {!adding && <button type="button" className="btn sm" onClick={() => setAdding(true)}>Add Cloudflare</button>}
      </div>
      <div style={{ fontSize: 14, lineHeight: 1.6, color: "var(--text-2)" }}>
        When a deployed service has a domain in a connected zone, Passify creates its record and keeps it pointing here.
        Passify only changes records it made. Existing records stay untouched until you choose to take one over.
      </div>

      {dns.data.connections.map((c) => (
        <div key={c.id} className="op-row" style={{ gap: 8 }}>
          <div className="top">
            <span style={{ fontWeight: 600 }}>{c.name} <span className="muted" style={{ fontWeight: 400 }}>· Cloudflare</span></span>
            <button type="button" className="btn sm" onClick={() => remove(c)}>Remove…</button>
          </div>
          <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
            {c.zones.map((z) => (
              <button key={z} type="button" className="zone-chip mono" title={`Every record in ${z}`} onClick={() => setZone(z)}>{z} <span className="faint">records</span></button>
            ))}
          </div>
          {c.error && <div className="error-box">{c.error}</div>}
        </div>
      ))}

      {adding && (
        <div className="op-row cf-wizard" style={{ gap: 14 }}>
          <div className="cf-step">
            <span className="cf-num">1</span>
            <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
              <div style={{ fontSize: 13, lineHeight: 1.55 }}>
                Create a token on Cloudflare. The link opens Cloudflare's own form with the name and permissions
                (<span className="mono">Zone · Read</span>, <span className="mono">DNS · Edit</span>, and <span className="mono">Cloudflare Tunnel · Edit</span> for the tunnel) already filled in.
                Pick which zones it covers, then <b>Create Token</b>. If the tunnel permission is missing from the form, add it under Account.
              </div>
              <div><a className="btn sm primary" href={cloudflareTokenURL()} target="_blank" rel="noreferrer" onClick={() => setOpened(true)}>
                Create token on Cloudflare <Icon name="external" size={13} /></a></div>
            </div>
          </div>
          <div className="cf-step">
            <span className="cf-num">2</span>
            <div style={{ display: "flex", flexDirection: "column", gap: 8, flex: 1 }}>
              <div style={{ fontSize: 13 }}>Copy the token Cloudflare shows and paste it here. Passify connects right away.</div>
              <input className="input mono" type="password" autoComplete="off" value={token} autoFocus={opened}
                placeholder="Paste the token" aria-label="Cloudflare API token" disabled={busy}
                onChange={(e) => setToken(e.target.value)}
                onPaste={(e) => { const t = e.clipboardData.getData("text").trim(); if (t) { e.preventDefault(); setToken(t); add(t); } }} />
              <label className="field">
                <span>Name <span className="faint">(optional)</span></span>
                <input className="input" value={name} placeholder="Named after its zones" onChange={(e) => setName(e.target.value)} />
              </label>
            </div>
          </div>
          {error && <div className="error-box">{error}</div>}
          <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
            <button type="button" className="btn" disabled={busy} onClick={() => { setAdding(false); setError(null); setToken(""); }}>Cancel</button>
            <button type="button" className="btn primary" disabled={!token.trim() || busy} onClick={() => add()}>
              {busy ? <><span className="spinner" /> Checking with Cloudflare…</> : "Connect"}
            </button>
            <span className="muted" style={{ fontSize: 12 }}>Checked against Cloudflare, then stored encrypted. Add one connection per account.</span>
          </div>
        </div>
      )}
      {zone && <ZoneRecordsDialog zone={zone} onClose={() => setZone(null)} />}
    </div>
  );
}

// ZoneRecordsDialog lists every record of a zone, so nothing Passify did
// (or didn't do) is hidden, and lets you delete records you don't need.
function ZoneRecordsDialog({ zone, onClose }: { zone: string; onClose: () => void }) {
  const q = useQuery({ queryKey: ["zone", zone], queryFn: () => api.zoneRecords(zone) });
  const services = useQuery({ queryKey: ["services"], queryFn: api.services }).data ?? [];
  const ask = useConfirm();
  const toast = useToast();
  const qc = useQueryClient();
  const [filter, setFilter] = useState("");
  const byId = new Map(services.map((s) => [s.id, s]));
  const rows = (q.data ?? []).filter((r) => !filter || (r.name + r.type + r.content).toLowerCase().includes(filter.toLowerCase()));
  const del = async (r: ZoneRecord) => {
    const ok = await ask({
      title: `Delete ${r.type} ${r.name}?`, danger: true, confirmLabel: "Delete record", busyLabel: "Deleting",
      body: <>Removes <span className="mono">{r.type} {r.name} → {r.content}</span> from Cloudflare. Anything using this name stops resolving.
        {r.managed && " Passify made this record: it comes back on the next DNS check while a service still uses the name."}</>,
      run: async () => { await api.deleteZoneRecord(zone, r.id); await qc.invalidateQueries({ queryKey: ["zone", zone] }); },
    });
    if (ok) toast({ title: "Record deleted", body: `${r.type} ${r.name}` });
  };
  return (
    <Dialog title={`Records in ${zone}`} onClose={onClose} footer={<button type="button" className="btn" onClick={onClose}>Close</button>}>
      <input className="input" placeholder="Filter" value={filter} onChange={(e) => setFilter(e.target.value)} aria-label="Filter records" />
      {q.error && <div className="error-box">{describeError(q.error).title}</div>}
      {!q.data && !q.error && <div className="muted"><span className="spinner" /> Loading…</div>}
      {q.data && (
        <div className="table-wrap" style={{ maxHeight: 440, overflow: "auto" }}>
          <table className="t">
            <thead><tr><th>Name</th><th>Type</th><th>Points at</th><th>Owner</th><th /></tr></thead>
            <tbody>
              {rows.map((r) => {
                const svc = r.service ? byId.get(r.service) : undefined;
                return (
                  <tr key={r.id}>
                    <td className="mono" style={{ fontSize: 12 }}>{r.name}</td>
                    <td className="mono" style={{ fontSize: 12 }}>{r.type}{r.proxied && <span title="Proxied by Cloudflare"> <Icon name="cloud" size={12} /></span>}</td>
                    <td className="mono muted" style={{ fontSize: 12, maxWidth: 220, overflowWrap: "anywhere" }}>{r.content}</td>
                    <td style={{ fontSize: 12 }}>{r.managed ? <span className="pill ok">Passify{svc ? ` · ${svc.name}` : ""}</span> : <span className="muted">not Passify</span>}</td>
                    <td style={{ textAlign: "right" }}><button type="button" className="icon-btn" title="Delete" aria-label={`Delete ${r.name}`} onClick={() => del(r)}><Icon name="trash" size={14} /></button></td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </Dialog>
  );
}

// TunnelCard runs this server behind a Cloudflare Tunnel: no open ports,
// and Cloudflare serves HTTPS for every domain in that account.
function TunnelCard() {
  const dns = useDNS();
  const t = useQuery({ queryKey: ["tunnel"], queryFn: api.tunnel, refetchInterval: 15_000 });
  const ask = useConfirm();
  const toast = useToast();
  const qc = useQueryClient();
  const [conn, setConn] = useState("");
  const cf = (dns.data?.connections ?? []).filter((c) => c.provider === "cloudflare");
  if (!t.data || !cf.length) return null;
  const v = t.data;
  const refresh = (x: unknown) => { qc.setQueryData(["tunnel"], x); qc.invalidateQueries({ queryKey: ["dns"] }); qc.invalidateQueries({ queryKey: ["routes"] }); };

  const enable = async () => {
    const c = cf.find((x) => x.id === (conn || cf[0].id))!;
    const ok = await ask({
      title: "Turn on the Cloudflare Tunnel?", confirmLabel: "Create tunnel", busyLabel: "Creating",
      body: <>Passify creates a tunnel in the account of <b>{c.name}</b> and runs <span className="mono">cloudflared</span> next to the proxy.
        Every routed domain in {c.zones.join(", ")} becomes a proxied CNAME to the tunnel, and Cloudflare serves HTTPS. No ports need to be open.</>,
      run: async () => refresh(await api.enableTunnel(c.id)),
    });
    if (ok) toast({ title: "Tunnel created" });
  };
  const disable = async () => {
    const ok = await ask({
      title: "Turn off the tunnel?", danger: true, confirmLabel: "Delete tunnel", busyLabel: "Deleting",
      body: <>Stops <span className="mono">cloudflared</span> and deletes the tunnel in Cloudflare. Its {v.hosts.length} domain(s) go back to A records,
        which only works if this server's public IP is set below and reachable.</>,
      run: async () => refresh(await api.disableTunnel()),
    });
    if (ok) toast({ title: "Tunnel deleted" });
  };

  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Cloudflare Tunnel</div>
          <div className="muted" style={{ fontSize: 13 }}>Reach this server through Cloudflare without opening ports. Cloudflare serves HTTPS for tunnelled domains.</div>
        </div>
        {v.enabled && <span className={"pill " + (v.status === "healthy" ? "ok" : "warn")}>{v.status ?? "unknown"}</span>}
      </div>
      {v.enabled ? (
        <>
          <div className="kv2">
            <span>Tunnel</span><span><span className="mono">{v.name}</span> <span className="muted">in {v.connection}'s account</span></span>
            <span>Points at</span><span className="mono">{v.origin}</span>
            <span>Records</span><span className="mono">CNAME → {v.cname}</span>
            <span>Edge</span><span>{v.connections.length ? v.connections.map((c) => <span key={c.colo + c.openedAt} className="chip mono">{c.colo}</span>) : <span className="muted">no connections yet</span>}</span>
            <span>Domains</span><span>{v.hosts.length ? v.hosts.map((h) => <span key={h} className="chip mono">{h}</span>) : <span className="muted">none routed yet</span>}</span>
          </div>
          {v.error && <div className="error-box">{v.error}</div>}
          <div style={{ display: "flex", gap: 8 }}>
            <button type="button" className="btn sm" onClick={async () => { try { refresh(await api.restartTunnelAgent()); toast({ title: "cloudflared checked" }); } catch (e) { toast({ ...describeError(e), bad: true }); } }}>Restart agent</button>
            <button type="button" className="btn sm" onClick={disable}>Turn off…</button>
          </div>
        </>
      ) : (
        <div className="row" style={{ alignItems: "flex-end" }}>
          {cf.length > 1 && (
            <label className="field"><span>Cloudflare account</span>
              <select className="input" value={conn || cf[0].id} onChange={(e) => setConn(e.target.value)}>
                {cf.map((c) => <option key={c.id} value={c.id}>{c.name}</option>)}
              </select></label>
          )}
          <button type="button" className="btn primary" onClick={enable}>Turn on…</button>
        </div>
      )}
    </div>
  );
}

// cloudflareTokenURL opens Cloudflare's token form pre-filled with what
// Passify needs. Cloudflare has no public OAuth for outside apps, so the
// token itself still has to be copied back once.
function cloudflareTokenURL() {
  const perms = [{ key: "zone", type: "read" }, { key: "dns", type: "edit" }, { key: "argotunnel", type: "edit" }];
  const q = new URLSearchParams({ permissionGroupKeys: JSON.stringify(perms), accountId: "*", zoneId: "all", name: `Passify (${location.hostname})` });
  return `https://dash.cloudflare.com/profile/api-tokens?${q}`;
}
