import { useEffect, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { api, type Detection, type Engine, type Service, type Spec } from "./api";
import { describeError, Dialog, ENGINE, useToast } from "./ui";
import { DNSHint } from "./dns";
import { RepoPicker } from "./repoPicker";
import { EnvEditor } from "./envEditor";

export { parseEnv } from "./envEditor";

// ---------- what can be made ----------
type Source = "github" | "image" | "compose" | "database" | `preset:${string}`;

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
  { id: "github", title: "GitHub repository", sub: "Built from its Dockerfile, redeployed on push" },
  { id: "image", title: "Docker image", sub: "Run a published image as it is" },
  { id: "compose", title: "Compose stack", sub: "Several containers from one compose file" },
  { id: "database", title: "Database", sub: "Postgres, MySQL, MariaDB, MongoDB or Redis, with a volume and a generated password" },
];

// Image tags offered per engine, newest first.
const ENGINE_VERSIONS: Record<Engine, string[]> = {
  postgres: ["18-alpine", "17-alpine", "16-alpine"],
  mysql: ["8.4", "9"],
  mariadb: ["11", "10.11"],
  mongo: ["8.0", "7.0"],
  redis: ["8-alpine", "7-alpine"],
};
const ENGINE_SUB: Record<Engine, string> = {
  postgres: "Extra databases, pg_dump backups",
  mysql: "Extra databases, mysqldump backups",
  mariadb: "Extra databases, dump backups",
  mongo: "Extra databases, mongodump backups",
  redis: "Cache and queues, with persistence",
};

const FRAMEWORK: Record<string, string> = {
  nextjs: "Next.js", nuxt: "Nuxt", sveltekit: "SvelteKit", astro: "Astro", remix: "React Router", vite: "Vite",
  node: "Node.js", go: "Go", python: "Python", static: "Static site",
};

// Starting points for repositories without a Dockerfile. Passify builds
// Dockerfiles; these are offered to copy into the repository.
const DOCKERFILES: Record<string, string> = {
  nextjs: `FROM node:22-alpine AS deps
WORKDIR /app
COPY package.json package-lock.json* pnpm-lock.yaml* ./
RUN corepack enable && (pnpm i --frozen-lockfile || npm ci)

FROM node:22-alpine AS build
WORKDIR /app
COPY --from=deps /app/node_modules ./node_modules
COPY . .
RUN npm run build

# Needs output: "standalone" in next.config
FROM node:22-alpine
WORKDIR /app
ENV NODE_ENV=production PORT=3000 HOSTNAME=0.0.0.0
COPY --from=build /app/.next/standalone ./
COPY --from=build /app/.next/static ./.next/static
COPY --from=build /app/public ./public
EXPOSE 3000
CMD ["node", "server.js"]
`,
  node: `FROM node:22-alpine
WORKDIR /app
COPY package.json package-lock.json* ./
RUN npm ci --omit=dev
COPY . .
EXPOSE 3000
CMD ["npm", "start"]
`,
  vite: `FROM node:22-alpine AS build
WORKDIR /app
COPY package.json package-lock.json* ./
RUN npm ci
COPY . .
RUN npm run build

FROM caddy:2-alpine
COPY --from=build /app/dist /srv
EXPOSE 80
CMD ["caddy", "file-server", "--root", "/srv", "--listen", ":80"]
`,
  static: `FROM caddy:2-alpine
COPY . /srv
EXPOSE 80
CMD ["caddy", "file-server", "--root", "/srv", "--listen", ":80"]
`,
  go: `FROM golang:1.25-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -o /app .

FROM alpine:3
COPY --from=build /app /app
EXPOSE 8080
CMD ["/app"]
`,
  python: `FROM python:3.13-slim
WORKDIR /app
COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt
COPY . .
EXPOSE 8000
CMD ["python", "-m", "uvicorn", "main:app", "--host", "0.0.0.0", "--port", "8000"]
`,
};

const slug = (v: string) => v.toLowerCase().replace(/[^a-z0-9-]/g, "-").replace(/-+/g, "-").replace(/^-|-$/g, "").slice(0, 40);
const isLocal = (h: string) => /(^|\.)localhost$/.test(h.trim());

