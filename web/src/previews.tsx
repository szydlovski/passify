// Pull request previews: each open pull request on a repo the project
// builds from gets its own copy of the base environment, at generated
// addresses under the platform domain.
import { useEffect, useState } from "react";
import { Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Environment, type Preview, type PreviewSettings, type Previews, type Service } from "./api";
import { EnvEditor } from "./envEditor";
import { ago, describeError, Empty, Icon, useConfirm, useToast } from "./ui";
import { Waiting } from "./loading";

const STATE: Record<Preview["state"], { label: string; tone: string }> = {
  deploying: { label: "Deploying", tone: "info" },
  ready: { label: "Ready", tone: "ok" },
  failed: { label: "Failed", tone: "bad" },
  sleeping: { label: "Asleep", tone: "idle" },
  waking: { label: "Waking", tone: "info" },
  removing: { label: "Removing", tone: "warn" },
  removed: { label: "Removed", tone: "idle" },
  limit: { label: "Over the limit", tone: "warn" },
};

export function PreviewPill({ p }: { p: Preview }) {
  const s = STATE[p.state] ?? { label: p.state, tone: "idle" };
  return <span className={"pill " + s.tone} title={p.message}>{s.label}</span>;
}

export function ProjectPreviews({ project, envs, services }: { project: string; envs: Environment[]; services: Service[] }) {
  const q = useQuery({ queryKey: ["previews", project], queryFn: () => api.previews(project), refetchInterval: 10_000, meta: { quiet: true } });
  const [editing, setEditing] = useState(false);
  if (!q.data) return <Waiting q={q} what="the previews" />;
  const v = q.data;
  const cfg = v.settings;
  return (
    <section aria-label="Previews" style={{ display: "flex", flexDirection: "column", gap: 16 }}>
      {!v.platformDomain && (
        <div className="notice">
          <div className="notice-title">Previews need a platform domain</div>
          <span>Every preview gets its own addresses under it, like <span className="mono">web-pr-12-{project}.apps.example.com</span>. Set one in <Link to="/settings/domains">Settings → Domains</Link>.</span>
        </div>
      )}
      {v.access && !v.access.ready && (
        <div className="notice">
          <div className="notice-title">The GitHub App can't run previews yet</div>
          <span>
            {v.access.error ? v.access.error : <>It's missing {v.access.missing?.join(", ")}.</>}{" "}
            {v.access.settingsUrl && <>Add them under <a href={v.access.settingsUrl} target="_blank" rel="noreferrer">Permissions &amp; events</a>, then accept the new permissions on the installation.</>}
          </span>
        </div>
      )}

      <div className="card card-pad">
        <div className="card-head">
          <div>
            <div className="card-title">Pull request previews</div>
            <div className="muted" style={{ fontSize: 13, lineHeight: 1.55 }}>
              {cfg.enabled
                ? <>Each pull request on {v.repos.length ? v.repos.map((r, i) => <span key={r}>{i ? ", " : ""}<span className="mono">{r}</span></span>) : "this project's repos"} gets a copy of <b>{cfg.base}</b>, with its own databases.
                  Services the pull request touches are built from its branch; the rest reuse {cfg.base}'s images.</>
                : <>Turn this on and every pull request gets a full copy of <b>{cfg.base}</b> at its own addresses, posted on the pull request and removed when it closes.</>}
            </div>
          </div>
          <span className={"pill " + (cfg.enabled ? "ok" : "idle")}>{cfg.enabled ? "On" : "Off"}</span>
        </div>
        {cfg.enabled && (
          <div className="muted" style={{ fontSize: 13, display: "flex", gap: 14, flexWrap: "wrap" }}>
            <span>Databases: {cfg.database === "backup" ? "latest backup of " + cfg.base : "empty"}{cfg.seedCommand ? ", then seeded" : ""}</span>
            <span>At most {cfg.max} at once</span>
            <span>Removed {cfg.ttlHours} h after the last push</span>
            <span>{cfg.sleepMinutes ? `Sleeps after ${cfg.sleepMinutes} min idle` : "Never sleeps"}</span>
            <span>{cfg.protection === "signin" ? "Visitors sign in to the panel" : cfg.protection === "password" ? "Shared password" : "Public"}</span>
          </div>
        )}
        <div><button type="button" className="btn sm ro-hide" onClick={() => setEditing(!editing)}>{editing ? "Close settings" : "Settings"}</button></div>
        {editing && <PreviewSettingsForm project={project} v={v} envs={envs} services={services} onDone={() => setEditing(false)} />}
      </div>

      <PreviewList project={project} v={v} />
    </section>
  );
}

function PreviewList({ project, v }: { project: string; v: Previews }) {
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const [number, setNumber] = useState("");
  const [busy, setBusy] = useState("");
  const refresh = () => qc.invalidateQueries({ queryKey: ["previews", project] });
  const act = async (key: string, run: () => Promise<unknown>, done: string) => {
    setBusy(key);
    try {
      await run();
      toast({ title: done });
      refresh();
      qc.invalidateQueries({ queryKey: ["project", project] });
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    }
    setBusy("");
  };
  const remove = (n: number) => ask({
    title: `Remove the preview of #${n}?`, confirmLabel: "Remove", busyLabel: "Removing", danger: true,
    body: <>Its services, data and addresses are deleted. Pushing to the pull request again brings it back.</>,
    run: async () => { await api.deletePreview(project, n); refresh(); qc.invalidateQueries({ queryKey: ["project", project] }); },
  });

  return (
    <>
      <div className="row ro-hide" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
        <label className="field" style={{ flex: "0 1 200px" }}><span>Pull request number</span>
          <input className="input mono" inputMode="numeric" value={number} placeholder="12" onChange={(e) => setNumber(e.target.value.replace(/\D/g, ""))} /></label>
        <button type="button" className="btn" style={{ flex: "none" }} disabled={!number || !v.settings.enabled || busy === "new"}
          title={v.settings.enabled ? undefined : "Turn previews on first"}
          onClick={() => act("new", () => api.createPreview(project, +number), `Preview of #${number} queued`).then(() => setNumber(""))}>
          {busy === "new" ? <><span className="spinner" /> Starting…</> : "Deploy preview"}
        </button>
        <span className="muted" style={{ fontSize: 12, marginBottom: 8 }}>Pull requests get one on their own when they open; this is for ones opened earlier.</span>
      </div>
      {v.previews.length === 0 ? (
        <Empty title="No previews running">Open a pull request on a repo this project builds from.</Empty>
      ) : (
        <div className="card table-wrap">
          <table className="t">
            <thead><tr><th>Pull request</th><th>State</th><th>Addresses</th><th>Activity</th><th /></tr></thead>
            <tbody>
              {v.previews.map(({ environment: e, services, lastRequest }) => {
                const p = e.preview;
                const urls = services.flatMap((s) => (s.urls ?? []).map((u) => ({ u, s })));
                return (
                  <tr key={e.id}>
                    <td>
                      <div style={{ display: "flex", flexDirection: "column", gap: 3 }}>
                        <span>
                          {p.url ? <a href={p.url} target="_blank" rel="noreferrer">#{p.number}</a> : <>#{p.number}</>}{" "}
                          <span style={{ color: "var(--text-strong)" }}>{p.title}</span>
                        </span>
                        <span className="muted mono" style={{ fontSize: 12 }}>
                          {p.branch}{p.sha ? " · " + p.sha.slice(0, 7) : ""}{p.author ? " · " + p.author : ""} ·{" "}
                          <Link to={`/p/${project}/${e.name}`}>{e.name}</Link>
                        </span>
                      </div>
                    </td>
                    <td>
                      <PreviewPill p={p} />
                      {p.message && <div className="muted" style={{ fontSize: 12, marginTop: 4, maxWidth: 260 }}>{p.message}</div>}
                    </td>
                    <td>
                      <div style={{ display: "flex", flexDirection: "column", gap: 3, fontSize: 13 }}>
                        {urls.length === 0 && <span className="muted">—</span>}
                        {urls.map(({ u, s }) => (
                          <a key={u} href={u} target="_blank" rel="noreferrer" style={{ display: "inline-flex", gap: 6, alignItems: "center" }}>
                            <span className="muted">{s.name}</span> {u.replace(/^https?:\/\//, "")} <Icon name="external" size={12} />
                          </a>
                        ))}
                        <span className="muted" style={{ fontSize: 12 }}>
                          {services.filter((s) => s.built).map((s) => s.name).join(", ") || "nothing"} built from the branch
                        </span>
                      </div>
                    </td>
                    <td className="muted" style={{ fontSize: 12 }}>
                      <div>Pushed {ago(p.updatedAt)}</div>
                      {lastRequest && <div>Visited {ago(lastRequest)}</div>}
                      {p.expiresAt && <div>Removed in {left(p.expiresAt)}</div>}
                    </td>
                    <td style={{ textAlign: "right", whiteSpace: "nowrap" }}>
                      {p.state === "sleeping" && <button type="button" className="btn sm ro-hide" disabled={!!busy} onClick={() => act("w" + p.number, () => api.wakePreview(project, p.number), `Waking #${p.number}`)}>Wake</button>}
                      {p.state === "ready" && <button type="button" className="btn sm ro-hide" disabled={!!busy} onClick={() => act("s" + p.number, () => api.sleepPreview(project, p.number), `#${p.number} is going to sleep`)}>Sleep</button>}{" "}
                      <button type="button" className="btn sm danger" onClick={() => remove(p.number)}>Remove…</button>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}

function left(iso: string) {
  const ms = Date.parse(iso) - Date.now();
  if (ms <= 0) return "a moment";
  const h = Math.round(ms / 3_600_000);
  return h >= 48 ? `${Math.round(h / 24)} days` : h >= 1 ? `${h} h` : `${Math.max(1, Math.round(ms / 60_000))} min`;
}

function PreviewSettingsForm({ project, v, envs, services, onDone }: {
  project: string; v: Previews; envs: Environment[]; services: Service[]; onDone: () => void;
}) {
  const qc = useQueryClient();
  const toast = useToast();
  const [c, setC] = useState<PreviewSettings>({ ...v.settings, password: "" });
  const [saving, setSaving] = useState(false);
  useEffect(() => setC({ ...v.settings, password: "" }), [v.settings]);
  const set = (patch: Partial<PreviewSettings>) => setC((x) => ({ ...x, ...patch }));
  const bases = envs.filter((e) => !e.preview);
  const baseServices = services.filter((s) => s.environment === c.base);
  const save = async () => {
    setSaving(true);
    try {
      qc.setQueryData(["previews", project], await api.setPreviews(project, c));
      toast({ title: "Preview settings saved" });
      onDone();
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    }
    setSaving(false);
  };
  const num = (s: string) => Number(s.replace(/\D/g, "")) || 0;
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 14, borderTop: "1px solid var(--line)", paddingTop: 14 }}>
      <label className="check"><input type="checkbox" checked={c.enabled} onChange={(e) => set({ enabled: e.target.checked })} /> Deploy a preview for every pull request</label>
      <div className="row" style={{ flexWrap: "wrap" }}>
        <label className="field" style={{ flex: "1 1 160px" }}><span>Copy of</span>
          <select className="select" value={c.base} onChange={(e) => set({ base: e.target.value })}>
            {bases.map((e) => <option key={e.id} value={e.name}>{e.name}</option>)}
          </select></label>
        <label className="field" style={{ flex: "1 1 220px" }}><span>Databases start</span>
          <select className="select" value={c.database} onChange={(e) => set({ database: e.target.value as PreviewSettings["database"] })}>
            <option value="empty">Empty</option>
            <option value="backup">From {c.base}'s latest backup</option>
          </select></label>
      </div>
      <div className="row" style={{ flexWrap: "wrap" }}>
        <label className="field" style={{ flex: "1 1 160px" }}><span>Seed in service</span>
          <select className="select" value={c.seedService ?? ""} onChange={(e) => set({ seedService: e.target.value || undefined })}>
            <option value="">No seeding</option>
            {baseServices.filter((s) => s.kind !== "database").map((s) => <option key={s.id} value={s.name}>{s.name}</option>)}
          </select></label>
        <label className="field" style={{ flex: "3 1 260px" }}><span>Seed command</span>
          <input className="input mono" value={c.seedCommand ?? ""} disabled={!c.seedService} placeholder="npm run db:seed" onChange={(e) => set({ seedCommand: e.target.value })} /></label>
      </div>
      <div className="row" style={{ flexWrap: "wrap" }}>
        <label className="field" style={{ flex: "1 1 120px" }}><span>At most at once</span>
          <input className="input mono" inputMode="numeric" value={String(c.max)} onChange={(e) => set({ max: num(e.target.value) })} /></label>
        <label className="field" style={{ flex: "1 1 160px" }}><span>Remove after (hours since last push)</span>
          <input className="input mono" inputMode="numeric" value={String(c.ttlHours)} onChange={(e) => set({ ttlHours: num(e.target.value) })} /></label>
        <label className="field" style={{ flex: "1 1 160px" }}><span>Sleep after idle (minutes, 0 = never)</span>
          <input className="input mono" inputMode="numeric" value={String(c.sleepMinutes)} onChange={(e) => set({ sleepMinutes: num(e.target.value) })} /></label>
      </div>
      <div className="row" style={{ flexWrap: "wrap", alignItems: "flex-end" }}>
        <label className="field" style={{ flex: "1 1 220px" }}><span>Who can open previews</span>
          <select className="select" value={c.protection} onChange={(e) => set({ protection: e.target.value as PreviewSettings["protection"] })}>
            <option value="signin">People signed in to this panel</option>
            <option value="password">Anyone with a shared password</option>
            <option value="none">Anyone with the address</option>
          </select></label>
        {c.protection === "password" && (
          <label className="field" style={{ flex: "1 1 220px" }}><span>Password</span>
            <input className="input" type="password" autoComplete="new-password" value={c.password ?? ""}
              placeholder={v.passwordSet ? "Unchanged" : "At least 8 characters"} onChange={(e) => set({ password: e.target.value })} /></label>
        )}
      </div>
      <label className="field"><span>Secrets of {c.base}</span>
        <select className="select" value={c.secrets ?? "omit"} onChange={(e) => set({ secrets: e.target.value as PreviewSettings["secrets"] })}>
          <option value="omit">Left out: set preview values below</option>
          <option value="copy">Copied into every preview</option>
        </select></label>
      <div>
        <div style={{ fontWeight: 600, marginBottom: 6 }}>Variable overrides</div>
        <EnvEditor value={c.overrides ?? {}} onChange={(overrides) => set({ overrides })}
          note={"Shared variables set differently in previews. Values can use ${{preview.url}}, ${{preview.host}}, ${{preview.number}} and ${{preview.branch}}; an empty value drops the variable. With secrets left out, a value here also fills a service variable of the same name. Addresses of " + c.base + " in copied variables already point at the preview."} />
      </div>
      <div style={{ display: "flex", gap: 8 }}>
        <button type="button" className="btn primary" disabled={saving} onClick={save}>{saving ? <><span className="spinner" /> Saving…</> : "Save"}</button>
        <button type="button" className="btn" onClick={onDone}>Cancel</button>
      </div>
    </div>
  );
}
