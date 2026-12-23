// v0.8 service settings: cron jobs, published TCP ports, resource limits,
// the pre-deploy command and buckets. Each edits a slice of the service's
// draft through value/onChange, like the other settings tabs.
import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { api, type CronJob, type PortSpec, type Service, type Spec } from "./api";
import { bytes } from "./metrics";
import { ActionButton, ago, describeError, Dialog, Empty, Help, Icon, LogView, OpState, useReadOnly, useToast } from "./ui";
import { copyText } from "./clipboard";

// ---------- cron jobs ----------

const SCHEDULES: [string, string][] = [
  ["*/5 * * * *", "every 5 minutes"], ["*/15 * * * *", "every 15 minutes"], ["@hourly", "every hour"],
  ["0 3 * * *", "daily at 03:00"], ["0 3 * * 0", "Sundays at 03:00"], ["0 0 1 * *", "monthly, on the 1st"],
];

// describe says a cron expression in words, for the common shapes.
export function describeSchedule(expr: string): string {
  const e = expr.trim();
  const known = SCHEDULES.find(([x]) => x === e);
  if (known) return known[1];
  const words: Record<string, string> = { "@daily": "every day at 00:00", "@midnight": "every day at 00:00", "@weekly": "Sundays at 00:00", "@monthly": "monthly, on the 1st", "@yearly": "every 1 January", "@annually": "every 1 January" };
  if (words[e]) return words[e];
  const every = /^@every\s+(\S+)$/.exec(e);
  if (every) return `every ${every[1]}`;
  const f = e.split(/\s+/);
  if (f.length !== 5) return "";
  const [m, h, dom, mon, dow] = f;
  const pad = (x: string) => x.padStart(2, "0");
  if (m === "*" && h === "*" && dom === "*" && mon === "*" && dow === "*") return "every minute";
  if (/^\*\/\d+$/.test(m) && h === "*" && dom === "*" && mon === "*" && dow === "*") return `every ${m.slice(2)} minutes`;
  if (/^\d+$/.test(m) && h === "*" && dom === "*" && mon === "*" && dow === "*") return `every hour at :${pad(m)}`;
  if (/^\d+$/.test(m) && /^\*\/\d+$/.test(h) && dom === "*" && mon === "*" && dow === "*") return `every ${h.slice(2)} hours at :${pad(m)}`;
  if (/^\d+$/.test(m) && /^[\d,]+$/.test(h) && dom === "*" && mon === "*") {
    const at = h.split(",").map((x) => `${pad(x)}:${pad(m)}`).join(", ");
    if (dow === "*") return `daily at ${at}`;
    const days = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
    if (dow === "1-5") return `weekdays at ${at}`;
    if (/^[\d,]+$/.test(dow)) return `${dow.split(",").map((d) => days[Number(d) % 7]).join(", ")} at ${at}`;
  }
  return "";
}

