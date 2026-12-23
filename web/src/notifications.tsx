import { useEffect, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type AlertChannel, type AlertResult, type Alerts, type AlertsInput, type AlertTest, type EmailSettings, type PushDevice } from "./api";
import { ChatFields, type Chat } from "./chatChannels";
import { ago, describeError, Icon, useConfirm, useToast } from "./ui";
import { Waiting } from "./loading";

// Notifications: this panel is a PWA, and each browser that turns them on
// gets alerts as Web Push notifications (phones too, once Passify is added
// to the home screen). Email (SMTP or Resend) and a webhook are the others.

type PushState =
  | { kind: "loading" }
  | { kind: "insecure" }
  | { kind: "ios-install" }
  | { kind: "unsupported" }
  | { kind: "denied" }
  | { kind: "off" }
  | { kind: "on"; endpointHash: string };

const isIOS = () => /iPhone|iPad|iPod/.test(navigator.userAgent) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
const standalone = () => window.matchMedia("(display-mode: standalone)").matches || (navigator as { standalone?: boolean }).standalone === true;

function keyBytes(b64: string): Uint8Array<ArrayBuffer> {
  const s = atob(b64.replace(/-/g, "+").replace(/_/g, "/") + "=".repeat((4 - (b64.length % 4)) % 4));
  const out = new Uint8Array(new ArrayBuffer(s.length));
  for (let i = 0; i < s.length; i++) out[i] = s.charCodeAt(i);
  return out;
}

async function endpointHash(endpoint: string): Promise<string> {
  const d = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(endpoint));
  return Array.from(new Uint8Array(d), (b) => b.toString(16).padStart(2, "0")).join("").slice(0, 16);
}

async function currentPush(): Promise<PushState> {
  if (!window.isSecureContext) return { kind: "insecure" };
  if (!("serviceWorker" in navigator) || !("PushManager" in window) || !("Notification" in window)) {
    return isIOS() && !standalone() ? { kind: "ios-install" } : { kind: "unsupported" };
  }
  if (Notification.permission === "denied") return { kind: "denied" };
  const reg = await navigator.serviceWorker.getRegistration("/");
  const sub = await reg?.pushManager.getSubscription();
  return sub ? { kind: "on", endpointHash: await endpointHash(sub.endpoint) } : { kind: "off" };
}

export function NotificationsSection() {
  const q = useQuery({ queryKey: ["alerts"], queryFn: api.alerts });
  if (!q.data) return <Waiting q={q} what="the alert settings" />;
  return (
    <>
      <DevicesCard a={q.data} />
      <ChannelsCard a={q.data} />
    </>
  );
}

function Results({ r }: { r: AlertTest | null }) {
  if (!r) return null;
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 4, fontSize: 13 }}>
      {r.results.map((x, i) => <ResultLine key={i} x={x} />)}
    </div>
  );
}

const channelName = { push: "Notification", email: "Email", webhook: "Webhook", discord: "Discord", telegram: "Telegram" } as const;

function ResultLine({ x }: { x: AlertResult }) {
  return (
    <div style={{ display: "flex", gap: 8, alignItems: "baseline" }}>
      <span className={"pill " + (x.ok ? "ok" : "bad")}>{x.ok ? "sent" : "failed"}</span>
      <span>{channelName[x.channel]} · {x.target || "—"}</span>
      {x.error && <span className="bad-text" style={{ fontSize: 12 }}>{x.error}</span>}
    </div>
  );
}

