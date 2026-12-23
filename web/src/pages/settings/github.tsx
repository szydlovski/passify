import { useEffect, useRef, useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type GitHubInfo } from "../../api";
import { Crumbs, describeError, Icon, useConfirm, useToast } from "../../ui";

export function Connect() {
  const toast = useToast();
  const [name, setName] = useState("Passify");
  const [org, setOrg] = useState("");
  const [publicUrl, setPublicUrl] = useState("");
  const [shared, setShared] = useState(false);
  const [sending, setSending] = useState(false);
  const local = /^(localhost|127\.|\[::1\])/.test(window.location.hostname);

  const start = async () => {
    if (sending) return;
    setSending(true);
    try {
      const form = await api.githubManifest({ origin: window.location.origin, name, org, publicUrl, shared });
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
        GitHub App that you own. You choose which repositories it can read, and it gets read-only access to
        their code. There are no personal tokens to copy or rotate.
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
      <label className="check"><input type="checkbox" checked={shared} onChange={(e) => setShared(e.target.checked)} />
        Also install it on other accounts, such as an organization you belong to</label>
      <small className="muted" style={{ fontSize: 12, marginTop: -8 }}>
        Without this, GitHub lets only {org.trim() || "your account"} install the App, so other accounts' private
        repositories stay out of reach. GitHub lists such an App as public, but it still reads only the
        repositories each install grants.
      </small>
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

export function Connected({ info }: { info: GitHubInfo }) {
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
                  <td style={{ fontWeight: 600, color: "var(--text-strong)" }}>{i.account} {i.suspended && <span className="pill bad">Suspended</span>}</td>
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
        <div style={{ fontWeight: 600, color: "var(--text-strong)" }}>Deploy on push</div>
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

export function ago(at: string) {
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
        nav("/settings/integrations", { replace: true });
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
            <div style={{ marginTop: 10 }}><Link to="/settings/integrations">Back to Settings</Link></div>
          </div>
        ) : (
          <div className="muted"><span className="spinner" /> Finishing the GitHub connection…</div>
        )}
      </div>
    </>
  );
}