export function CronTab({ s, value, onChange, locked }: { s: Service; value: CronJob[]; onChange: (v: CronJob[] | undefined) => void; locked?: boolean }) {
  const jobs = useQuery({ queryKey: ["service", s.id, "jobs"], queryFn: () => api.jobs(s.id), refetchInterval: 30_000 });
  const [open, setOpen] = useState<string | null>(null);
  const set = (i: number, patch: Partial<CronJob>) => onChange(value.map((j, k) => (k === i ? { ...j, ...patch } : j)));
  const remove = (i: number) => { const n = value.filter((_, k) => k !== i); onChange(n.length ? n : undefined); };
  const add = () => onChange([...value, { name: value.length ? `job-${value.length + 1}` : "job", schedule: "0 3 * * *", command: "" }]);
  const views = new Map((jobs.data?.jobs ?? []).map((j) => [j.name, j]));
  const tz = jobs.data?.timezone;

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>
      <div className="muted" style={{ fontSize: 13, maxWidth: 760, lineHeight: 1.55 }}>
        Each run starts a fresh container of the deployed image with {s.name}'s variables, volumes and network, runs the command with <span className="mono">sh -c</span> and stops.
        A run still going when the next is due makes that one skip. Schedules use the server's time zone{tz ? <> (<b>{tz}</b>)</> : ""}; start one with <span className="mono">CRON_TZ=Europe/Warsaw</span> to use another.
 Saving a schedule applies it without restarting anything.
      </div>
      {value.length === 0 && (
        <Empty title="No cron jobs" action={locked ? undefined : <button type="button" className="btn primary" onClick={add}>Add a cron job</button>}>
          Nightly cleanups, reports, syncs: a command from this service's image on a schedule.
        </Empty>
      )}
      {value.map((j, i) => {
        const v = views.get(j.name);
        const words = describeSchedule(j.schedule);
        const last = v?.last ?? [];
        return (
          <div key={i} className="card card-pad">
            <fieldset className="lock-set" disabled={locked}>
            <div className="row" style={{ alignItems: "flex-start", flexWrap: "wrap" }}>
              <label className="field" style={{ flex: "1 1 140px" }}><span>Name</span>
                <input className="input mono" value={j.name} onChange={(e) => set(i, { name: e.target.value.toLowerCase().replace(/[^a-z0-9-]/g, "-") })} /></label>
              <label className="field" style={{ flex: "1 1 180px" }}><span>Schedule</span>
                <input className="input mono" value={j.schedule} list="cron-presets" onChange={(e) => set(i, { schedule: e.target.value })} />
                <small>{words || "minute hour day month weekday, or @hourly, @daily, @every 10m"}</small></label>
              <label className="field" style={{ flex: "0 1 110px" }}><span>Timeout (s)</span>
                <input className="input mono" value={j.timeout ?? ""} placeholder="3600" inputMode="numeric"
                  onChange={(e) => set(i, { timeout: Number(e.target.value.replace(/\D/g, "")) || undefined })} /></label>
              <button type="button" className="icon-btn" style={{ marginTop: 26 }} aria-label={`Remove ${j.name}`} title="Remove" onClick={() => remove(i)}><Icon name="x" size={15} /></button>
            </div>
            <label className="field"><span>Command</span>
              <input className="input mono" value={j.command} placeholder="node scripts/cleanup.js" onChange={(e) => set(i, { command: e.target.value })} /></label>
            </fieldset>
            <div className="row" style={{ justifyContent: "space-between", alignItems: "center", flexWrap: "wrap", gap: 10 }}>
              <label className="check"><input type="checkbox" disabled={locked} checked={!!j.paused} onChange={(e) => set(i, { paused: e.target.checked || undefined })} /> Paused</label>
              <span className="muted" style={{ fontSize: 12, display: "flex", gap: 12, alignItems: "center", flexWrap: "wrap" }}>
                {!v ? "Not saved yet" : !v.deployed ? "Saved, not deployed yet" : v.running ? <><span className="spinner" /> Running now</> :
                  v.paused ? "Paused" : v.next ? <>Next {new Date(v.next).toLocaleString(undefined, { weekday: "short", hour: "2-digit", minute: "2-digit" })}</> : ""}
                {v?.deployed && (
                  <ActionButton label="Run now" busyLabel="Starting" kind={"job:" + j.name} variant="sm" service={s}
                    run={() => api.runJob(s.id, j.name)} onStarted={(op) => setOpen(op.id)} />
                )}
              </span>
            </div>
            {last.length > 0 && (
              <div className="job-runs">
                {last.map((op) => (
                  <div key={op.id}>
                    <button type="button" className="job-run" onClick={() => setOpen(open === op.id ? null : op.id)} aria-expanded={open === op.id}>
                      <OpState op={op} />
                      <span>{ago(op.createdAt)}</span>
                      <span className="muted">{op.actor === "schedule" ? "on schedule" : `by ${op.actor}`}</span>
                      {op.error && <span className="muted job-err">{op.error}</span>}
                    </button>
                    {open === op.id && <LogView opId={op.id} live={op.state === "running"} />}
                  </div>
                ))}
              </div>
            )}
            {open && !last.some((o) => o.id === open) && v?.running === open && <LogView opId={open} live />}
          </div>
        );
      })}
      {value.length > 0 && !locked && <div><button type="button" className="btn sm" onClick={add}><Icon name="plus" size={13} /> Add a cron job</button></div>}
      <datalist id="cron-presets">{SCHEDULES.map(([x, w]) => <option key={x} value={x}>{w}</option>)}</datalist>
    </div>
  );
}

// ---------- published TCP ports ----------

