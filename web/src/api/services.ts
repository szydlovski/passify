import { call, ApiError } from "./client";
import type { Kind, Spec, CronJob } from "./spec";
import type { UpdateRecord, HistoryLine } from "./system";

export interface JobView extends CronJob { next?: string; running?: string; last: Operation[]; deployed: boolean }
export interface Environment { id: string; projectId: string; name: string; createdAt: string; baseEnvironmentId?: string; preview?: Preview; stack?: Stack }

export interface Stack {
  repo: string; branch?: string; path?: string; auto: boolean;
  syncedAt?: string; sha?: string; error?: string; managed?: Record<string, string[]>;
}

export interface StackChange { service: string; action: "create" | "update" | "unchanged" | "error"; fields?: string[]; plan?: Plan; error?: string }
export interface StackInput { name: string; description?: string; generate?: boolean; set: boolean }

export interface StackPlan {
  source: { repo?: string; branch?: string; path: string; sha?: string };
  changes: StackChange[]; inputs: StackInput[]; unmanaged: string[]; problems?: string[];
}

export interface StackApply { plan: StackPlan; deploying: string[]; waiting?: Record<string, string[]> }
export interface TemplateInput { description?: string; generate?: boolean }

export interface Template {
  id: string; name: string; description: string; builtIn: boolean;
  inputs: Record<string, TemplateInput | string>; services: { name: string; kind: string; source: string }[]; file: unknown;
}

// A pull request preview: an environment cloned from the project's base
// environment, named pr-<number>.
export interface Preview {
  repo: string; number: number; title?: string; branch: string; sha?: string; url?: string; author?: string;
  state: "deploying" | "ready" | "failed" | "sleeping" | "waking" | "removing" | "removed" | "limit";
  message?: string; mainUrl?: string; createdAt: string; updatedAt: string; expiresAt?: string; built?: string[];
}

export interface PreviewSettings {
  enabled: boolean; base: string; database: "empty" | "backup"; seedService?: string; seedCommand?: string;
  ttlHours: number; max: number; sleepMinutes: number; protection: "signin" | "password" | "none"; password?: string;
  secrets?: "omit" | "copy"; overrides?: Record<string, string>;
}

export interface PreviewService { id: string; name: string; kind: string; state: string; urls?: string[]; built: boolean; activeOperationId?: string; image?: string; branch?: string }

export interface Previews {
  settings: PreviewSettings; passwordSet: boolean; repos: string[]; platformDomain: string; panelDomain: string;
  access?: { ready: boolean; missing?: string[]; settingsUrl?: string; error?: string };
  previews: { environment: Environment & { preview: Preview }; services: PreviewService[]; lastRequest?: string }[];
}

export interface CloneResult { environment: Environment; services: { id: string; name: string }[]; hosts: Record<string, string>; dropped?: string[] }
export interface Project { id: string; name: string; createdAt: string; environments: Environment[] }
export interface Status { state: string; health?: string; container?: string; running: number; total: number }

export interface Service {
  id: string;
  environmentId: string;
  projectId: string;
  project: string;
  environment: string;
  name: string;
  kind: Kind;
  revision: number;
  deployedRevision: number;
  liveImage?: string;
  desired: "running" | "stopped";
  createdAt: string;
  updatedAt: string;
  spec?: Spec;
  status: Status;
  activeOperationId?: string;
  pendingChanges: boolean;
  urls?: string[];
  connection?: string;
}

export interface Step { name: string; state: "pending" | "running" | "done" | "failed" | "skipped"; startedAt?: string; finishedAt?: string }

export interface Operation {
  id: string;
  serviceId: string;
  projectId: string;
  target: string;
  kind: string;
  state: "queued" | "running" | "succeeded" | "failed";
  steps: Step[];
  error?: string;
  actor: string;
  revision?: number;
  image?: string;
  // output: the last lines a failed deploy's new container printed before
  // it was removed; dismissedAt: someone has seen the failure.
  output?: string[];
  dismissedAt?: string;
  createdAt: string;
  startedAt?: string;
  finishedAt?: string;
}

// UploadSlot: a single-use address that takes a folder as .tar.gz and deploys it.
export interface UploadSlot { url: string; method: string; expiresAt: string; service: string }

export interface LogLine { seq: number; ts: string; line: string }
export interface Change { path: string; from?: string; to?: string; op: "add" | "remove" | "change" }

export interface ActivityItem {
  serviceId: string; service: string; environment: string; revision: number; actor: string; createdAt: string;
  created: boolean; summary: string; changes: Change[]; deployed: boolean; kind?: "service" | "variables";
}