function DevicesCard({ a }: { a: Alerts }) {
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const [state, setState] = useState<PushState>({ kind: "loading" });
  const [busy, setBusy] = useState<"" | "on" | "off" | "test" | string>("");
  const [err, setErr] = useState<{ title: string; body?: string } | null>(null);
  const [result, setResult] = useState<AlertTest | null>(null);
  useEffect(() => { currentPush().then(setState, () => setState({ kind: "unsupported" })); }, [a.devices.length]);
  const here = state.kind === "on" ? a.devices.find((d) => d.endpointHash === state.endpointHash) : undefined;

  const elsewhere = !!(a.email || a.webhookUrl || a.discordUrl || a.telegram);

  const turnOn = async () => {
    setBusy("on");
    setErr(null);
    try {
      if ((await Notification.requestPermission()) !== "granted") {
        setState({ kind: "denied" });
        return;
      }
      const reg = await navigator.serviceWorker.register("/sw.js");
      await navigator.serviceWorker.ready;
      const key = keyBytes(a.pushPublicKey);
      let sub = await reg.pushManager.getSubscription();
      // A subscription made for another server key (a restored server) can't be used.
      const old = sub?.options.applicationServerKey;
      if (sub && old && new Uint8Array(old).join() !== key.join()) {
        await sub.unsubscribe();
        sub = null;
      }
      sub ??= await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key });
      await api.subscribePush(sub.toJSON());
      setState({ kind: "on", endpointHash: await endpointHash(sub.endpoint) });
      await qc.invalidateQueries({ queryKey: ["alerts"] });
      toast({ title: "Notifications are on for this device" });
    } catch (e) {
      setErr(describeError(e));
    } finally {
      setBusy("");
    }
  };

  const remove = async (d: PushDevice) => {
    const mine = d.id === here?.id;
    await ask({
      title: mine ? "Turn notifications off on this device?" : `Stop notifying ${d.label}?`, confirmLabel: "Turn off", busyLabel: "Turning off",
      body: mine ? <>This browser stops getting alerts. You can turn them on again here.</> : <>It stops getting alerts until it turns them on again from its own panel.</>,
      run: async () => {
        await api.unsubscribePush(d.id);
        if (mine) {
          const reg = await navigator.serviceWorker.getRegistration("/");
          await (await reg?.pushManager.getSubscription())?.unsubscribe();
          setState({ kind: "off" });
        }
        await qc.invalidateQueries({ queryKey: ["alerts"] });
      },
    });
  };

  const test = async (device?: string) => {
    setBusy(device ?? "test");
    setErr(null);
    setResult(null);
    try {
      const r = await api.testAlert(device ? { device } : {});
      setResult(r);
      toast({ title: r.failed ? `Sent to ${r.delivered} of ${r.results.length}` : `Test sent to ${r.delivered} destination${r.delivered === 1 ? "" : "s"}`, bad: r.failed > 0 });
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
          <div className="card-title">Notifications</div>
          <div className="muted" style={{ fontSize: 13 }}>
            Hear about failed deploys and backups, sites and servers that are down, a filling disk, high CPU or memory and crashing containers on your phone and computer. Turn notifications on in each browser you want them in.
          </div>
        </div>
        <span className={"pill " + (a.devices.length || elsewhere ? "ok" : "warn")}>
          {a.devices.length ? `${a.devices.length} device${a.devices.length === 1 ? "" : "s"}` : "no devices"}
        </span>
      </div>

      <div className="card" style={{ padding: 12, display: "flex", gap: 12, alignItems: "center", flexWrap: "wrap" }}>
        <Icon name={state.kind === "on" ? "bell" : "bell-off"} />
        <div style={{ flex: "1 1 240px", fontSize: 13 }}>
          <b>This device</b>
          <div className="muted"><ThisDevice state={state} label={here?.label} /></div>
        </div>
        {state.kind === "off" && (
          <button type="button" className="btn primary" disabled={!!busy} onClick={turnOn}>
            {busy === "on" ? <><span className="spinner" /> Turning on…</> : "Turn on notifications"}
          </button>
        )}
        {state.kind === "on" && !here && (
          <button type="button" className="btn" disabled={!!busy} onClick={turnOn}>Add this device again</button>
        )}
      </div>

      {a.devices.length > 0 && (
        <div className="table-wrap">
          <table className="t">
            <thead><tr><th>Device</th><th>Added</th><th>Last notification</th><th></th></tr></thead>
            <tbody>
              {a.devices.map((d) => (
                <tr key={d.id}>
                  <td>{d.label}{d.id === here?.id && <span className="faint"> · this device</span>}</td>
                  <td className="muted" title={d.createdAt}>{ago(d.createdAt)}</td>
                  <td className={d.lastError ? "bad-text" : "muted"} title={d.lastError}>
                    {d.lastSentAt ? (d.lastError ? `failed ${ago(d.lastSentAt)}` : ago(d.lastSentAt)) : "none yet"}
                  </td>
                  <td style={{ textAlign: "right", whiteSpace: "nowrap" }}>
                    <button type="button" className="btn sm" disabled={!!busy} onClick={() => test(d.id)}>{busy === d.id ? <span className="spinner" /> : "Test"}</button>{" "}
                    <button type="button" className="btn sm" onClick={() => remove(d)}>Remove</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {err && <div className="error-box"><b>{err.title}</b>{err.body && <div>{err.body}</div>}</div>}
      <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
        <button type="button" className="btn" disabled={!!busy || (!a.devices.length && !elsewhere)} onClick={() => test()}>
          {busy === "test" ? <><span className="spinner" /> Sending…</> : <><Icon name="send" size={14} /> Send a test notification</>}
        </button>
        <span className="faint" style={{ fontSize: 12 }}>Goes to every device above and every other channel that is set up.</span>
      </div>
      <Results r={result} />
      {!result && a.recent.length > 0 && (
        <div style={{ fontSize: 12 }} className="muted">
          Latest: {a.recent.slice(0, 3).map((x, i) => (
            <span key={i}>{i ? " · " : ""}<span title={x.message}>{x.title}</span> ({ago(x.at)}){x.error && <span className="bad-text" title={x.error}> not delivered everywhere</span>}</span>
          ))}
        </div>
      )}
    </div>
  );
}

function ThisDevice({ state, label }: { state: PushState; label?: string }) {
  switch (state.kind) {
    case "loading": return <>Checking…</>;
    case "on": return label ? <>Gets notifications as “{label}”.</> : <>Subscribed in this browser, but not on this server's list.</>;
    case "off": return <>Doesn't get notifications yet.</>;
    case "denied": return <>Notifications are blocked for this site. Allow them in the browser's site settings, then reload.</>;
    case "ios-install": return <>On iPhone and iPad, add Passify to the Home Screen first (Share → Add to Home Screen), open it from there, and turn notifications on.</>;
    case "insecure": return <>Notifications need HTTPS. Open the panel at its domain, or through an SSH tunnel at http://localhost:7171.</>;
    default: return <>This browser can't receive push notifications.</>;
  }
}

const settingsOf = (a: Alerts) => JSON.stringify([a.email, a.webhookUrl, a.failedOperations, a.diskFreePercent, a.cpuPercent, a.memoryPercent, a.restarts, a.discordUrl, a.telegram, a.serverOffline, a.certificates]);

// ChannelsCard starts its form over when the settings changed elsewhere, but
// not while someone is editing it.
function ChannelsCard({ a }: { a: Alerts }) {
  const [base, setBase] = useState(a);
  const [dirty, setDirty] = useState(false);
  if (!dirty && settingsOf(a) !== settingsOf(base)) setBase(a);
  return <ChannelsForm key={settingsOf(base)} a={base} onDirty={setDirty} />;
}

function ChannelsForm({ a, onDirty }: { a: Alerts; onDirty: (dirty: boolean) => void }) {
  const qc = useQueryClient();
  const toast = useToast();
  const e0 = a.email;
  const [provider, setProvider] = useState<"" | "smtp" | "resend">(e0?.provider ?? "");
  const [from, setFrom] = useState(e0?.from ?? "");
  const [to, setTo] = useState((e0?.to ?? []).join(", "));
  const [host, setHost] = useState(e0?.smtp?.host ?? "");
  const [security, setSecurity] = useState<"starttls" | "tls" | "none">(e0?.smtp?.security ?? "starttls");
  const [port, setPort] = useState(e0?.smtp?.port ? String(e0.smtp.port) : "");
  const [username, setUsername] = useState(e0?.smtp?.username ?? "");
  const [password, setPassword] = useState("");
  const [resendKey, setResendKey] = useState("");
  const [webhookUrl, setWebhookUrl] = useState(a.webhookUrl);
  const [failed, setFailed] = useState(a.failedOperations);
  const [disk, setDisk] = useState(a.diskFreePercent);
  const [cpu, setCpu] = useState(a.cpuPercent);
  const [mem, setMem] = useState(a.memoryPercent);
  const [restarts, setRestarts] = useState(a.restarts);
  const chat0: Chat = { discordUrl: a.discordUrl ?? "", botToken: "", chat: a.telegram?.chat ?? "" };
  const [chat, setChat] = useState(chat0);
  const [offline, setOffline] = useState(a.serverOffline);
  const [certs, setCerts] = useState(a.certificates);
  const [busy, setBusy] = useState<"" | "save" | AlertChannel>("");
  const [err, setErr] = useState<{ title: string; body?: string } | null>(null);
  const [result, setResult] = useState<AlertTest | null>(null);
  const toList = to.split(/[,;\s]+/).filter(Boolean);
  const email: EmailSettings | null = provider === "" ? null : {
    provider, from: from.trim(), to: toList,
    smtp: provider === "smtp" ? { host: host.trim(), port: +port || 0, username: username.trim(), password, security } : undefined,
    resendApiKey: provider === "resend" ? resendKey.trim() : undefined,
  };
  const was: [string, unknown, unknown][] = [ // setting, here, when the form was opened
    ["email", [provider, from, toList, host, security, port, username, password, resendKey],
      [e0?.provider ?? "", e0?.from ?? "", e0?.to ?? [], e0?.smtp?.host ?? "", e0?.smtp?.security ?? "starttls", e0?.smtp?.port ? String(e0.smtp.port) : "", e0?.smtp?.username ?? "", "", ""]],
    ["webhookUrl", webhookUrl, a.webhookUrl],
    ["failedOperations", failed, a.failedOperations],
    ["diskFreePercent", disk, a.diskFreePercent],
    ["cpuPercent", cpu, a.cpuPercent],
    ["memoryPercent", mem, a.memoryPercent],
    ["restarts", restarts, a.restarts],
    ["discordUrl", chat.discordUrl, chat0.discordUrl],
    ["telegram", [chat.chat, chat.botToken], [chat0.chat, ""]],
    ["serverOffline", offline, a.serverOffline],
    ["certificates", certs, a.certificates],
  ];
  const edited = was.filter(([, now, then]) => JSON.stringify(now) !== JSON.stringify(then)).map(([k]) => k);
  const dirty = edited.length > 0;
  useEffect(() => onDirty(dirty), [dirty, onDirty]);
  const save = async () => {
    setBusy("save");
    setErr(null);
    try {
      const mine: AlertsInput = { email, webhookUrl, failedOperations: failed, diskFreePercent: disk, cpuPercent: cpu, memoryPercent: mem, restarts, discordUrl: chat.discordUrl, telegram: chat.chat || chat.botToken ? { botToken: chat.botToken || undefined, chat: chat.chat } : null, serverOffline: offline, certificates: certs };
      // Only what was edited here: someone else may have set the rest since.
      const saved = await api.setAlerts(Object.fromEntries(Object.entries(mine).filter(([k]) => edited.includes(k))));
      qc.setQueryData(["alerts"], saved);
      onDirty(false);
      setPassword("");
      setResendKey("");
      setChat((c) => ({ ...c, botToken: "" }));
      toast({ title: "Notification settings saved" });
    } catch (e) {
      setErr(describeError(e));
    } finally {
      setBusy("");
    }
  };
  const test = async (channel: AlertChannel) => {
    setBusy(channel);
    setErr(null);
    setResult(null);
    try {
      const r = await api.testAlert({ channel });
      setResult(r);
    } catch (e) {
      setErr(describeError(e));
    } finally {
      setBusy("");
      qc.invalidateQueries({ queryKey: ["alerts"] });
    }
  };
  const ports = { starttls: "587", tls: "465", none: "25" };
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div style={{ minWidth: 0 }}>
          <div className="card-title">Other Channels and What Raises an Alert</div>
          <div className="muted" style={{ fontSize: 13 }}>Email goes through your SMTP server or Resend. The webhook gets a JSON POST. Everything set up here gets every alert.</div>
        </div>
        <span className={"pill " + (a.email ? "ok" : "")}>{a.email ? `email via ${a.email.provider === "smtp" ? "SMTP" : "Resend"}` : "no email"}</span>
      </div>
      <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
        <label className="field" style={{ flex: "0 0 170px" }}><span>Email</span>
          <select className="input" value={provider} onChange={(e) => setProvider(e.target.value as typeof provider)}>
            <option value="">Off</option>
            <option value="smtp">SMTP server</option>
            <option value="resend">Resend</option>
          </select>
        </label>
        {provider && (
          <>
            <label className="field" style={{ flex: "1 1 200px" }}><span>From</span>
              <input className="input mono" value={from} onChange={(e) => setFrom(e.target.value)} placeholder="Passify <alerts@example.com>" /></label>
            <label className="field" style={{ flex: "1 1 200px" }}><span>To</span>
              <input className="input mono" value={to} onChange={(e) => setTo(e.target.value)} placeholder="you@example.com, …" /></label>
          </>
        )}
      </div>
      {provider === "smtp" && (
        <>
          <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
            <label className="field" style={{ flex: "1 1 220px" }}><span>Server</span>
              <input className="input mono" value={host} onChange={(e) => setHost(e.target.value.trim())} placeholder="smtp.example.com" /></label>
            <label className="field" style={{ flex: "0 0 170px" }}><span>Security</span>
              <select className="input" value={security} onChange={(e) => setSecurity(e.target.value as typeof security)}>
                <option value="starttls">STARTTLS</option>
                <option value="tls">TLS</option>
                <option value="none">None (local relay)</option>
              </select>
            </label>
            <label className="field" style={{ flex: "0 0 90px" }}><span>Port</span>
              <input className="input mono" value={port} onChange={(e) => setPort(e.target.value.replace(/\D/g, ""))} placeholder={ports[security]} /></label>
          </div>
          <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
            <label className="field" style={{ flex: "1 1 200px" }}><span>Username</span>
              <input className="input mono" value={username} onChange={(e) => setUsername(e.target.value)} autoComplete="off" /></label>
            <label className="field" style={{ flex: "1 1 200px" }}><span>Password</span>
              <input className="input mono" type="password" autoComplete="off" value={password} onChange={(e) => setPassword(e.target.value)}
                placeholder={e0?.smtp?.hasPassword ? "unchanged" : ""} /></label>
          </div>
        </>
      )}
      {provider === "resend" && (
        <label className="field"><span>Resend API key</span>
          <input className="input mono" type="password" autoComplete="off" value={resendKey} onChange={(e) => setResendKey(e.target.value)}
            placeholder={e0?.hasResendApiKey ? "unchanged" : "re_…"} />
          <small>A key with sending access. The From address must be on a domain verified in Resend.</small></label>
      )}
      <label className="field"><span>Webhook URL <span className="faint">(optional)</span></span>
        <input className="input mono" value={webhookUrl} onChange={(e) => setWebhookUrl(e.target.value.trim())} placeholder="https://hooks.example.com/…" />
        <small>Gets a JSON POST with title, message, severity and kind (and "text", for Slack-style receivers).</small></label>
      <ChatFields v={chat} set={(p) => setChat((c) => ({ ...c, ...p }))} hasBot={!!a.telegram?.hasBot} />
      <div className="row" style={{ alignItems: "flex-end" }}>
        <label className="check" style={{ height: 38 }}><input type="checkbox" checked={failed} onChange={(e) => setFailed(e.target.checked)} /> Failed deploys, rollbacks and restarts</label>
        <label className="field" style={{ width: 210 }}><span>Disk alert below (% free, 0 = off)</span>
          <input className="input" type="number" min={0} max={90} value={disk} onChange={(e) => setDisk(+e.target.value)} /></label>
      </div>
      <div className="row" style={{ alignItems: "flex-end" }}>
        <label className="check" style={{ height: 38 }}><input type="checkbox" checked={restarts} onChange={(e) => setRestarts(e.target.checked)} /> Containers that keep restarting</label>
        <label className="field" style={{ width: 150 }}><span>CPU alert at (%)</span>
          <input className="input" type="number" min={0} max={100} value={cpu} onChange={(e) => setCpu(+e.target.value)} /></label>
        <label className="field" style={{ width: 150 }}><span>Memory alert at (%)</span>
          <input className="input" type="number" min={0} max={100} value={mem} onChange={(e) => setMem(+e.target.value)} /></label>
      </div>
      <div className="row" style={{ flexWrap: "wrap" }}>
        <label className="check" title="After two minutes without a sign of life, naming the services that run there; and again when it's back."><input type="checkbox" checked={offline} onChange={(e) => setOffline(e.target.checked)} /> Servers that go offline</label>
        <label className="check" title="Looked at once a day: missing, or running out within 14 days."><input type="checkbox" checked={certs} onChange={(e) => setCerts(e.target.checked)} /> Certificates that are missing or about to run out</label>
      </div>
      <div className="faint" style={{ fontSize: 12 }}>CPU and memory use the 5-minute average; 0 turns one off. Failed backups always raise an alert, and so does a domain whose uptime check fails. A lasting problem repeats once a day.</div>
      {err && <div className="error-box"><b>{err.title}</b>{err.body && <div>{err.body}</div>}</div>}
      <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
        <button type="button" className="btn primary" disabled={!dirty || !!busy} onClick={save}>{busy === "save" ? "Saving…" : "Save"}</button>
        {([["email", a.email], ["webhook", a.webhookUrl], ["discord", a.discordUrl], ["telegram", a.telegram]] as const).filter(([, on]) => on).map(([c]) => (
          <button key={c} type="button" className="btn" disabled={dirty || !!busy} onClick={() => test(c)} title={dirty ? "Save first" : ""}>
            {busy === c ? <><span className="spinner" /> Sending…</> : `Test ${channelName[c]}`}
          </button>
        ))}
      </div>
      <Results r={result} />
    </div>
  );
}