export function PortsCard({ s, value, saved, onChange }: { s: Service; value: PortSpec[]; saved: PortSpec[]; onChange: (v: PortSpec[] | undefined) => void }) {
  const info = useQuery({ queryKey: ["ports"], queryFn: api.ports, staleTime: 15_000 }).data;
  const set = (i: number, patch: Partial<PortSpec>) => onChange(value.map((p, k) => (k === i ? { ...p, ...patch } : p)));
  const def = s.kind === "database" ? ({ postgres: 5432, mysql: 3306, mariadb: 3306, mongo: 27017, redis: 6379 } as Record<string, number>)[s.spec?.database?.engine ?? "postgres"] :
    s.kind === "bucket" ? 3900 : 0;
  const add = () => onChange([...value, { port: def || 0 }]);
  const pool = info?.settings.ipv4 ?? [];
  const ext = (n: number) => {
    for (const r of pool) if (n >= r.from && n <= r.to && r.external) return r.external + n - r.from;
    return n;
  };
  const v4 = info?.address.ipv4, v6 = info?.address.ipv6;
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div className="card-title" style={{ display: "flex", alignItems: "center", gap: 6 }}>
          TCP ports
          <Help>Passify listens on the server port and forwards each connection to the running container, so deploys don't close the port.
            {pool.length > 0 ? <> IPv4 ports come from {pool.map((r) => `${r.from}–${r.to}`).join(", ")}; IPv6 can use any port.</> : " Leave the server port empty to get the container's port when it's free."}
            {" "}<Link to="/settings/network#ports">Port settings</Link></Help>
        </div>
      </div>
      <div className="muted" style={{ fontSize: 13 }}>
        For clients that don't speak HTTP: database tools, game servers, MQTT, SSH.
        {s.kind === "database" && " Anyone who can reach the port can try the password: keep it long, or use a firewall."}
      </div>
      {value.map((p, i) => {
        const was = saved.find((o) => o.port === p.port && (o.target ?? "") === (p.target ?? ""));
        const pub = p.public || was?.public;
        const pub6 = p.public6 || was?.public6 || pub;
        const st = info?.ports.find((x) => x.serviceId === s.id && x.port === p.port && (x.target ?? "") === (p.target ?? ""));
        return (
          <div key={i} className="port-row">
            <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
              {s.kind === "compose" && (
                <label className="field" style={{ flex: "1 1 110px" }}><span>Compose service</span>
                  <input className="input mono" value={p.target ?? ""} onChange={(e) => set(i, { target: e.target.value || undefined })} /></label>
              )}
              <label className="field" style={{ flex: "1 1 100px" }}><span>Container port</span>
                <input className="input mono" value={p.port || ""} inputMode="numeric" onChange={(e) => set(i, { port: Number(e.target.value.replace(/\D/g, "")) })} /></label>
              <label className="field" style={{ flex: "1 1 120px" }}><span>Server port (IPv4)</span>
                <input className="input mono" value={p.public || ""} inputMode="numeric" placeholder={pub ? String(pub) : "pick one"} onChange={(e) => set(i, { public: Number(e.target.value.replace(/\D/g, "")) || undefined })} /></label>
              <label className="field" style={{ flex: "1 1 120px" }}><span>IPv6 port</span>
                <input className="input mono" value={p.public6 || ""} inputMode="numeric" placeholder={pub6 ? `${pub6} (same)` : "same"} onChange={(e) => set(i, { public6: Number(e.target.value.replace(/\D/g, "")) || undefined })} /></label>
              <button type="button" className="icon-btn" style={{ marginBottom: 5 }} aria-label="Remove port" title="Remove"
                onClick={() => { const n = value.filter((_, k) => k !== i); onChange(n.length ? n : undefined); }}><Icon name="x" size={15} /></button>
            </div>
            {pub ? (
              <div className="muted" style={{ fontSize: 12, display: "flex", gap: 14, flexWrap: "wrap" }}>
                <span><span className="dot" style={{ display: "inline-block", marginRight: 4, background: st?.listening ? "var(--ok)" : "var(--faint)" }} /> IPv4 <span className="mono">{v4 || "server"}:{ext(pub)}</span>{ext(pub) !== pub && <> (NAT → {pub})</>}{st?.error && <> · {st.error}</>}</span>
                <span><span className="dot" style={{ display: "inline-block", marginRight: 4, background: st?.listening6 ? "var(--ok)" : "var(--faint)" }} /> IPv6 <span className="mono">[{v6 || "server"}]:{pub6}</span>{st?.error6 && <> · {st.error6}</>}</span>
                {st && st.active > 0 && <span>{st.active} open connection{st.active > 1 ? "s" : ""}</span>}
              </div>
            ) : <div className="muted" style={{ fontSize: 12 }}>A free server port is picked when you save.</div>}
          </div>
        );
      })}
      <div><button type="button" className="btn sm" onClick={add}><Icon name="plus" size={13} /> Publish a port</button></div>
    </div>
  );
}

