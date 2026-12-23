import { ENGINE_VERSIONS } from "./versions";
import { useEffect, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Detection, type Engine, type Service, type Spec } from "./api";
import { describeError, Dialog, ENGINE, useToast } from "./ui";
import { DNSHint } from "./dns";
import { RepoPicker } from "./repoPicker";
import { EnvEditor } from "./envEditor";


// ---------- what can be made ----------
type Source = "github" | "static" | "image" | "worker" | "compose" | "database" | "bucket" | `preset:${string}`;

type Preset = {
  id: string; title: string; sub: string; name: string; image: string;
  port?: number; volume?: string; env?: Record<string, string>; command?: string[];
};
// Presets are well-known images with the settings they need. They become an
// ordinary image service, editable afterwards like any other.
const PRESETS: Preset[] = [
  { id: "uptime-kuma", title: "Uptime Kuma", sub: "Uptime monitoring", name: "uptime", image: "louislam/uptime-kuma:2", port: 3001, volume: "/app/data" },
  { id: "n8n", title: "n8n", sub: "Workflow automation", name: "n8n", image: "docker.n8n.io/n8nio/n8n:latest", port: 5678, volume: "/home/node/.n8n" },
  { id: "adminer", title: "Adminer", sub: "Database admin in the browser", name: "adminer", image: "adminer:latest", port: 8080 },
];

const SOURCES: { id: Source; title: string; sub: string }[] = [
  { id: "github", title: "GitHub repository", sub: "Built from its Dockerfile, or by Railpack without one. Redeployed on push" },
  { id: "static", title: "Static site", sub: "Built from GitHub, files served by the proxy. Instant rollbacks" },
  { id: "image", title: "Docker image", sub: "Run a published image as it is" },
  { id: "worker", title: "Worker", sub: "A background process without a domain: queues, bots, consumers. Can run cron jobs" },
  { id: "compose", title: "Compose stack", sub: "Several containers from one compose file" },
  { id: "database", title: "Database", sub: "Postgres, MySQL, MariaDB, MongoDB or Redis, with a volume and a generated password" },
  { id: "bucket", title: "Bucket", sub: "S3-compatible storage with generated keys, for uploads and backups. Optional public files" },
];

// Image tags offered per engine, newest first.
const ENGINE_SUB: Record<Engine, string> = {
  postgres: "Extra databases, pg_dump backups",
  mysql: "Extra databases, mysqldump backups",
  mariadb: "Extra databases, dump backups",
  mongo: "Extra databases, mongodump backups",
  redis: "Cache and queues, with persistence",
};

const FRAMEWORK: Record<string, string> = {
  nextjs: "Next.js", nuxt: "Nuxt", sveltekit: "SvelteKit", astro: "Astro", remix: "React Router", vite: "Vite",
  node: "Node.js", go: "Go", python: "Python", static: "Static site", cra: "Create React App", angular: "Angular",
};

const slug = (v: string) => v.toLowerCase().replace(/[^a-z0-9-]/g, "-").replace(/-+/g, "-").replace(/^-|-$/g, "").slice(0, 40);
const isLocal = (h: string) => /(^|\.)localhost$/.test(h.trim());

