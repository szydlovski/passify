import { Link } from "react-router";
import type { Builder, Service, Spec } from "../../api";
import { ENGINE } from "../../ui";
import { EnvEditor } from "../../envEditor";
import { BucketCard, LimitsCard, PreDeployCard, ServerCard } from "../../serviceExtras";
import type { Edit } from "./draft";

export function SettingsTab({ s, e }: { s: Service; e: Edit }) {
  const shared = !!s.spec?.database?.shared || !!s.spec?.bucket?.shared;
  const d = e.draft;
  const setGit = (patch: Partial<NonNullable<Spec["git"]>>) => e.set((x) => ({ ...x, git: { ...x.git!, ...patch } }));
  const setBuild = (patch: Partial<NonNullable<Spec["build"]>>) => e.set((x) => ({ ...x, build: { ...x.build, ...patch } }));
  const setHealth = (patch: Partial<NonNullable<Spec["health"]>>) => e.set((x) => {
    const h = { ...x.health, ...patch };
    for (const k of Object.keys(h) as (keyof typeof h)[]) if (h[k] === undefined || (h[k] as unknown) === "") delete h[k];
    return { ...x, health: Object.keys(h).length ? h : undefined };
  });

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16, maxWidth: 860 }}>
      <div className="card card-pad">
        <div className="card-title">Source</div>
        {d.git && (
          <>
            <div className="row" style={{ flexWrap: "wrap" }}>
              <label className="field" style={{ flex: "3 1 240px" }}><span>Repository</span>
                <input className="input mono" value={d.git.repo} onChange={(ev) => setGit({ repo: ev.target.value })} /></label>
              <label className="field" style={{ flex: "1 1 140px" }}><span>Branch</span>
                <input className="input mono" value={d.git.branch} onChange={(ev) => setGit({ branch: ev.target.value })} /></label>
            </div>
            <label className="check"><input type="checkbox" checked={!!d.autoDeploy} onChange={(ev) => e.set((x) => ({ ...x, autoDeploy: ev.target.checked || undefined }))} /> Deploy automatically when {d.git.branch || "the branch"} changes</label>
            <label className="field"><span>Only for changes in (optional)</span>
              <input className="input mono" value={(d.git.watchPaths ?? []).join(", ")} placeholder="apps/web/**, packages/**"
                onChange={(ev) => setGit({ watchPaths: ev.target.value ? ev.target.value.split(",").map((p) => p.trim()) : undefined })} />
              <small>For monorepos: pushes that touch none of these paths don't deploy.</small></label>
          </>
        )}
        {s.kind === "app" && !d.git && (
          <label className="field"><span>Image</span>
            <input className="input mono" value={d.image ?? ""} onChange={(ev) => e.set((x) => ({ ...x, image: ev.target.value }))} placeholder="ghcr.io/owner/app:latest" /></label>
        )}
        {s.kind === "bucket" && (
          <div className="muted" style={{ fontSize: 13 }}>
            {d.bucket?.shared ? "S3-compatible storage on the shared server. It can't move to a server of its own later; create a dedicated bucket and copy the files." : "S3-compatible storage on a server of its own."}
          </div>
        )}
        {s.kind === "database" && d.database?.shared && (
          <div className="muted" style={{ fontSize: 13 }}>
            {ENGINE.postgres} on the shared server, database <span className="mono">{d.database?.database}</span>. To move it to a server of its own, create a dedicated database and restore a backup of this one into it.
          </div>
        )}
        {s.kind === "database" && !d.database?.shared && (
          <div className="muted" style={{ fontSize: 13 }}>
            {ENGINE[d.database?.engine ?? "postgres"]} {d.database?.version}{d.database?.engine !== "redis" && <>, database <span className="mono">{d.database?.database ?? "app"}</span></>}. {d.database?.shared ? null : d.database?.engine === "redis" || d.database?.engine === "mongo" ? null : <>Upgrade it to a new major version under <Link to="../databases" relative="path">Databases</Link>.</>}
          </div>
        )}
        {s.kind === "compose" && !d.git && <div className="muted" style={{ fontSize: 13 }}>Entered in Passify. Edit it under <Link to="../compose" relative="path">Compose file</Link>.</div>}
      </div>

      {d.git && (s.kind === "app" || s.kind === "static") && (
        <div className="card card-pad">
          <div className="card-title">Build</div>
          <div className="row" style={{ flexWrap: "wrap" }}>
            <label className="field" style={{ flex: "1 1 200px" }}><span>Builder</span>
              <select className="select" value={d.build?.builder ?? ""} onChange={(ev) => setBuild({ builder: (ev.target.value || undefined) as Builder | undefined })}>
                <option value="">Auto: Dockerfile if there is one, else Railpack</option>
                <option value="dockerfile">Dockerfile</option>
                <option value="railpack">Railpack (no Dockerfile needed)</option>
                {s.kind === "static" && <option value="none">None: publish the files as they are</option>}
              </select></label>
            <label className="field" style={{ flex: "1 1 160px" }}><span>Root directory</span>
              <input className="input mono" value={d.build?.context ?? ""} placeholder="." onChange={(ev) => setBuild({ context: ev.target.value || undefined })} />
              <small>{d.build?.builder === "dockerfile" ? "The build context." : "Where the app lives, for monorepos."}</small></label>
          </div>
          {d.build?.builder !== "railpack" && d.build?.builder !== "none" && (
            <div className="row" style={{ flexWrap: "wrap" }}>
              <label className="field" style={{ flex: "2 1 200px" }}><span>Dockerfile</span>
                <input className="input mono" value={d.build?.dockerfile ?? ""} placeholder="Dockerfile" onChange={(ev) => setBuild({ dockerfile: ev.target.value || undefined })} /></label>
              <label className="field" style={{ flex: "1 1 140px" }}><span>Stage (optional)</span>
                <input className="input mono" value={d.build?.target ?? ""} placeholder="—" onChange={(ev) => setBuild({ target: ev.target.value || undefined })} /></label>
            </div>
          )}
          {d.build?.builder !== "dockerfile" && d.build?.builder !== "none" && (
            <div className="row" style={{ flexWrap: "wrap" }}>
              <label className="field" style={{ flex: "1 1 200px" }}><span>Build command (optional)</span>
                <input className="input mono" value={d.build?.command ?? ""} placeholder="detected, e.g. npm run build" onChange={(ev) => setBuild({ command: ev.target.value || undefined })} /></label>
              {s.kind === "app" && (
                <label className="field" style={{ flex: "1 1 200px" }}><span>Start command (optional)</span>
                  <input className="input mono" value={d.build?.start ?? ""} placeholder="detected, e.g. npm start" onChange={(ev) => setBuild({ start: ev.target.value || undefined })} /></label>
              )}
            </div>
          )}
          {d.build?.builder !== "dockerfile" && d.build?.builder !== "none" && (
            <small className="muted" style={{ fontSize: 12 }}>
              Railpack detects the language and versions; set <span className="mono">RAILPACK_*</span> variables or add a <span className="mono">railpack.json</span> to change them.
              {s.kind === "app" && <> The app gets <span className="mono">PORT</span> set to its domain's port.</>}
              {" "}Variables are available while building, as secrets.
            </small>
          )}
          <div className="sub-title">Build arguments</div>
          <EnvEditor value={d.build?.args ?? {}} onChange={(args) => setBuild({ args })} note="Passed as --build-arg. They can end up in image layers: use build secrets for tokens." />
          <div className="sub-title">Build secrets</div>
          <EnvEditor value={d.build?.secrets ?? {}} onChange={(secrets) => setBuild({ secrets })}
            note="Mounted only while building (RUN --mount=type=secret,id=NAME) and never stored in the image." />
        </div>
      )}

      {s.kind === "static" && <StaticCard e={e} />}
      {s.kind === "bucket" && <BucketCard s={s} value={d.bucket} onChange={(bucket) => e.set((x) => ({ ...x, bucket }))} />}
      {!shared && <ServerCard s={s} value={d.server} onChange={(server) => e.set((x) => ({ ...x, server }))} />}
      {s.kind === "app" && <PreDeployCard value={d.preDeploy} onChange={(preDeploy) => e.set((x) => ({ ...x, preDeploy }))} />}
      {(s.kind === "app" || ((s.kind === "database" || s.kind === "bucket") && !shared)) && <LimitsCard value={d.limits} onChange={(limits) => e.set((x) => ({ ...x, limits }))} />}

      {s.kind === "app" && (
        <div className="card card-pad">
          <div className="card-title">Health and shutdown</div>
          <div className="row" style={{ flexWrap: "wrap" }}>
            <label className="field" style={{ flex: "2 1 200px" }}><span>Health check path</span>
              <input className="input mono" value={d.health?.path ?? ""} placeholder="none: wait until it accepts connections"
                onChange={(ev) => setHealth({ path: ev.target.value || undefined })} />
              <small>New containers get traffic once this answers 2xx or 3xx.</small></label>
            <label className="field" style={{ flex: "1 1 120px" }}><span>Stop grace (seconds)</span>
              <input className="input mono" value={d.stopGrace ?? ""} placeholder="10" inputMode="numeric"
                onChange={(ev) => e.set((x) => ({ ...x, stopGrace: Number(ev.target.value.replace(/\D/g, "")) || undefined }))} />
              <small>How long to wait for a clean exit before killing.</small></label>
          </div>
          <label className="check"><input type="checkbox" checked={!!d.init} onChange={(ev) => e.set((x) => ({ ...x, init: ev.target.checked || undefined }))} /> Run with an init process</label>
          <small className="muted">For apps killed after the grace period on every deploy: node, python and shell scripts running as PID 1 ignore SIGTERM unless they handle it. A tiny init passes the signal on. Leave it off for images with their own init.</small>
        </div>
      )}

    </div>
  );
}