// ---------- limits ----------

export function LimitsCard({ value, onChange }: { value: Spec["limits"]; onChange: (v: Spec["limits"]) => void }) {
  const l = value ?? {};
  const [cpus, setCpus] = useState(""); // as typed: "0." is on its way to 0.5
  const set = (patch: NonNullable<Spec["limits"]>) => {
    const n = { ...l, ...patch };
    if (!n.cpus) delete n.cpus;
    if (!n.memory) delete n.memory;
    onChange(Object.keys(n).length ? n : undefined);
  };
  return (
    <div className="card card-pad">
      <div className="card-title">Resources</div>
      <div className="row" style={{ flexWrap: "wrap" }}>
        <label className="field" style={{ flex: "1 1 140px" }}><span>CPU limit (cores)</span>
          <input className="input mono" value={(Number(cpus) || undefined) === l.cpus ? cpus : l.cpus ?? ""} placeholder="no limit" inputMode="decimal"
            onChange={(e) => {
              const [whole, ...part] = e.target.value.replace(/,/g, ".").replace(/[^\d.]/g, "").split(".");
              const v = part.length ? `${whole}.${part.join("")}` : whole;
              setCpus(v);
              set({ cpus: Number(v) || undefined });
            }} />
          <small>0.5 is half a core. Above it the service is slowed, not stopped.</small></label>
        <label className="field" style={{ flex: "1 1 140px" }}><span>Memory limit (MiB)</span>
          <input className="input mono" value={l.memory ?? ""} placeholder="no limit" inputMode="numeric"
            onChange={(e) => set({ memory: Number(e.target.value.replace(/\D/g, "")) || undefined })} />
          <small>Above it the process is killed and restarted. Also applies to pre-deploy and cron runs.</small></label>
      </div>
    </div>
  );
}

// ---------- pre-deploy ----------

export function PreDeployCard({ value, onChange }: { value?: string; onChange: (v?: string) => void }) {
  return (
    <div className="card card-pad">
      <div className="card-title">Pre-deploy command</div>
      <label className="field"><span>Runs once per deploy, before the new version gets traffic</span>
        <input className="input mono" value={value ?? ""} placeholder="npx prisma migrate deploy" onChange={(e) => onChange(e.target.value || undefined)} />
        <small>In a one-off container of the new image, with the service's variables and volumes, using <span className="mono">sh -c</span>. If it fails, the deploy stops and the running version keeps serving.</small></label>
    </div>
  );
}

// ---------- buckets ----------