// ---------- dialog ----------
export function NewServiceDialog({ project, environment, onClose, onCreated }: {
  project: string; environment: string; onClose: () => void; onCreated: (s: Service) => void;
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
  const [target, setTarget] = useState("");
  const [image, setImage] = useState("");
  const [engine, setEngine] = useState<Engine>("postgres");
  const [dbVersion, setDbVersion] = useState(ENGINE_VERSIONS.postgres[0]);
  const [composeMode, setComposeMode] = useState<"repo" | "inline">("repo");
  const [composePath, setComposePath] = useState("docker-compose.yml");
  const [composeInline, setComposeInline] = useState("");

  // settings
  const [name, setName] = useState("");
  const [nameTouched, setNameTouched] = useState(false);
  const [host, setHost] = useState("");
  const [port, setPort] = useState("");
  const [composeTarget, setComposeTarget] = useState("");
  const [env, setEnv] = useState<Record<string, string>>({});
  const [autoDeploy, setAutoDeploy] = useState(true);
  const [sending, setSending] = useState(false);
  const [error, setError] = useState<{ title: string; body?: string } | null>(null);
  const [copied, setCopied] = useState(false);

  const preset = src?.startsWith("preset:") ? PRESETS.find((p) => `preset:${p.id}` === src) : undefined;
  const fromRepo = src === "github" || (src === "compose" && composeMode === "repo");
  const steps = ["Source", ...(src === "database" || preset ? [] : ["Details"]), "Settings"];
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
    const kind = src === "database" ? "database" : src === "compose" ? "compose" : "app";
    const sp: Spec = { kind };
    if (Object.keys(env).length) sp.env = env;
    if (fromRepo) { sp.git = { repo: repo.trim(), branch: branch.trim() || "main" }; sp.autoDeploy = autoDeploy; }
    if (src === "github") sp.build = { dockerfile: dockerfile.trim() || "Dockerfile", ...(target.trim() ? { target: target.trim() } : {}) };
    if (src === "image") sp.image = image.trim();
    if (src === "database") sp.database = { engine, version: dbVersion };
    if (src === "compose") sp.compose = composeMode === "repo" ? { path: composePath.trim() } : { inline: composeInline };
    if (host.trim() && src !== "database") {
      sp.domains = [{
        host: host.trim().toLowerCase(), port: Number(port) || 80,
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
      if (src === "github" && det && det.dockerfiles.length === 0 && dockerfile === "Dockerfile") return "This repository has no Dockerfile yet";
      if (src === "image" && !image.trim()) return "Enter an image";
      if (src === "compose" && composeMode === "inline" && !composeInline.trim()) return "Paste a compose file";
      return "";
    }
    if (!name) return "Name the service";
    if (host.trim() && !port && src !== "compose") return "Which port does it listen on?";
    return "";
  };
  const block = blocker();

  const submit = async () => {
    if (sending || block) return;
    setSending(true);
    setError(null);
    try {
      const sp = build();
      // Variables the repository's .env.example lists become required
      // project inputs the service references, filled in once for all.
      let inputs: Record<string, string> | undefined;
      if (src === "github" && useExample && det?.env?.length) {
        inputs = {};
        sp.env = { ...(sp.env ?? {}) };
        for (const h of det.env) {
          if (h.name in sp.env) continue;
          sp.env[h.name] = `\${{env.${h.name}}}`;
          inputs[h.name] = h.description ?? "";
        }
      }
      const res = await api.createService({ project, environment, name, spec: sp, deploy: true, inputs });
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
  const noDockerfile = src === "github" && det && det.dockerfiles.length === 0;
  const starter = det?.framework ? DOCKERFILES[det.framework] ?? (det.framework.match(/nuxt|sveltekit|astro|remix/) ? DOCKERFILES.node : undefined) : undefined;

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
          {noDockerfile && (
            <div className="notice">
              <div className="notice-title">No Dockerfile in {det.repo}</div>
              <div style={{ fontSize: 13 }}>
                Passify builds apps from a Dockerfile. {starter ? <>Add this one{det.framework === "nextjs" && !det.standalone ? <>, and set <span className="mono">output: "standalone"</span> in next.config</> : ""}, push, and come back:</> : "Add one to the repository and push, or enter its path if it lives in a folder:"}
              </div>
              {starter && (
                <div style={{ position: "relative" }}>
                  <pre className="diff code" style={{ maxHeight: 220, overflow: "auto", margin: 0, whiteSpace: "pre" }}>{starter}</pre>
                  <button type="button" className="btn sm" style={{ position: "absolute", top: 8, right: 8 }}
                    onClick={() => navigator.clipboard.writeText(starter).then(() => { setCopied(true); setTimeout(() => setCopied(false), 1500); })}>
                    {copied ? "Copied" : "Copy"}
                  </button>
                </div>
              )}
            </div>
          )}
          {(det || detErr) && (
            <div className="row">
              <label className="field" style={{ flex: 2 }}><span>Dockerfile</span>
                {det && det.dockerfiles.length > 1 ? (
                  <select className="select" value={dockerfile} onChange={(e) => setDockerfile(e.target.value)}>
                    {det.dockerfiles.map((f) => <option key={f}>{f}</option>)}
                  </select>
                ) : <input className="input mono" value={dockerfile} onChange={(e) => setDockerfile(e.target.value)} />}
              </label>
              <label className="field"><span>Build stage <span className="faint">(optional)</span></span>
                {det?.stages?.length ? (
                  <select className="select" value={target} onChange={(e) => setTarget(e.target.value)}>
                    <option value="">Last stage</option>
                    {det.stages.map((st) => <option key={st}>{st}</option>)}
                  </select>
                ) : <input className="input mono" value={target} placeholder="—" onChange={(e) => setTarget(e.target.value)} />}
              </label>
            </div>
          )}
          {det && det.composeFiles.length > 0 && (
            <div className="muted" style={{ fontSize: 12 }}>
              This repository also has <span className="mono">{det.composeFiles[0]}</span>.{" "}
              <button type="button" className="link-btn" onClick={() => { setSrc("compose"); setComposeMode("repo"); }}>Deploy it as a compose stack instead</button>
            </div>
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
              <label className="field"><span>Version</span>
                <select className="select" value={dbVersion} onChange={(e) => setDbVersion(e.target.value)}>
                  {ENGINE_VERSIONS[engine].map((v) => <option key={v} value={v}>{v.replace(/-alpine$/, "")}</option>)}
                </select>
                <small>A password is generated. Other services connect with <span className="mono">{"${{"}{name || "db"}.url{"}}"}</span>.</small>
              </label>
            </>
          )}
          <label className="field"><span>Name</span>
            <input className="input" value={name} autoFocus placeholder={src === "database" ? "db" : "web"}
              onChange={(e) => { setNameTouched(true); setName(slug(e.target.value)); }} />
            <small>Other services in {environment} reach it at <span className="mono">{name || "name"}</span>.</small>
          </label>

          {src !== "database" && (!preset || preset.port) && (
            <div className="row">
              <label className="field" style={{ flex: 3 }}><span>Domain <span className="faint">(optional)</span></span>
                <input className="input" value={host} placeholder={`${name || "app"}.example.com`} onChange={(e) => setHost(e.target.value)} />
                <DNSHint host={host} />
              </label>
              {src === "compose" && (
                <label className="field" style={{ flex: 1 }}><span>Service</span>
                  <input className="input mono" value={composeTarget} placeholder="web" onChange={(e) => setComposeTarget(e.target.value)} /></label>
              )}
              <label className="field" style={{ flex: 1 }}><span>Port</span>
                <input className="input mono" value={port} inputMode="numeric" placeholder="3000" onChange={(e) => setPort(e.target.value.replace(/\D/g, ""))} />
                {det?.port && src === "github" && String(det.port) === port && <small>From the {det.dockerfiles.length ? "Dockerfile" : FRAMEWORK[det.framework ?? ""] ?? "project"}</small>}
              </label>
            </div>
          )}

          {src !== "database" && (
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

function Detected({ det, err, busy }: { det: Detection | null; err: string | null; busy: boolean }) {
  if (busy) return <div className="detect muted"><span className="spinner" /> Looking at the repository…</div>;
  if (err) return <div className="detect" style={{ color: "var(--warn)" }}>Couldn't read the repository: {err}. You can still fill in the details.</div>;
  if (!det) return null;
  const bits = [
    det.private ? "private" : "public",
    det.framework && (FRAMEWORK[det.framework] + (det.framework === "nextjs" && det.standalone ? " (standalone)" : "")),
    det.dockerfiles.length ? `${det.dockerfiles.length === 1 ? det.dockerfiles[0] : `${det.dockerfiles.length} Dockerfiles`}` : "no Dockerfile",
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