// StaticCard: where the built site is, and how the proxy serves it.
// Serving settings apply without a rebuild.
function StaticCard({ e }: { e: Edit }) {
  const st = e.draft.static ?? {};
  const set = (patch: Partial<NonNullable<Spec["static"]>>) => e.set((x) => {
    const n = { ...x.static, ...patch };
    for (const k of Object.keys(n) as (keyof typeof n)[]) if (n[k] === undefined) delete n[k];
    return { ...x, static: Object.keys(n).length ? n : undefined };
  });
  const dockerfile = e.draft.build?.builder === "dockerfile";
  return (
    <div className="card card-pad">
      <div className="card-title">Serving</div>
      <div className="row" style={{ flexWrap: "wrap" }}>
        <label className="field" style={{ flex: "1 1 200px" }}><span>Output directory{dockerfile ? "" : " (optional)"}</span>
          <input className="input mono" value={st.output ?? ""} placeholder={dockerfile ? "/app/dist" : "detected, e.g. dist"} onChange={(ev) => set({ output: ev.target.value || undefined })} />
          <small>{dockerfile ? "Where the built files are inside the image." : "Relative to the root directory. Railpack finds it for Vite, Astro, CRA, Angular and plain sites."}</small></label>
        <label className="field" style={{ flex: "1 1 200px" }}><span>Unknown paths</span>
          <select className="select" value={st.spa ? "spa" : "404"} onChange={(ev) => set({ spa: ev.target.value === "spa" ? true : undefined })}>
            <option value="404">404, with 404.html if there is one</option>
            <option value="spa">Serve index.html (single-page app)</option>
          </select>
          <small>Applies without a rebuild.</small></label>
      </div>
      <div className="sub-title">Response headers</div>
      <EnvEditor value={st.headers ?? {}} onChange={(headers) => set({ headers: Object.keys(headers).length ? headers : undefined })}
        note="Added to every response, e.g. Content-Security-Policy. Applies without a rebuild." />
    </div>
  );
}