export function BucketCard({ s, value, onChange }: { s: Service; value: Spec["bucket"]; onChange: (v: Spec["bucket"]) => void }) {
  const b = value ?? {};
  return (
    <div className="card card-pad">
      <div className="card-title" style={{ display: "flex", alignItems: "center", gap: 6 }}>Bucket
        {b.shared && <Help>This bucket lives on the one storage server Passify runs for all shared buckets. Its key opens only this bucket. The server's CPU, memory, disk and restarts are shared.</Help>}</div>
      <div className="row" style={{ flexWrap: "wrap" }}>
        <label className="field" style={{ flex: "2 1 180px" }}><span>Bucket name</span>
          <input className="input mono" value={b.name ?? ""} placeholder={s.name} disabled={b.shared || s.deployedRevision > 0}
            onChange={(e) => onChange({ ...b, name: e.target.value || undefined })} />
          {!b.shared && s.deployedRevision > 0 && <small>A new name makes a new, empty bucket, so it's fixed once deployed.</small>}</label>
        <label className="field" style={{ flex: "1 1 120px" }}><span>Quota (GiB)</span>
          <input className="input mono" value={b.quota ?? ""} placeholder="none" inputMode="numeric"
            onChange={(e) => onChange({ ...b, quota: Number(e.target.value.replace(/\D/g, "")) || undefined })} /></label>
        {!b.shared && <><label className="field" style={{ flex: "1 1 120px" }}><span>Region</span>
          <input className="input mono" value={b.region ?? ""} placeholder="(old default)" onChange={(e) => onChange({ ...b, region: e.target.value.trim() || undefined })} />
          {(b.region ?? "") !== "us-east-1" && <small>Most S3 clients assume us-east-1 when they can't be told otherwise. Set it here, then redeploy the bucket and the services that use it.</small>}</label>
        <label className="field" style={{ flex: "1 1 120px" }}><span>Server version</span>
          <input className="input mono" value={b.version ?? ""} onChange={(e) => onChange({ ...b, version: e.target.value || undefined })} /></label></>}
      </div>
    </div>
  );
}

// BucketConnection: what other services and S3 tools need, on the overview.
export function BucketConnection({ s }: { s: Service }) {
  const toast = useToast();
  const [shown, setShown] = useState(false);
  const b = s.spec?.bucket;
  if (!b) return null;
  const api3900 = (s.spec?.domains ?? []).find((d) => d.port === 3900);
  const web = (s.spec?.domains ?? []).find((d) => d.port === 3902);
  const copy = (t: string) => copyText(t).then(() => toast({ title: "Copied" })).catch((e) => toast({ ...describeError(e), bad: true }));
  const rows: [string, string, string, boolean?][] = [
    ["Endpoint (inside the environment)", `http://${b.shared ? "shared-storage.internal" : s.name}:3900`, `\${{${s.name}.endpoint}}`],
    ["Bucket", b.name ?? s.name, `\${{${s.name}.bucket}}`],
    ["Region", b.region || "garage", `\${{${s.name}.region}}`],
    ["Access key ID", b.accessKey ?? "", `\${{${s.name}.accessKeyId}}`],
    ["Secret access key", b.secretKey ?? "", `\${{${s.name}.secretAccessKey}}`, true],
  ];
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div className="card-title">S3 connection</div>
        <button type="button" className="btn sm" onClick={() => setShown(!shown)}>{shown ? "Hide key" : "Show key"}</button>
      </div>
      <dl className="kv">
        {rows.map(([k, v, ref, secret]) => (
          <div key={k}><dt>{k}</dt><dd className="mono" style={{ fontSize: 12, display: "flex", gap: 8, alignItems: "center", overflowWrap: "anywhere" }}>
            <span>{secret && !shown ? "••••••••••••" : v}</span>
            <button type="button" className="link-btn" title={`Copy the value. In variables use ${ref}`} onClick={() => copy(v)}>copy</button>
          </dd></div>
        ))}
      </dl>
      <div className="muted" style={{ fontSize: 12, lineHeight: 1.55 }}>
        In other services' variables use references such as <span className="mono">{`AWS_ENDPOINT_URL=\${{${s.name}.endpoint}}`}</span>; they pick up changes on their next deploy. Use path-style addressing (<span className="mono">forcePathStyle</span>).
        {api3900 ? <> From outside: <span className="mono">{api3900.host || "the platform address"}</span>.</> : <> For tools outside the server, add a domain on port 3900{b.shared ? "" : " or publish TCP port 3900"}.</>}
        {web && <> Public files at <span className="mono">{web.host || "the platform address"}</span>.</>}
      </div>
    </div>
  );
}

// ---------- server ----------

// ServerCard picks the server a service runs on. Shown once there is more
// than one server. Deploying the change starts the service empty there; a
// move with data is an operation of its own.
export function ServerCard({ s, value, onChange }: { s: Service; value?: string; onChange: (v?: string) => void }) {
  const readOnly = useReadOnly();
  const nav = useNavigate();
  const [open, setOpen] = useState(false);
  const servers = useQuery({ queryKey: ["servers"], queryFn: api.servers, staleTime: 30_000 }).data;
  const remotes = servers?.filter((x) => x.remote) ?? [];
  if (!remotes.length) return null;
  const main = servers?.[0]?.name ?? "main";
  const stateful = s.kind === "database" || s.kind === "bucket" || (s.spec?.volumes ?? []).some((v) => v.name) || s.kind === "compose";
  const moving = s.deployedRevision > 0 && (value ?? "") !== (s.spec?.server ?? "");
  const current = remotes.find((x) => x.name === value);
  const what = s.kind === "database" ? "its data" : s.kind === "bucket" ? "its files" : "its volumes";
  return (
    <div className="card card-pad">
      <div className="card-title">Server</div>
      <label className="field"><span>Runs on</span>
        <select className="select" value={value ?? ""} onChange={(e) => onChange(e.target.value || undefined)}>
          <option value="">{main} (main)</option>
          {remotes.map((x) => <option key={x.id} value={x.name} disabled={!x.mesh?.joined}>{x.name}{x.mesh?.joined ? (x.status === "online" ? "" : ` (${x.status})`) : " (not in the mesh)"}</option>)}
        </select>
        <small>
          The main server builds {s.kind === "static" ? "the site" : "images"} and serves every domain; the service's traffic reaches it over the WireGuard mesh.
          {s.kind === "static" && " On another server a small file server there holds the site."}
          {" "}Services of this environment find each other by name on any server.
          {current && current.status !== "online" && <> {current.name} is {current.status}: deploys there fail until it reports again.</>}
        </small></label>
      {moving && stateful && (
        <div className="notice" style={{ display: "block", padding: "10px 14px", fontSize: 13 }}>
          <div>Take {what} along to {value || main}, or start empty there?</div>
          <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap", marginTop: 8 }}>
            {!readOnly && <button type="button" className="btn sm primary" disabled={!!s.activeOperationId} onClick={() => setOpen(true)}>Move with data…</button>}
            <span className="muted">To start empty, save and deploy this change.</span>
          </div>
        </div>
      )}
      {open && <MoveWithData s={s} to={value ?? ""} label={value || main} onClose={() => setOpen(false)}
        onStarted={(op) => { setOpen(false); onChange(s.spec?.server); nav(`../deployments?op=${op}`, { relative: "path" }); }} />}
    </div>
  );
}

// MoveWithData shows the size and what else happens before a service moves
// to another server together with its data.
function MoveWithData({ s, to, label, onClose, onStarted }: { s: Service; to: string; label: string; onClose: () => void; onStarted: (op: string) => void }) {
  const [replace, setReplace] = useState(false);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const plan = useQuery({ queryKey: ["data-move-plan", s.id, to], queryFn: () => api.planMove(s.id, to), retry: false, gcTime: 0, refetchOnWindowFocus: false });
  const p = plan.data;
  const describe = (e: unknown) => { const m = describeError(e); return m.body ? `${m.title}: ${m.body}` : m.title; };
  const problem = err || (plan.error ? describe(plan.error) : "");
  const start = async () => {
    setBusy(true); setErr("");
    try {
      onStarted((await api.moveWithData(s.id, to, replace)).id);
    } catch (e) {
      setErr(describe(e));
      setBusy(false);
    }
  };
  return (
    <Dialog title={`Move ${s.name} to ${label}`} size="sm" onClose={onClose} footer={<>
      <button type="button" className="btn" onClick={onClose}>Cancel</button>
      <button type="button" className={"btn primary" + (busy ? " busy" : "")} disabled={busy || !p || (!!p.replaces?.length && !replace)} onClick={start}>{busy ? "Starting…" : "Move"}</button>
    </>}>
      {plan.isPending && <div className="muted" style={{ fontSize: 13 }}><span className="spinner" /> Measuring the data…</div>}
      {p && <>
        <dl className="kv">
          <dt>Data</dt><dd>{bytes(p.bytes)}{p.volumes.length > 1 ? ` in ${p.volumes.length} volumes` : ""}</dd>
          <dt>Free there</dt><dd>{bytes(p.free)}</dd>
          {!!p.callers?.length && <><dt>Deployed again</dt><dd>{p.callers.join(", ")}</dd></>}
        </dl>
        <p style={{ fontSize: 13, margin: 0 }}>{s.name} is stopped while its data is copied and compared. If anything fails, it starts again where it is now. The old copy stays for 7 days.</p>
        {p.notes?.map((n) => <div key={n} style={{ fontSize: 13, color: "var(--warn)" }}>{n}</div>)}
        {!!p.replaces?.length && <label className="check"><input type="checkbox" checked={replace} onChange={(e) => setReplace(e.target.checked)} /> Delete the data {s.name} already has on {label} ({p.replaces.join(", ")})</label>}
      </>}
      {problem && <div className="error-box">{problem}</div>}
    </Dialog>
  );
}