export interface Plan { changes: Change[]; effect: "none" | "routes" | "redeploy" | "rebuild"; summary: string; warnings?: string[] }
export interface Revision { revision: number; actor: string; createdAt: string; image?: string; instant?: boolean }

// A successful deploy and what it put live; instant: its build is still on
// the server, so going back to it skips fetching and building.
export interface Deployment extends Operation { commit?: string; live: boolean; instant: boolean }

export interface GitHubInstallation { id: number; account: string; type: string; allRepos: boolean; manageUrl: string; suspended: boolean }

export interface GitHubInfo {
  connected: boolean; slug?: string; name?: string; htmlUrl?: string; owner?: string; installUrl?: string;
  webhooks: boolean; hook?: GitHubHook; installations: GitHubInstallation[]; error?: string;
}

export interface GitHubHook {
  url: string; push: boolean; settingsUrl: string; eventsUrl: string; error?: string;
  lastDelivery?: { at: string; event: string; statusCode: number; status: string };
}

export interface GitHubRepo { fullName: string; private: boolean; defaultBranch: string; pushedAt: string }
export interface EnvHint { name: string; example?: string; description?: string }
export interface VarCell { set: boolean; fingerprint?: string; usedBy?: string[] }
export interface VarRow { name: string; input: boolean; description?: string; cells: Record<string, VarCell> }
export interface NeededInput { environment: string; name: string; description?: string; usedBy?: string[] }
export interface ProjectVars { environments: string[]; variables: VarRow[]; needed: NeededInput[] }
export interface VarPlace { environment: string; service?: string }

export interface TransferBody {
  mode: "copy" | "move" | "promote" | "link"; from: VarPlace; to: VarPlace;
  names?: string[]; rename?: string; overwrite?: boolean; namesOnly?: boolean;
}

export interface TransferResult { done: string[]; skipped?: Record<string, string> }

export interface Detection {
  repo: string; branch: string; defaultBranch?: string; private: boolean; dockerfiles: string[]; composeFiles: string[];
  framework?: string; port?: number; stages?: string[]; standalone?: boolean;
  builder: "dockerfile" | "railpack"; static?: boolean;
  envFile?: string; env?: EnvHint[]; stack?: boolean;
}

export interface ContainerStats {
  name: string; service?: string; running: boolean; cpu: number; cpus: number; memory: number; memLimit: number;
  blockRead: number; blockWrite: number; netRx: number; netTx: number; pids: number;
}

export interface EnvVars { environmentId: string; revision: number; vars: Record<string, string>; actor?: string; updatedAt?: string; usedBy: Record<string, string[]> }
export interface VarRef { var: string; ref: string; ok: boolean; err?: string }
export const ref = (s: Pick<Service, "project" | "environment" | "name">) => `${s.project}.${s.environment}.${s.name}`;

// tailLogs returns a service's last lines of output, without following.
export async function tailLogs(id: string, tail: number): Promise<string> {
  const res = await fetch(`/api/v1/services/${id}/logs?tail=${tail}`);
  if (!res.ok) return "";
  return res.text();
}

// streamLogs follows a service's container output until aborted.
export async function streamLogs(id: string, tail: number, onChunk: (text: string) => void, signal: AbortSignal) {
  const res = await fetch(`/api/v1/services/${id}/logs?tail=${tail}&follow=1`, { signal });
  if (!res.ok) {
    const data = await res.json().catch(() => null);
    throw new ApiError(res.status, data?.error?.code ?? "http", data?.error?.message ?? res.statusText, data?.error?.hint);
  }
  const reader = res.body!.pipeThrough(new TextDecoderStream()).getReader();
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return;
    onChunk(value);
  }
}