// ---------- dialog ----------
export function NewServiceDialog({ project, environment, onClose, onCreated, onTemplate }: {
  project: string; environment: string; onClose: () => void; onCreated: (s: Service) => void; onTemplate?: () => void;
}) {
  const qc = useQueryClient();
  const toast = useToast();
  const [step, setStep] = useState(0);
  const [src, setSrc] = useState<Source | null>(null);

  // source details
  const [repo, setRepo] = useState("");
  const [branch, setBranch] = useState("");
  const [det, setDet] = useState<Detection | null>(null);
  const [detErr, setDetErr] = useState<string | null>(null);
  const [detecting, setDetecting] = useState(false);
  const [useExample, setUseExample] = useState(true);
  const [dockerfile, setDockerfile] = useState("Dockerfile");
  const [builder, setBuilder] = useState<"" | "dockerfile" | "railpack">("");
  const [buildCmd, setBuildCmd] = useState("");
  const [output, setOutput] = useState("");
  const [target, setTarget] = useState("");
  const [image, setImage] = useState("");
  const [engine, setEngine] = useState<Engine>("postgres");
  const [dbVersion, setDbVersion] = useState(ENGINE_VERSIONS.postgres[0]);
  const [dbShared, setDbShared] = useState(true);
  const [bucketShared, setBucketShared] = useState(true);
  const [composeMode, setComposeMode] = useState<"repo" | "inline">("repo");
  const [composePath, setComposePath] = useState("docker-compose.yml");
  const [composeInline, setComposeInline] = useState("");
  const [workerFrom, setWorkerFrom] = useState<"repo" | "image">("repo");
  const [startCmd, setStartCmd] = useState("");
  const [quota, setQuota] = useState("");

  // settings
  const [name, setName] = useState("");
  const [nameTouched, setNameTouched] = useState(false);
  const [host, setHost] = useState("");
  const [port, setPort] = useState("");
  const [composeTarget, setComposeTarget] = useState("");
  const [env, setEnv] = useState<Record<string, string>>({});
  const [autoDeploy, setAutoDeploy] = useState(true);
  const [server, setServer] = useState("");
  const servers = useQuery({ queryKey: ["servers"], queryFn: api.servers, staleTime: 30_000 }).data;
  const remotes = (servers ?? []).filter((x) => x.remote && x.mesh?.joined);
  const [sending, setSending] = useState(false);
  const [error, setError] = useState<{ title: string; body?: string } | null>(null);

  const preset = src?.startsWith("preset:") ? PRESETS.find((p) => `preset:${p.id}` === src) : undefined;
  const fromRepo = src === "github" || src === "static" || (src === "compose" && composeMode === "repo") || (src === "worker" && workerFrom === "repo");
  const steps = ["Source", ...(src === "database" || src === "bucket" || preset ? [] : ["Details"]), "Settings"];
  const last = steps.length - 1;
  const at = steps[step];

  const suggestName = (v: string) => { if (!nameTouched) setName(slug(v)); };

  // Look at the repository once one is picked or typed in full.
  useEffect(() => {
    setDet(null);
    setDetErr(null);
    const r = repo.trim();
    if (!fromRepo || !/^[\w.-]+\/[\w.-]+$/.test(r)) return;
    setDetecting(true);
    const t = setTimeout(() => {
      api.detect(r, branch.trim()).then((d) => {
        setDet(d);
        if (!branch.trim() && d.branch) setBranch(d.branch);
        if (d.dockerfiles[0]) setDockerfile(d.dockerfiles[0]);
        if (d.composeFiles[0]) setComposePath(d.composeFiles[0]);
        if (d.port && !port) setPort(String(d.port));
        suggestName(r.split("/")[1]);
      }).catch((e) => setDetErr(describeError(e).title)).finally(() => setDetecting(false));
    }, 400);
    return () => { clearTimeout(t); setDetecting(false); };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [repo, branch, src, composeMode]);

  const choose = (s: Source) => {
    setSrc(s);
    setError(null);
    const p = s.startsWith("preset:") ? PRESETS.find((x) => `preset:${x.id}` === s) : undefined;
    if (p) { suggestName(p.name); setPort(p.port ? String(p.port) : ""); setImage(p.image); }
    else if (s === "database") suggestName("db");
    else if (s === "bucket") suggestName("files");
    else if (s === "worker") suggestName("worker");
    else if (s === "image") setPort("");
    setStep(1);
  };

  const build = (): Spec => {
    if (preset) {
      const sp: Spec = { kind: "app", image: preset.image };
      if (preset.volume) sp.volumes = [{ name: "data", target: preset.volume }];
      if (preset.command) sp.command = preset.command;
      if (Object.keys(env).length) sp.env = env;
      if (host.trim() && preset.port) sp.domains = [{ host: host.trim().toLowerCase(), port: Number(port) || preset.port, ...(isLocal(host) ? { https: false } : {}) }];
      return sp;
    }
    const kind = src === "database" ? "database" : src === "compose" ? "compose" : src === "static" ? "static" : src === "bucket" ? "bucket" : "app";
    const sp: Spec = { kind };
    if (src === "bucket") {
      sp.bucket = { ...(bucketShared ? { shared: true } : {}), ...(Number(quota) > 0 ? { quota: Number(quota) } : {}) };
      if (host.trim()) sp.domains = [{ host: host.trim().toLowerCase(), port: 3902, ...(isLocal(host) ? { https: false } : {}) }];
      return sp;
    }
    if (src !== "database" && Object.keys(env).length) sp.env = env;
    if (fromRepo) { sp.git = { repo: repo.trim(), branch: branch.trim() || "main" }; sp.autoDeploy = autoDeploy; }
    if (src === "github" || src === "static" || (src === "worker" && workerFrom === "repo")) {
      sp.build = {
        ...(src === "worker" && startCmd.trim() && builder !== "dockerfile" ? { start: startCmd.trim() } : {}),
        ...(builder ? { builder } : {}),
        ...(builder !== "railpack" ? { dockerfile: dockerfile.trim() || "Dockerfile" } : {}),
        ...(target.trim() && builder !== "railpack" ? { target: target.trim() } : {}),
        ...(buildCmd.trim() && builder !== "dockerfile" ? { command: buildCmd.trim() } : {}),
      };
    }
    if (src === "static" && output.trim()) sp.static = { output: output.trim() };
    if (src === "image" || (src === "worker" && workerFrom === "image")) sp.image = image.trim();
    if (src === "worker" && workerFrom === "image" && startCmd.trim()) sp.command = ["sh", "-c", startCmd.trim()];
    if (src === "database") sp.database = engine === "postgres" && dbShared ? { engine, version: "", shared: true } : { engine, version: dbVersion };
    if (src === "compose") sp.compose = composeMode === "repo" ? { path: composePath.trim() } : { inline: composeInline };
    if (host.trim() && src !== "database" && src !== "worker") {
      sp.domains = [{
        host: host.trim().toLowerCase(), port: src === "static" ? 80 : Number(port) || 80,
        ...(src === "compose" && composeTarget.trim() ? { target: composeTarget.trim() } : {}),
        ...(isLocal(host) ? { https: false } : {}),
      }];
    }
    return sp;
  };

  // What blocks the Next button on each step, in words.
  const blocker = (): string => {
    if (at === "Source") return src ? "" : "Pick what to deploy";
    if (at === "Details") {
      if (fromRepo && !/^[\w.-]+\/[\w.-]+$/.test(repo.trim())) return "Pick a repository";
      if (src === "static" && builder === "dockerfile" && !output.trim()) return "Where are the built files in the image?";
      if ((src === "image" || (src === "worker" && workerFrom === "image")) && !image.trim()) return "Enter an image";
      if (src === "compose" && composeMode === "inline" && !composeInline.trim()) return "Paste a compose file";
      return "";
    }
    if (!name) return "Name the service";
    if (host.trim() && !port && src !== "compose" && src !== "static" && src !== "bucket" && src !== "worker") return "Which port does it listen on?";
    return "";
  };
  const block = blocker();

  const submit = async () => {
    if (sending || block) return;
    setSending(true);
    setError(null);
    try {
      const sp = build();
      if (server && !sp.database?.shared && !sp.bucket?.shared) sp.server = server;
      // Variables the repository's .env.example lists become required
      // project inputs the service references, filled in once for all.
      let inputs: Record<string, string> | undefined;
      if ((src === "github" || src === "static" || src === "worker") && useExample && det?.env?.length) {
        inputs = {};
        sp.env = { ...(sp.env ?? {}) };
        for (const h of det.env) {
          if (h.name in sp.env) continue;
          sp.env[h.name] = `\${{env.${h.name}}}`;
          inputs[h.name] = h.description ?? "";
        }
      }
      // Past the passify.json notice, creating this one service is a choice.
      const res = await api.createService({ project, environment, name, spec: sp, deploy: true, inputs, ignoreStackFile: !!det?.stack });
      qc.invalidateQueries();
      onClose();
      onCreated(res.service);
      const n = res.missingInputs?.length ?? 0;
      toast(n
        ? { title: `${res.service.name} created`, body: `It deploys once its ${n} input${n > 1 ? "s are" : " is"} filled in on the project's Variables tab.` }
        : { title: `Deploying ${res.service.name}` });
    } catch (e) {
      setError(describeError(e));
      setSending(false);
    }
  };

  const next = () => { if (block) return; if (step < last) setStep(step + 1); else submit(); };
  const noDockerfile = !!det && det.dockerfiles.length === 0;

  return (
    <Dialog title={`New service in ${project} / ${environment}`} onClose={onClose} footer={
      <>
        {step > 0 ? <button type="button" className="btn" onClick={() => setStep(step - 1)} disabled={sending}>Back</button>
          : <button type="button" className="btn" onClick={onClose}>Cancel</button>}
        <span style={{ flex: 1 }} />
        {block && step > 0 && <span className="muted" style={{ fontSize: 12 }}>{block}</span>}
        {step > 0 && (
          <button type="button" className="btn primary" disabled={!!block || sending} onClick={next}>
            {sending ? <><span className="spinner" /> Creating…</> : step < last ? "Next" : "Create and deploy"}
          </button>
        )}
      </>
    }>
      <ol className="stepper" aria-label="Steps">
        {steps.map((t, i) => (
          <li key={t} className={i === step ? "on" : i < step ? "done" : ""}>
            <button type="button" disabled={i > step || sending} onClick={() => setStep(i)}><span>{i + 1}</span>{t}</button>
          </li>
        ))}
      </ol>

      {at === "Source" && (
        <>
          <div className="choice-grid" role="radiogroup" aria-label="Service type">
            {SOURCES.map((c) => (
              <button key={c.id} type="button" role="radio" aria-checked={src === c.id} className={"choice" + (src === c.id ? " on" : "")} onClick={() => choose(c.id)}>
                <b>{c.title}</b><span>{c.sub}</span>
              </button>
            ))}
          </div>
          <div className="section-label" style={{ marginTop: 4 }}>Ready-made</div>
          <div className="preset-grid">
            {PRESETS.map((p) => (
              <button key={p.id} type="button" className={"choice sm" + (src === `preset:${p.id}` ? " on" : "")} onClick={() => choose(`preset:${p.id}`)}>
                <b>{p.title}</b><span>{p.sub}</span>
              </button>
            ))}
            {onTemplate && (
              <button type="button" className="choice sm" onClick={onTemplate}>
                <b>From a template…</b><span>Several services at once</span>
              </button>
            )}
          </div>
        </>
      )}

      {at === "Details" && src === "github" && (
        <>
          <div className="row">
            <label className="field" style={{ flex: 3 }}><span>Repository</span>
              <RepoPicker value={repo} onChange={setRepo} onPick={(r) => { setRepo(r.fullName); setBranch(r.defaultBranch); }} /></label>
            <label className="field" style={{ flex: 1 }}><span>Branch</span>
              <input className="input" value={branch} placeholder="main" onChange={(e) => setBranch(e.target.value)} /></label>
          </div>
          <Detected det={det} err={detErr} busy={detecting} />
          {det?.env?.length ? (
            <label className="check" style={{ alignItems: "flex-start" }}>
              <input type="checkbox" checked={useExample} onChange={(e) => setUseExample(e.target.checked)} style={{ marginTop: 3 }} />
              <span>
                Ask for the {det.env.length} variable{det.env.length > 1 ? "s" : ""} in {det.envFile} as project inputs
                <span className="muted" style={{ display: "block", fontSize: 12 }}>{det.env.map((h) => h.name).join(", ")}</span>
              </span>
            </label>
          ) : null}
          {det?.stack && (src === "github" || src === "static" || src === "worker") && (
            <div className="notice">
              <div className="notice-title">This repository describes its services in passify.json</div>
              <span className="muted" style={{ fontSize: 13 }}>
                Follow it and {environment} gets every service the file names, kept in step on each push. The file then manages {environment}: its services change in the file, not here.
                {" "}Create and deploy makes just this one service by hand instead.
              </span>
              <div>
                <button type="button" className="btn primary sm" onClick={async () => {
                  try {
                    await api.linkStack(project, environment, { repo: det.repo, branch: det.branch });
                    await qc.invalidateQueries({ queryKey: ["project", project] });
                    toast({ title: "Following passify.json", body: "Review and apply it above the services." });
                    onClose();
                  } catch (e) {
                    toast({ ...describeError(e), bad: true });
                  }
                }}>Follow passify.json</button>
              </div>
            </div>
          )}
          {det?.static && src === "github" && (
            <div className="muted" style={{ fontSize: 12 }}>
              This looks like a static site.{" "}
              <button type="button" className="link-btn" onClick={() => setSrc("static")}>Deploy it as a static site instead</button>: no container, instant rollbacks.
            </div>
          )}
          {(det || detErr) && <BuildFields det={det} builder={builder} setBuilder={setBuilder} dockerfile={dockerfile} setDockerfile={setDockerfile}
            target={target} setTarget={setTarget} buildCmd={buildCmd} setBuildCmd={setBuildCmd} noDockerfile={noDockerfile} />}
          {det && det.composeFiles.length > 0 && (
            <div className="muted" style={{ fontSize: 12 }}>
              This repository also has <span className="mono">{det.composeFiles[0]}</span>.{" "}
              <button type="button" className="link-btn" onClick={() => { setSrc("compose"); setComposeMode("repo"); }}>Deploy it as a compose stack instead</button>
            </div>
          )}
        </>
      )}

      {at === "Details" && src === "static" && (
        <>
          <div className="row">
            <label className="field" style={{ flex: 3 }}><span>Repository</span>
              <RepoPicker value={repo} onChange={setRepo} onPick={(r) => { setRepo(r.fullName); setBranch(r.defaultBranch); }} /></label>
            <label className="field" style={{ flex: 1 }}><span>Branch</span>
              <input className="input" value={branch} placeholder="main" onChange={(e) => setBranch(e.target.value)} /></label>
          </div>
          <Detected det={det} err={detErr} busy={detecting} />
          {det && !det.static && (
            <div className="muted" style={{ fontSize: 12, color: "var(--warn)" }}>
              This doesn't look like a static site{det.framework ? ` (${FRAMEWORK[det.framework] ?? det.framework})` : ""}. If it needs a server,{" "}
              <button type="button" className="link-btn" onClick={() => setSrc("github")}>deploy it as an app</button>.
            </div>
          )}
          {(det || detErr) && (
            <>
              <BuildFields det={det} builder={builder} setBuilder={setBuilder} dockerfile={dockerfile} setDockerfile={setDockerfile}
                target={target} setTarget={setTarget} buildCmd={buildCmd} setBuildCmd={setBuildCmd} noDockerfile={noDockerfile} site />
              <label className="field"><span>Output directory{builder === "dockerfile" ? "" : <span className="faint"> (optional)</span>}</span>
                <input className="input mono" value={output} placeholder={builder === "dockerfile" ? "/app/dist" : "detected, e.g. dist"} onChange={(e) => setOutput(e.target.value)} />
                <small>{builder === "dockerfile" ? "Where the built files are inside the image." : "Railpack finds it for Vite, Astro, CRA, Angular and plain HTML."}</small>
              </label>
            </>
          )}
        </>
      )}

      {at === "Details" && src === "worker" && (
        <>
          <div className="seg" role="tablist" aria-label="Worker source">
            <button type="button" className={workerFrom === "repo" ? "on" : ""} onClick={() => setWorkerFrom("repo")}>From a repository</button>
            <button type="button" className={workerFrom === "image" ? "on" : ""} onClick={() => setWorkerFrom("image")}>Docker image</button>
          </div>
          {workerFrom === "repo" ? (
            <>
              <div className="row">
                <label className="field" style={{ flex: 3 }}><span>Repository</span>
                  <RepoPicker value={repo} onChange={setRepo} onPick={(r) => { setRepo(r.fullName); setBranch(r.defaultBranch); }} /></label>
                <label className="field" style={{ flex: 1 }}><span>Branch</span>
                  <input className="input" value={branch} placeholder="main" onChange={(e) => setBranch(e.target.value)} /></label>
              </div>
              <Detected det={det} err={detErr} busy={detecting} />
              {(det || detErr) && <BuildFields det={det} builder={builder} setBuilder={setBuilder} dockerfile={dockerfile} setDockerfile={setDockerfile}
                target={target} setTarget={setTarget} buildCmd={buildCmd} setBuildCmd={setBuildCmd} noDockerfile={noDockerfile} />}
            </>
          ) : (
            <label className="field"><span>Image</span>
              <input className="input mono" value={image} autoFocus placeholder="ghcr.io/owner/worker:latest"
                onChange={(e) => { setImage(e.target.value); suggestName(e.target.value.split("/").pop()!.split(":")[0]); }} />
            </label>
          )}
          {(workerFrom === "image" || builder !== "dockerfile") && (
            <label className="field"><span>Start command <span className="faint">(optional)</span></span>
              <input className="input mono" value={startCmd} placeholder={workerFrom === "image" ? "the image's own command" : "detected, e.g. node worker.js"} onChange={(e) => setStartCmd(e.target.value)} />
              <small>A repository can hold the web app and the worker: make two services from it, each with its own start command.</small>
            </label>
          )}
        </>
      )}

      {at === "Details" && src === "image" && (
        <label className="field"><span>Image</span>
          <input className="input mono" value={image} autoFocus placeholder="ghcr.io/owner/app:latest"
            onChange={(e) => { setImage(e.target.value); suggestName(e.target.value.split("/").pop()!.split(":")[0]); }} />
          <small>Public images from any registry, and private ones from ghcr.io through the GitHub connection.</small>
        </label>
      )}

      {at === "Details" && src === "compose" && (
        <>
          <div className="seg" role="tablist" aria-label="Compose source">
            <button type="button" className={composeMode === "repo" ? "on" : ""} onClick={() => setComposeMode("repo")}>From a repository</button>
            <button type="button" className={composeMode === "inline" ? "on" : ""} onClick={() => setComposeMode("inline")}>Paste YAML</button>
          </div>
          {composeMode === "repo" ? (
            <>
              <div className="row">
                <label className="field" style={{ flex: 3 }}><span>Repository</span>
                  <RepoPicker value={repo} onChange={setRepo} onPick={(r) => { setRepo(r.fullName); setBranch(r.defaultBranch); }} /></label>
                <label className="field" style={{ flex: 1 }}><span>Branch</span>
                  <input className="input" value={branch} placeholder="main" onChange={(e) => setBranch(e.target.value)} /></label>
              </div>
              <Detected det={det} err={detErr} busy={detecting} />
              <label className="field"><span>Compose file</span>
                {det && det.composeFiles.length > 1 ? (
                  <select className="select" value={composePath} onChange={(e) => setComposePath(e.target.value)}>
                    {det.composeFiles.map((f) => <option key={f}>{f}</option>)}
                  </select>
                ) : <input className="input mono" value={composePath} onChange={(e) => setComposePath(e.target.value)} />}
                {det && det.composeFiles.length === 0 && <small style={{ color: "var(--warn)" }}>No compose file at the top of the repository. Enter its path if it's in a folder.</small>}
              </label>
            </>
          ) : (
            <label className="field"><span>docker-compose.yml</span>
              <textarea className="textarea mono code" rows={12} value={composeInline} autoFocus spellCheck={false}
                onChange={(e) => setComposeInline(e.target.value)} placeholder={"services:\n  web:\n    image: nginx:alpine"} />
              <small>Editable later on the service's Compose file tab.</small>
            </label>
          )}
        </>
      )}

      {at === "Settings" && (
        <>
          {preset && <div className="muted" style={{ fontSize: 13 }}><b style={{ color: "var(--text)" }}>{preset.title}</b> · <span className="mono">{preset.image}</span>{preset.volume ? <> · data kept in a volume at <span className="mono">{preset.volume}</span></> : ""}</div>}
          {src === "database" && (
            <>
              <div className="preset-grid">
                {(Object.keys(ENGINE_VERSIONS) as Engine[]).map((en) => (
                  <button key={en} type="button" className={"choice sm" + (engine === en ? " on" : "")}
                    onClick={() => { setEngine(en); setDbVersion(ENGINE_VERSIONS[en][0]); if (!name || name === "db" || name === "redis") suggestName(en === "redis" ? "redis" : "db"); }}>
                    <b>{ENGINE[en]}</b><span>{ENGINE_SUB[en]}</span>
                  </button>
                ))}
              </div>
              {engine === "postgres" && (
                <div className="preset-grid">
                  <button type="button" className={"choice sm" + (dbShared ? " on" : "")} onClick={() => setDbShared(true)}>
                    <b>Shared</b><span>A database and login of its own on the shared Postgres server. Light on memory; good for small apps</span>
                  </button>
                  <button type="button" className={"choice sm" + (!dbShared ? " on" : "")} onClick={() => setDbShared(false)}>
                    <b>Dedicated</b><span>Its own server and volume: own resources, version, limits and extra databases</span>
                  </button>
                </div>
              )}
              {engine === "postgres" && dbShared ? (
                <div className="muted" style={{ fontSize: 13, lineHeight: 1.55 }}>
                  Passify names the database and its login and generates a password. It shares the server's CPU, memory and restarts with other shared databases, and can't switch to dedicated later (create a dedicated one and restore a backup into it).
                  Other services connect with <span className="mono">{"${{"}{name || "db"}.url{"}}"}</span>.
                </div>
              ) : (
                <label className="field"><span>Version</span>
                  <select className="select" value={dbVersion} onChange={(e) => setDbVersion(e.target.value)}>
                    {ENGINE_VERSIONS[engine].map((v) => <option key={v} value={v}>{v.replace(/-alpine$/, "")}</option>)}
                  </select>
                  <small>A password is generated. Other services connect with <span className="mono">{"${{"}{name || "db"}.url{"}}"}</span>.</small>
                </label>
              )}
            </>
          )}
          {src === "bucket" && (
            <div className="preset-grid">
              <button type="button" className={"choice sm" + (bucketShared ? " on" : "")} onClick={() => setBucketShared(true)}>
                <b>Shared</b><span>A bucket and key of its own on the shared storage server. Light on memory; good for most apps</span>
              </button>
              <button type="button" className={"choice sm" + (!bucketShared ? " on" : "")} onClick={() => setBucketShared(false)}>
                <b>Dedicated</b><span>Its own server and volume: own resources and limits, on any server</span>
              </button>
            </div>
          )}
          {src === "bucket" && (
            <div className="muted" style={{ fontSize: 13, lineHeight: 1.55 }}>
              S3-compatible storage with one bucket and a generated access key. {bucketShared && "It can't switch to dedicated later. "}
              Other services connect with <span className="mono">{"${{"}{name || "files"}.endpoint{"}}"}</span>, <span className="mono">.bucket</span>, <span className="mono">.accessKeyId</span> and <span className="mono">.secretAccessKey</span>.
            </div>
          )}
          <label className="field"><span>Name</span>
            <input className="input" value={name} autoFocus placeholder={src === "database" ? "db" : src === "bucket" ? "files" : "web"}
              onChange={(e) => { setNameTouched(true); setName(slug(e.target.value)); }} />
            {src === "bucket" && bucketShared
              ? <small>The service's name in Passify. Passify names the bucket.</small>
              : src === "database" && engine === "postgres" && dbShared
              ? <small>The service's name in Passify. Apps reach the database through <span className="mono">{"${{"}{name || "name"}.url{"}}"}</span>.</small>
              : <small>Other services in {environment} reach it at <span className="mono">{name || "name"}</span>.</small>}
          </label>
          {remotes.length > 0 && !(src === "bucket" && bucketShared) && !(src === "database" && engine === "postgres" && dbShared) && (
            <label className="field"><span>Server</span>
              <select className="select" value={server} onChange={(e) => setServer(e.target.value)}>
                <option value="">{servers?.[0]?.name ?? "main"} (main)</option>
                {remotes.map((x) => <option key={x.id} value={x.name}>{x.name}{x.status === "online" ? "" : ` (${x.status})`}</option>)}
              </select>
              <small>Where it runs. Domains are still served by the main server; traffic reaches it over the mesh.</small>
            </label>
          )}

          {src === "bucket" && (
            <div className="row">
              <label className="field" style={{ flex: 3 }}><span>Public files at <span className="faint">(optional)</span></span>
                <input className="input" value={host} placeholder="cdn.example.com" onChange={(e) => setHost(e.target.value)} />
                <small>Anyone can read the bucket's files there. Leave empty to keep it private; the S3 API can get a domain later.</small>
                <DNSHint host={host} />
              </label>
              <label className="field" style={{ flex: 1 }}><span>Quota (GiB)</span>
                <input className="input mono" value={quota} inputMode="numeric" placeholder="none" onChange={(e) => setQuota(e.target.value.replace(/\D/g, ""))} /></label>
            </div>
          )}
          {src !== "database" && src !== "bucket" && src !== "worker" && (!preset || preset.port) && (
            <div className="row">
              <label className="field" style={{ flex: 3 }}><span>Domain <span className="faint">(optional)</span></span>
                <input className="input" value={host} placeholder={`${name || (src === "static" ? "site" : "app")}.example.com`} onChange={(e) => setHost(e.target.value)} />
                <DNSHint host={host} />
              </label>
              {src === "compose" && (
                <label className="field" style={{ flex: 1 }}><span>Service</span>
                  <input className="input mono" value={composeTarget} placeholder="web" onChange={(e) => setComposeTarget(e.target.value)} /></label>
              )}
              {src !== "static" && <label className="field" style={{ flex: 1 }}><span>Port</span>
                <input className="input mono" value={port} inputMode="numeric" placeholder="3000" onChange={(e) => setPort(e.target.value.replace(/\D/g, ""))} />
                {det?.port && src === "github" && String(det.port) === port && <small>From the {det.dockerfiles.length ? "Dockerfile" : FRAMEWORK[det.framework ?? ""] ?? "project"}</small>}
                {src === "github" && builder !== "dockerfile" && noDockerfile && <small>Railpack apps get it as <span className="mono">PORT</span>.</small>}
              </label>}
            </div>
          )}

          {src !== "database" && src !== "bucket" && (
            <div className="field"><span>Variables <span className="faint">(optional)</span></span>
              <EnvEditor value={env} onChange={setEnv} />
            </div>
          )}

          {fromRepo && (
            <label className="check">
              <input type="checkbox" checked={autoDeploy} onChange={(e) => setAutoDeploy(e.target.checked)} />
              Deploy automatically when {branch || "main"} changes
            </label>
          )}
        </>
      )}

      {error && (
        <div className="error-box" style={{ whiteSpace: "pre-line" }}>
          <b>{error.title}</b>
          {error.body && <div style={{ marginTop: 4 }}>{error.body}</div>}
        </div>
      )}
    </Dialog>
  );
}

// BuildFields: how a repository is built. Without a Dockerfile, Railpack.
function BuildFields({ det, builder, setBuilder, dockerfile, setDockerfile, target, setTarget, buildCmd, setBuildCmd, noDockerfile, site }: {
  det: Detection | null; builder: "" | "dockerfile" | "railpack"; setBuilder: (b: "" | "dockerfile" | "railpack") => void;
  dockerfile: string; setDockerfile: (v: string) => void; target: string; setTarget: (v: string) => void;
  buildCmd: string; setBuildCmd: (v: string) => void; noDockerfile: boolean; site?: boolean;
}) {
  const railpack = builder === "railpack" || (builder === "" && (noDockerfile || !det));
  return (
    <>
      <div className="row">
        <label className="field" style={{ flex: 2 }}><span>Build with</span>
          <select className="select" value={builder} onChange={(e) => setBuilder(e.target.value as "" | "dockerfile" | "railpack")}>
            <option value="">{!det ? "Auto: Dockerfile if there is one, else Railpack" : noDockerfile ? "Railpack (no Dockerfile here)" : `Dockerfile (${det.dockerfiles[0]})`}</option>
            {(!det || !noDockerfile) && <option value="railpack">{det ? "Railpack, ignoring the Dockerfile" : "Railpack"}</option>}
            <option value="dockerfile">{det && noDockerfile ? "A Dockerfile in a folder" : "Dockerfile"}</option>
          </select>
          {railpack && <small>Railpack detects the language{det?.framework ? ` (${FRAMEWORK[det.framework] ?? det.framework})` : ""}, installs it and builds{site ? " the site" : ""}. No Dockerfile needed.</small>}
        </label>
        {railpack ? (
          <label className="field" style={{ flex: 2 }}><span>Build command <span className="faint">(optional)</span></span>
            <input className="input mono" value={buildCmd} placeholder="detected, e.g. npm run build" onChange={(e) => setBuildCmd(e.target.value)} /></label>
        ) : (
          <label className="field" style={{ flex: 2 }}><span>Dockerfile</span>
            {det && det.dockerfiles.length > 1 ? (
              <select className="select" value={dockerfile} onChange={(e) => setDockerfile(e.target.value)}>
                {det.dockerfiles.map((f) => <option key={f}>{f}</option>)}
              </select>
            ) : <input className="input mono" value={dockerfile} onChange={(e) => setDockerfile(e.target.value)} />}
          </label>
        )}
        {!railpack && !site && (
          <label className="field"><span>Build stage <span className="faint">(optional)</span></span>
            {det?.stages?.length ? (
              <select className="select" value={target} onChange={(e) => setTarget(e.target.value)}>
                <option value="">Last stage</option>
                {det.stages.map((st) => <option key={st}>{st}</option>)}
              </select>
            ) : <input className="input mono" value={target} placeholder="—" onChange={(e) => setTarget(e.target.value)} />}
          </label>
        )}
      </div>
    </>
  );
}

function Detected({ det, err, busy }: { det: Detection | null; err: string | null; busy: boolean }) {
  if (busy) return <div className="detect muted"><span className="spinner" /> Looking at the repository…</div>;
  if (err) return <div className="detect" style={{ color: "var(--warn)" }}>Couldn't read the repository: {err}. You can still fill in the details.</div>;
  if (!det) return null;
  const bits = [
    det.private ? "private" : "public",
    det.framework && (FRAMEWORK[det.framework] + (det.framework === "nextjs" && det.standalone ? " (standalone)" : "")),
    det.dockerfiles.length ? `${det.dockerfiles.length === 1 ? det.dockerfiles[0] : `${det.dockerfiles.length} Dockerfiles`}` : "no Dockerfile: Railpack",
    det.composeFiles.length ? det.composeFiles.join(", ") : "",
    det.port ? `port ${det.port}` : "",
  ].filter(Boolean);
  return (
    <div className="detect">
      <span className="detect-label">Found</span>
      {bits.map((b) => <span key={b} className="pill idle" style={{ height: 22 }}>{b}</span>)}
    </div>
  );
}