export const servicesApi = {
  logHistory: (id: string, q: string, since: string) =>
    call<{ lines: HistoryLine[] }>("GET", `/services/${id}/logs/history?` + new URLSearchParams({ q, since, limit: "1000" }).toString()),
  projects: () => call<Project[]>("GET", "/projects"),
  project: (name: string) => call<{ project: Project; services: Service[] }>("GET", `/projects/${name}`),
  createProject: (name: string) => call<Project>("POST", "/projects", { name }),
  stack: (project: string, env: string) => call<{ environment: string; stack: Stack | null }>("GET", `/projects/${project}/environments/${env}/stack`),
  linkStack: (project: string, env: string, body: { repo: string; branch?: string; path?: string; auto?: boolean }) =>
    call<{ environment: string; stack: Stack | null }>("PUT", `/projects/${project}/environments/${env}/stack`, body),
  planStack: (project: string, env: string, body: { file?: string } = {}) => call<StackPlan>("POST", `/projects/${project}/environments/${env}/stack/plan`, body),
  applyStack: (project: string, env: string, body: { file?: string; values?: Record<string, string>; deploy?: boolean } = {}) =>
    call<StackApply>("POST", `/projects/${project}/environments/${env}/stack/apply`, body, true),
  exportStack: (project: string, env: string) => call<{ text: string; notes: string[] }>("GET", `/projects/${project}/environments/${env}/stack/export`),
  templates: () => call<Template[]>("GET", "/templates"),
  saveTemplate: (file: string, id?: string) => call<Template>("POST", "/templates", { file, id }),
  deleteTemplate: (id: string) => call<void>("DELETE", `/templates/${encodeURIComponent(id)}`),
  useTemplate: (id: string, body: { project: string; environment?: string; values?: Record<string, string>; repo?: string; branch?: string }) =>
    call<{ project: string; environment: string; created: boolean; services: string[]; deploying: string[]; waiting?: Record<string, string[]> }>(
      "POST", `/templates/${encodeURIComponent(id)}/use`, body, true),
  activity: (project: string) => call<ActivityItem[]>("GET", `/projects/${project}/activity`),
  envVars: (project: string, env: string) => call<EnvVars>("GET", `/projects/${project}/environments/${env}/variables`),
  putEnvVars: (project: string, env: string, vars: Record<string, string>, revision: number) =>
    call<{ variables: EnvVars; redeploy: string[] }>("PUT", `/projects/${project}/environments/${env}/variables`, { vars, revision }),
  references: (id: string) => call<VarRef[]>("GET", `/services/${id}/references`),
  projectVars: (project: string) => call<ProjectVars>("GET", `/projects/${project}/variables`),
  setProjectVars: (project: string, values: Record<string, Record<string, string>>, unset?: Record<string, string[]>, generate?: Record<string, Record<string, string>>) =>
    call<{ variables: ProjectVars; redeploy: string[] }>("PUT", `/projects/${project}/variables`, { values, unset, generate }),
  transferVars: (project: string, body: TransferBody) =>
    call<{ result: TransferResult; variables: ProjectVars }>("POST", `/projects/${project}/variables/transfer`, body),
  putInput: (project: string, name: string, description: string) =>
    call<{ variables: ProjectVars }>("PUT", `/projects/${project}/inputs/${encodeURIComponent(name)}`, { description }),
  deleteInput: (project: string, name: string) =>
    call<{ variables: ProjectVars }>("DELETE", `/projects/${project}/inputs/${encodeURIComponent(name)}`),
  updatePassify: async (file: File, older = false) => {
    const res = await fetch("/api/v1/system/update" + (older ? "?older=1" : ""), { method: "POST", headers: { "Content-Type": "application/octet-stream" }, body: file });
    const data = await res.json().catch(() => null);
    if (!res.ok) {
      const e = data?.error ?? {};
      throw new ApiError(res.status, e.code ?? "http_" + res.status, e.message ?? res.statusText, e.hint);
    }
    return data as UpdateRecord;
  },
  createEnvironment: (project: string, name: string) => call<Environment>("POST", `/projects/${project}/environments`, { name }),
  cloneEnvironment: (project: string, body: { name: string; from: string; overrides?: Record<string, string>; deploy: boolean }) =>
    call<CloneResult>("POST", `/projects/${project}/environments`, body),
  deleteEnvironment: (project: string, env: string, purge: boolean, force = false) =>
    call<void>("DELETE", `/projects/${project}/environments/${env}?purge=${purge ? 1 : 0}&force=${force ? 1 : 0}`),
  deleteProject: (project: string, purge: boolean, force = false) =>
    call<void>("DELETE", `/projects/${project}?services=1&purge=${purge ? 1 : 0}&force=${force ? 1 : 0}`),
  previews: (project: string, access = true) => call<Previews>("GET", `/projects/${project}/previews${access ? "" : "?access=0"}`),
  setPreviews: (project: string, body: PreviewSettings) => call<Previews>("PUT", `/projects/${project}/previews`, body),
  createPreview: (project: string, number: number, repo?: string) => call<{ queued: string }>("POST", `/projects/${project}/previews`, { number, repo }),
  deletePreview: (project: string, number: number) => call<unknown>("DELETE", `/projects/${project}/previews/${number}`),
  wakePreview: (project: string, number: number) => call<unknown>("POST", `/projects/${project}/previews/${number}/wake`),
  sleepPreview: (project: string, number: number) => call<unknown>("POST", `/projects/${project}/previews/${number}/sleep`),
  services: () => call<Service[]>("GET", "/services"),
  service: (id: string) => call<Service>("GET", `/services/${id}`),
  jobs: (id: string) => call<{ jobs: JobView[]; timezone: string; zoneOffset: string }>("GET", `/services/${id}/jobs`),
  runJob: (id: string, job: string) => call<Operation>("POST", `/services/${id}/jobs/${encodeURIComponent(job)}/run`, undefined, true),
  createService: (body: { project: string; environment: string; name: string; spec: Spec; deploy: boolean; inputs?: Record<string, string>; ignoreStackFile?: boolean }) =>
    call<{ service: Service; operation?: Operation; missingInputs?: string[] }>("POST", "/services", body, true),
  createUploadService: (body: { project: string; environment: string; name: string; spec: Spec; upload: true }) =>
    call<{ service: Service; upload: UploadSlot }>("POST", "/services", { ...body, deploy: false }, true),
  uploadUrl: (id: string) => call<UploadSlot>("POST", `/services/${id}/upload-url`, {}),
  plan: (id: string, spec: Spec) => call<Plan>("POST", `/services/${id}/plan`, { spec }),
  putSpec: (id: string, spec: Spec, revision: number, deploy: boolean) =>
    call<{ plan: Plan; service: Service; operation?: Operation }>("PUT", `/services/${id}/spec${deploy ? "?deploy=1" : ""}`, { spec, revision }, true),
  github: () => call<GitHubInfo>("GET", "/github"),
  githubFresh: () => call<GitHubInfo>("GET", "/github?fresh=1"),
  githubWebhook: (publicUrl = "") => call<GitHubInfo>("PUT", "/github/webhook", { publicUrl }),
  githubManifest: (body: { origin: string; name: string; org: string; publicUrl: string; shared: boolean }) =>
    call<{ action: string; manifest: string }>("POST", "/github/manifest", body),
  githubConnect: (code: string, state: string) => call<GitHubInfo>("POST", "/github/connect", { code, state }),
  githubRepos: () => call<GitHubRepo[]>("GET", "/github/repos"),
  githubDisconnect: () => call<void>("DELETE", "/github"),
  composeFile: (id: string) => call<{ source: "inline" | "repo"; path: string; content: string; commit?: string }>("GET", `/services/${id}/compose`),
  revisions: (id: string) => call<{ current: number; deployed: number; revisions: Revision[] }>("GET", `/services/${id}/revisions`),
  action: (id: string, action: "deploy" | "stop" | "start" | "restart") => call<Operation>("POST", `/services/${id}/${action}`, undefined, true),
  detect: (repo: string, branch = "") => call<Detection>("GET", `/github/detect?repo=${encodeURIComponent(repo)}&branch=${encodeURIComponent(branch)}`),
  rebuild: (id: string) => call<Operation>("POST", `/services/${id}/deploy?rebuild=1`, undefined, true),
  stats: (id: string) => call<{ at: string; containers: ContainerStats[] }>("GET", `/services/${id}/stats`),
  containers: (id: string) => call<string[]>("GET", `/services/${id}/containers`),
  renameService: (id: string, name: string) =>
    call<{ service: string; previous?: string; operation?: Operation }>("POST", `/services/${id}/rename`, { name }),
  rollback: (id: string, to: { revision?: number; deployment?: string }) => call<Operation>("POST", `/services/${id}/rollback`, to, true),
  deployments: (id: string) => call<{ deployments: Deployment[] }>("GET", `/services/${id}/deployments`),
  deleteService: (id: string, purge: boolean, force = false) =>
    call<Operation>("DELETE", `/services/${id}?purge=${purge ? 1 : 0}&force=${force ? 1 : 0}`, undefined, true),
  operations: (q: { service?: string; project?: string; state?: string; limit?: number; offset?: number } = {}) => {
    const p = new URLSearchParams();
    if (q.state) p.set("state", q.state);
    if (q.service) p.set("service", q.service);
    if (q.project) p.set("project", q.project);
    if (q.limit) p.set("limit", String(q.limit));
    if (q.offset) p.set("offset", String(q.offset));
    return call<Operation[]>("GET", `/operations?${p}`);
  },
  operation: (id: string) => call<Operation>("GET", `/operations/${id}`),
  operationLogs: (id: string, after = 0) => call<LogLine[]>("GET", `/operations/${id}/logs?after=${after}`),
  cancel: (id: string) => call<unknown>("POST", `/operations/${id}/cancel`),
  dismiss: (id: string) => call<Operation>("POST", `/operations/${id}/dismiss`),
};
