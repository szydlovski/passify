// Typed client for the passifyd API. The panel has no private endpoints:
// everything here is what the CLI and agents use too.

export type Kind = "app" | "static" | "compose" | "database" | "bucket";
export type Builder = "" | "dockerfile" | "railpack" | "none";
export type Engine = "postgres" | "mysql" | "mariadb" | "mongo" | "redis";

export interface Domain {
  host: string;
  paths?: string[];
  port: number;
  target?: string;
  https?: boolean; proxied?: boolean;
}

export interface Volume {
  name?: string;
  source?: string;
  target: string;
  readOnly?: boolean;
}

export interface Spec {
  kind: Kind;
  image?: string;
  git?: { repo: string; branch: string; watchPaths?: string[] };
  build?: {
    builder?: Builder; command?: string; start?: string;
    dockerfile?: string; context?: string; target?: string; args?: Record<string, string>; secrets?: Record<string, string>;
  };
  static?: { output?: string; spa?: boolean; headers?: Record<string, string> };
  compose?: { path?: string; inline?: string; host?: boolean };
  database?: { engine: Engine; version: string; database?: string; user?: string; password?: string; databases?: PgDatabase[]; shared?: boolean; connections?: number };
  files?: SpecFile[];
  env?: Record<string, string>;
  command?: string[];
  volumes?: Volume[];
  domains?: Domain[];
  health?: { path?: string; port?: number; timeout?: number; stableFor?: number };
  autoDeploy?: boolean;
  stopGrace?: number;
  init?: boolean;
  preDeploy?: string;
  // server runs the service on another server (its name); unset: the main server.
  server?: string;
  cron?: CronJob[];
  ports?: PortSpec[];
  limits?: { cpus?: number; memory?: number };
  bucket?: { version?: string; name?: string; accessKey?: string; secretKey?: string; quota?: number; region?: string };
}

export interface CronJob { name: string; schedule: string; command: string; timeout?: number; paused?: boolean }
export interface PortSpec { port: number; public?: number; public6?: number; target?: string }
export interface JobView extends CronJob { next?: string; running?: string; last: Operation[]; deployed: boolean }
export interface PortRange { from: number; to: number; external?: number }
export interface PublishedPort {
  service: string; serviceId: string; port: number; target?: string; public: number; public6: number; external: number;
  deployed: boolean; listening: boolean; error?: string; listening6: boolean; error6?: string; active: number;
}
export interface PortsView { settings: { ipv4?: PortRange[] }; address: { ipv4: string; ipv6: string }; ports: PublishedPort[] }

export interface PgDatabase { name: string; user?: string; password?: string }
export interface SpecFile { target: string; content: string; secret?: boolean; service?: string; mode?: string }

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
export interface CertStatus { state: "none" | "issuing" | "ok" | "error"; message?: string; at: string; notAfter?: string; issuer?: string }
export interface Platform {
  domain: string; example?: string; certificate: CertStatus; dns?: DNSHost; covered: boolean; issuing: boolean;
  hosts: { host: string; serviceId: string; shadowed?: boolean }[];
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
export interface Route { host: string; paths?: string[]; upstream: string; tls: boolean; serviceId: string; stopped?: boolean }
export interface Revision { revision: number; actor: string; createdAt: string; image?: string; instant?: boolean }
// A successful deploy and what it put live; instant: its build is still on
// the server, so going back to it skips fetching and building.
export interface Deployment extends Operation { commit?: string; live: boolean; instant: boolean }
export interface ServerInfo {
  id: string; name: string; os: string; docker: string; cpus: number; memoryBytes: number;
  containers: number; containersRunning: number; images: number; status: string;
  httpPort: number; httpsPort: number; github: boolean;
  remote?: boolean; lastSeen?: string; hostname?: string; version?: string;
  services?: number; mesh?: MeshInfo;
}
export interface MeshSettings { listenPort?: number; endpoint4?: string; endpoint6?: string; noIPv6?: boolean }
// MeshInfo: a server's side of the WireGuard mesh.
export interface MeshInfo {
  address: string; settings: MeshSettings; endpoint4?: string; endpoint6?: string;
  mode?: string; error?: string; publicKey?: string; handshake?: number; joined: boolean;
}

export interface ReleaseInfo {
  repo: string; current: string; latest?: string; name?: string; url?: string; publishedAt?: string; notes?: string;
  available: boolean; devBuild?: boolean; asset?: string; checkedAt: string; error?: string;
}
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
export interface MountInfo {
  kind: "volume" | "bind"; name?: string; source: string; target: string; readOnly: boolean;
  size: number; createdAt?: string; driver?: string; usedBy: string[];
}
export interface Certificate { host: string; issuer: string; notBefore: string; notAfter: string; staging?: boolean; dns?: boolean; state?: "issuing" | "error"; message?: string }
export interface DNSConnection { id: string; provider: string; name: string; zones: string[]; error?: string; createdAt: string }
export interface DNSHost {
  host: string; serviceId: string; zone?: string; connection?: string;
  state: "ok" | "created" | "updated" | "conflict" | "no_zone" | "local" | "no_address" | "other_account" | "error";
  message: string; proxied: boolean; tunnel?: boolean; checkedAt: string;
}
export interface EnvVars { environmentId: string; revision: number; vars: Record<string, string>; actor?: string; updatedAt?: string; usedBy: Record<string, string[]> }
export interface VarRef { var: string; ref: string; ok: boolean; err?: string }
export interface Tunnel {
  enabled: boolean; id?: string; name?: string; connection?: string; connectionId?: string; cname?: string; origin?: string;
  status?: string; connections: { colo: string; originIp?: string; openedAt: string }[]; hosts: string[]; createdAt?: string; error?: string;
}
export interface ZoneRecord { id: string; type: string; name: string; content: string; proxied: boolean; comment?: string; managed: boolean; service?: string }
export interface UpdateRecord { from: string; to: string; actor: string; source: string; sha256: string; state: string; at: string; doneAt?: string; message?: string }
export interface SystemInfo {
  version: string; os: string; arch: string; startedAt: string; binary: string; systemd: boolean; canUpdate: boolean; why?: string; lastUpdate?: UpdateRecord;
  panelDomain?: string; panelDomainBlocked?: string;
}
export interface DNSOverview { connections: DNSConnection[]; address: { ipv4: string; ipv6: string }; hosts: DNSHost[] }

export type Role = "admin" | "viewer";
export interface Session { signedIn: boolean; methods: string[]; user?: string; role?: Role; provider?: { name: string; issuer: string } }
export interface OIDCInfo {
  configured: boolean; name?: string; issuer?: string; clientId?: string; hasSecret: boolean; groups: string[]; readOnlyGroups: string[];
  allowAnyone: boolean; redirectUri: string; signedInAs?: string; warning?: string;
}
export interface ConnectedApp {
  id: string; name: string; who: string; audience: "mcp" | "api"; role?: Role; createdAt: string; lastUsed: string; expiresAt: string; current: boolean;
}

export interface AuthorizeInfo { name: string; redirectHost: string; redirectScheme: string; who: string; audience: "mcp" | "api"; readOnly?: boolean }

export interface AuthorizeRequest {
  clientId: string; redirectUri: string; state: string; codeChallenge: string; codeChallengeMethod: string; resource: string; approve: boolean; readOnly?: boolean;
}

export interface DeployToken { id: string; name: string; services: string[]; names: string[]; createdAt: string; createdBy?: string; lastUsed?: string }
// DokployItem: something Dokploy runs on this server.
export interface DokployItem {
  name: string;
  kind: "app" | "database" | "compose";
  suggested: string;
  running: boolean;
  domains?: string[];
  volumes?: string[];
  databases?: string[];
  restart?: boolean;
  state: "dokploy" | "imported" | "passify";
  serviceId?: string;
  service?: string;
  warnings?: string[];
  blocked?: string;
}
export interface Registry { host: string; username: string; createdAt: string }
export interface ViewerToken { exists: boolean; createdAt?: string }

export interface PanelSession {
  id: string; who: string; method: "token" | "oidc" | "viewer-token"; role?: Role; ip: string; userAgent: string;
  createdAt: string; lastSeen: string; expiresAt: string; current: boolean;
}
export interface S3Config { endpoint: string; region: string; bucket: string; prefix: string; accessKeyId: string; secretAccessKey?: string }
export type BackupKind = "system" | "apps";
export interface BackupItem {
  kind: "data" | "postgres" | "mysql" | "mariadb" | "mongo" | "volume" | "service"; name: string; serviceId?: string; service?: string; database?: string; volume?: string;
  size: number; verified: boolean; uploaded: boolean; error?: string;
}
export interface BackupRun {
  id: string; kind: BackupKind; trigger: string; state: "running" | "succeeded" | "failed"; startedAt: string; finishedAt?: string;
  items: BackupItem[]; error?: string; offsite: boolean; local: boolean;
}
export type S3View = Omit<S3Config, "secretAccessKey"> & { hasSecret: boolean };
export interface BackupDestination { local: boolean; keepLocal: number; keepDays: number; storage?: { id: string; name: string } }
export interface ComposeDB { service: string; engine: Engine; version: string; databases: string[]; volumes?: string[]; adopted: boolean; problem?: string }
export interface LogsIntegration { configured: boolean; store?: "victorialogs" | "loki"; url?: string; retention?: string; user?: string; hasPassword?: boolean; project: string; services: Service[] }
export interface HistoryLine { time: string; stream?: string; container?: string; part?: string; message: string }
export type StorageInput = S3Config & { name: string };
export type StorageLocation = S3View & { id: string; name: string; usedBy: BackupKind[] };
export interface BackupPolicy { serviceId: string; enabled: boolean; hour: number; databases?: string[]; volumes?: string[] }
export interface Backups {
  system: BackupDestination & { enabled: boolean; hour: number; running?: string; runs: BackupRun[]; warning?: string };
  apps: BackupDestination & {
    services: { serviceId: string; service: string; kind: string; databases: string[]; volumes: string[]; policy?: BackupPolicy }[];
    running?: string; runs: BackupRun[]; warning?: string;
  };
}
export interface AlertResult { channel: "push" | "email" | "webhook"; target: string; ok: boolean; error?: string }
export interface AlertSent { kind: string; severity: string; title: string; message: string; link?: string; at: string; results: AlertResult[]; error?: string }
export interface PushDevice { id: string; label: string; service: string; endpointHash: string; createdAt: string; lastSentAt?: string; lastError?: string }
export interface SMTPSettings { host: string; port: number; username: string; password?: string; security: "starttls" | "tls" | "none" }
export interface EmailSettings { provider: "smtp" | "resend"; from: string; to: string[]; smtp?: SMTPSettings; resendApiKey?: string }
export interface Alerts {
  pushPublicKey: string; devices: PushDevice[];
  email?: Omit<EmailSettings, "smtp" | "resendApiKey"> & { smtp?: Omit<SMTPSettings, "password"> & { hasPassword: boolean }; hasResendApiKey: boolean };
  webhookUrl: string; failedOperations: boolean; diskFreePercent: number;
  cpuPercent: number; memoryPercent: number; restarts: boolean; recent: AlertSent[];
}

export interface MetricSample {
  t: number; cpu: number; load: number; memUsed: number; memTotal: number;
  diskRead: number; diskWrite: number; netRx: number; netTx: number;
  net?: Record<string, { rx: number; tx: number }>;
  disks?: Record<string, { used: number; total: number }>;
  services?: Record<string, { cpu: number; memory: number }>;
}
export interface ServerMetrics { range: string; step: number; points: MetricSample[]; latest: MetricSample | null; services: Record<string, string> }
export interface AlertTest { results: AlertResult[]; delivered: number; failed: number }
export interface PruneReport { imagesRemoved: string[]; spaceReclaimed: number; errors?: string[] }

export class ApiError extends Error {
  constructor(public status: number, public code: string, message: string, public hint?: string, public operationId?: string) {
    super(message);
  }
}

// The panel signs people out when any request is refused.
let onUnauthorized: () => void = () => {};
export function setUnauthorizedHandler(fn: () => void) {
  onUnauthorized = fn;
}

async function call<T>(method: string, path: string, body?: unknown, idempotent = false): Promise<T> {
  const headers: Record<string, string> = {};
  if (body !== undefined) headers["Content-Type"] = "application/json";
  // A fresh key per user action: a retried request never acts twice.
  if (idempotent) headers["Idempotency-Key"] = crypto.randomUUID();
  const res = await fetch("/api/v1" + path, { method, headers, body: body === undefined ? undefined : JSON.stringify(body) });
  if (res.status === 204) return undefined as T;
  const data = await res.json().catch(() => null);
  if (!res.ok) {
    const e = data?.error ?? {};
    if (res.status === 401 && e.code === "unauthorized") onUnauthorized();
    throw new ApiError(res.status, e.code ?? "http_" + res.status, e.message ?? res.statusText, e.hint, e.operationId);
  }
  return data as T;
}

export const ref = (s: Pick<Service, "project" | "environment" | "name">) => `${s.project}.${s.environment}.${s.name}`;

export type ThemeId = "graphite" | "paper" | "neon" | "ivory" | "lagoon";

export type Appearance = {
  name: string;
  theme: ThemeId;
  accent?: string;
  density: number; // percent of the theme's spacing
  radius: number; // percent of the theme's corner rounding
  icon?: { kind: "letter" | "image"; letter?: string; color?: string; updated: string };
  iconUrl?: string;
  themes: string[];
};
export type AppearanceInput = Pick<Appearance, "name" | "theme" | "accent" | "density" | "radius">;

export const api = {
  session: () => call<Session>("GET", "/auth/session"),
  appearance: () => call<Appearance>("GET", "/appearance"),
  setAppearance: (body: AppearanceInput) => call<Appearance>("PUT", "/appearance", body),
  setIcon: (body: { png: string; kind: "letter" | "image"; letter?: string; color?: string }) => call<Appearance>("PUT", "/appearance/icon", body),
  clearIcon: () => call<Appearance>("DELETE", "/appearance/icon"),
  oidc: () => call<OIDCInfo>("GET", "/auth/oidc"),
  setOIDC: (body: { name: string; issuer: string; clientId: string; clientSecret: string; groups: string[]; readOnlyGroups: string[]; allowAnyone: boolean }) => call<OIDCInfo>("PUT", "/auth/oidc", body),
  sessions: () => call<PanelSession[]>("GET", "/auth/sessions"),
  viewerToken: () => call<ViewerToken>("GET", "/auth/viewer-token"),
  createViewerToken: () => call<ViewerToken & { token: string }>("POST", "/auth/viewer-token"),
  removeViewerToken: () => call<ViewerToken>("DELETE", "/auth/viewer-token"),
  deployTokens: () => call<DeployToken[]>("GET", "/deploy-tokens"),
  createDeployToken: (body: { name: string; services: string[] }) => call<DeployToken & { token: string }>("POST", "/deploy-tokens", body),
  removeDeployToken: (id: string) => call<void>("DELETE", `/deploy-tokens/${id}`),
  dokploy: () => call<{ items: DokployItem[] }>("GET", "/dokploy"),
  dokployImport: (name: string, body: { project: string; environment: string; name: string }) =>
    call<{ service: Service; warnings?: string[] }>("POST", `/dokploy/${encodeURIComponent(name)}/import`, body),
  dokployTakeOver: (name: string) => call<Operation>("POST", `/dokploy/${encodeURIComponent(name)}/takeover`, {}, true),
  dokployGiveBack: (name: string) => call<Operation>("POST", `/dokploy/${encodeURIComponent(name)}/giveback`, {}, true),
  registries: () => call<Registry[]>("GET", "/registries"),
  setRegistry: (host: string, body: { username: string; password: string }) => call<Registry[]>("PUT", `/registries/${encodeURIComponent(host)}`, body),
  removeRegistry: (host: string) => call<void>("DELETE", `/registries/${encodeURIComponent(host)}`),
  revokeSession: (id: string) => call<void>("DELETE", `/auth/sessions/${id}`),
  revokeSessions: (keepCurrent: boolean) => call<{ revoked: number }>("POST", "/auth/sessions/revoke", { keepCurrent }),
  apps: () => call<{ apps: ConnectedApp[]; mcpUrl: string }>("GET", "/auth/apps"),
  disconnectApp: (id: string) => call<void>("DELETE", `/auth/apps/${id}`),
  authorizeInfo: (q: URLSearchParams) => call<AuthorizeInfo>("GET", "/oauth/authorize?" + q.toString()),
  authorize: (body: AuthorizeRequest) => call<{ redirect: string }>("POST", "/oauth/authorize", body),
  backups: () => call<Backups>("GET", "/backups"),
  setSystemBackups: (body: { enabled: boolean; hour: number; keepLocal: number; keepDays: number; storage: string }) => call<Backups>("PUT", "/backups/system", body),
  setAppBackups: (body: { local: boolean; keepLocal: number; keepDays: number; storage: string }) => call<Backups>("PUT", "/backups/apps", body),
  setBackupPolicy: (service: string, body: { enabled: boolean; hour: number; databases: string[]; volumes: string[] }) =>
    call<Backups>("PUT", `/backups/apps/services/${encodeURIComponent(service)}`, body),
  composeDatabases: (id: string) => call<{ databases: ComposeDB[] }>("GET", `/services/${id}/databases`),
  adoptDatabase: (id: string, name: string, adopted: boolean) => call<{ databases: ComposeDB[] }>("PUT", `/services/${id}/databases/${encodeURIComponent(name)}`, { adopted }),
  logsIntegration: () => call<LogsIntegration>("GET", "/logs"),
  setupLogs: (body: { store: string; url?: string; retention?: string; user?: string; password?: string }) => call<{ operations: Operation[] }>("POST", "/logs", body),
  removeLogs: () => call<void>("DELETE", "/logs"),
  logHistory: (id: string, q: string, since: string) =>
    call<{ lines: HistoryLine[] }>("GET", `/services/${id}/logs/history?` + new URLSearchParams({ q, since, limit: "1000" }).toString()),
  storage: () => call<{ locations: StorageLocation[] }>("GET", "/storage"),
  saveStorage: (id: string | null, body: StorageInput) => call<StorageLocation>(id ? "PUT" : "POST", id ? `/storage/${id}` : "/storage", body),
  testStorage: (body: StorageInput & { id?: string }) => call<{ ok: boolean }>("POST", "/storage/test", body),
  deleteStorage: (id: string) => call<void>("DELETE", `/storage/${id}`),
  runBackup: (kind: BackupKind, services?: string[]) => call<BackupRun>("POST", "/backups/run", { kind, services }),
  backupKey: () => call<{ backupKey: string }>("GET", "/backups/key"),
  restoreBackup: (body: { run: string; file: string; service: string; database?: string; newDatabase?: boolean; volume?: string }) =>
    call<Operation>("POST", "/backups/restore", body, true),
  alerts: () => call<Alerts>("GET", "/system/alerts"),
  setAlerts: (body: { email: EmailSettings | null; webhookUrl: string; failedOperations: boolean; diskFreePercent: number; cpuPercent: number; memoryPercent: number; restarts: boolean }) => call<Alerts>("PUT", "/system/alerts", body),
  testAlert: (only: { channel?: "push" | "email" | "webhook"; device?: string } = {}) => call<AlertTest>("POST", "/system/alerts/test", only),
  subscribePush: (sub: PushSubscriptionJSON) => call<PushDevice>("POST", "/system/alerts/devices", sub),
  unsubscribePush: (id: string) => call<void>("DELETE", `/system/alerts/devices/${encodeURIComponent(id)}`),
  pruneImages: () => call<PruneReport>("POST", "/system/prune"),
  removeOIDC: () => call<OIDCInfo>("DELETE", "/auth/oidc"),
  login: (secret: string) => call<{ signedIn: boolean }>("POST", "/auth/login", { secret }),
  logout: () => call<void>("POST", "/auth/logout"),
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
  tunnel: () => call<Tunnel>("GET", "/dns/tunnel"),
  enableTunnel: (connectionId: string) => call<Tunnel>("POST", "/dns/tunnel", { connectionId }),
  disableTunnel: () => call<Tunnel>("DELETE", "/dns/tunnel"),
  restartTunnelAgent: () => call<Tunnel>("POST", "/dns/tunnel/agent"),
  zoneRecords: (zone: string) => call<ZoneRecord[]>("GET", `/dns/zones/${zone}/records`),
  deleteZoneRecord: (zone: string, id: string) => call<ZoneRecord>("DELETE", `/dns/zones/${zone}/records/${id}`),
  system: () => call<SystemInfo>("GET", "/system"),
  sharedPostgres: () => call<SharedPostgres>("GET", "/system/shared-postgres"),
  release: (fresh = false) => call<ReleaseInfo>("GET", `/system/release${fresh ? "?fresh=1" : ""}`),
  setReleaseRepo: (repo: string) => call<ReleaseInfo>("PUT", "/system/release-repo", { repo }),
  installRelease: (release: string) => call<UpdateRecord>("POST", "/system/update", { release }),
  setPanelDomain: (host: string) => call<SystemInfo>("PUT", "/system/panel-domain", { host }),
  updatePassify: async (file: File) => {
    const res = await fetch("/api/v1/system/update", { method: "POST", headers: { "Content-Type": "application/octet-stream" }, body: file });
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
  deleteEnvironment: (project: string, env: string, purge: boolean) =>
    call<void>("DELETE", `/projects/${project}/environments/${env}${purge ? "?purge=1" : ""}`),
  platform: () => call<Platform>("GET", "/system/platform-domain"),
  setPlatform: (domain: string) => call<Platform>("PUT", "/system/platform-domain", { domain }),
  renewPlatformCert: () => call<Platform>("POST", "/system/platform-domain/certificate"),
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
  ports: () => call<PortsView>("GET", "/system/ports"),
  setPorts: (body: { ipv4: PortRange[] }) => call<PortsView>("PUT", "/system/ports", body),
  createService: (body: { project: string; environment: string; name: string; spec: Spec; deploy: boolean; inputs?: Record<string, string>; ignoreStackFile?: boolean }) =>
    call<{ service: Service; operation?: Operation; missingInputs?: string[] }>("POST", "/services", body, true),
  createUploadService: (body: { project: string; environment: string; name: string; spec: Spec; upload: true }) =>
    call<{ service: Service; upload: UploadSlot }>("POST", "/services", { ...body, deploy: false }, true),
  uploadUrl: (id: string) => call<UploadSlot>("POST", `/services/${id}/upload-url`, {}),
  plan: (id: string, spec: Spec) => call<Plan>("POST", `/services/${id}/plan`, { spec }),
  putSpec: (id: string, spec: Spec, revision: number, deploy: boolean) =>
    call<{ plan: Plan; service: Service; operation?: Operation }>("PUT", `/services/${id}/spec${deploy ? "?deploy=1" : ""}`, { spec, revision }, true),
  dns: () => call<DNSOverview>("GET", "/dns"),
  addDNSConnection: (provider: string, name: string, token: string) => call<DNSOverview>("POST", "/dns/connections", { provider, name, token }),
  removeDNSConnection: (id: string) => call<DNSOverview>("DELETE", `/dns/connections/${id}`),
  setDNSAddress: (ipv4: string, ipv6: string) => call<DNSOverview>("PUT", "/dns/address", { ipv4, ipv6 }),
  detectDNSAddress: () => call<{ ipv4: string }>("POST", "/dns/address/detect"),
  syncDNS: () => call<DNSOverview>("POST", "/dns/sync"),
  takeOverDNS: (host: string) => call<DNSOverview>("POST", "/dns/takeover", { host }),
  github: () => call<GitHubInfo>("GET", "/github"),
  githubFresh: () => call<GitHubInfo>("GET", "/github?fresh=1"),
  githubWebhook: (publicUrl = "") => call<GitHubInfo>("PUT", "/github/webhook", { publicUrl }),
  githubManifest: (body: { origin: string; name: string; org: string; publicUrl: string }) =>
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
  volumes: (id: string, size = false) => call<MountInfo[]>("GET", `/services/${id}/volumes${size ? "?size=1" : ""}`),
  containers: (id: string) => call<string[]>("GET", `/services/${id}/containers`),
  certificates: () => call<Record<string, Certificate>>("GET", "/certificates"),
  issueCertificate: (host: string) => call<Certificate>("POST", "/certificates", { host }),
  renameService: (id: string, name: string) =>
    call<{ service: string; previous?: string; operation?: Operation }>("POST", `/services/${id}/rename`, { name }),
  rollback: (id: string, to: { revision?: number; deployment?: string }) => call<Operation>("POST", `/services/${id}/rollback`, to, true),
  deployments: (id: string) => call<{ deployments: Deployment[] }>("GET", `/services/${id}/deployments`),
  deleteService: (id: string, purge: boolean) => call<Operation>("DELETE", `/services/${id}${purge ? "?purge=1" : ""}`, undefined, true),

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

  routes: () => call<Route[]>("GET", "/routes"),
  servers: () => call<ServerInfo[]>("GET", "/servers"),
  addServer: (name: string) => call<{ server: ServerInfo; token: string; command: string; install: string }>("POST", "/servers", { name }),
  setServerMesh: (id: string, m: MeshSettings) => call<void>("PUT", `/servers/${encodeURIComponent(id)}/mesh`, m),
  removeServer: (id: string) => call<void>("DELETE", `/servers/${id}`),
  renameServer: (id: string, name: string) =>
    call<{ id: string; name: string; services: number; warning?: string }>("PATCH", `/servers/${encodeURIComponent(id)}`, { name }),
  serverMetrics: (id: string, range: string) => call<ServerMetrics>("GET", `/servers/${encodeURIComponent(id)}/metrics?range=${range}`),
  traffic: (id: string, range: string) => call<TrafficReport>("GET", `/services/${encodeURIComponent(id)}/traffic?range=${range}`),
  projectTraffic: (ref: string, range: string, env?: string) =>
    call<{ report: TrafficReport; services: Record<string, { totals: TrafficSummary; spark: number[] }> }>("GET",
      `/projects/${encodeURIComponent(ref)}/traffic?range=${range}${env ? `&environment=${encodeURIComponent(env)}` : ""}`),
  trafficSettings: () => call<{ enabled: boolean }>("GET", "/system/traffic"),
  setTrafficSettings: (enabled: boolean) => call<{ enabled: boolean }>("PUT", "/system/traffic", { enabled }),
  autoUpdate: () => call<AutoUpdate>("GET", "/system/auto-update"),
  setAutoUpdate: (v: { enabled: boolean; hour: number }) => call<AutoUpdate>("PUT", "/system/auto-update", v),
  drills: () => call<Drills>("GET", "/backups/drills"),
  setDrills: (c: DrillConfig) => call<Drills>("PUT", "/backups/drills", c),
  runDrill: () => call<Drill>("POST", "/backups/drills/run"),
};

export type TrafficSummary = {
  requests: number; s2xx: number; s3xx: number; s4xx: number; s5xx: number; bytes: number; bots: number;
  errorRate: number; avgMs: number; p50Ms: number; p95Ms: number; p99Ms: number; visitors: number;
};
export type TrafficPoint = { t: number; requests: number; s2xx: number; s3xx: number; s4xx: number; s5xx: number; bytes: number; p95Ms: number };
export type TrafficReport = {
  range: string; step: number; from: number; to: number; totals: TrafficSummary; series: TrafficPoint[];
  paths: { path: string; requests: number; errors: number; avgMs: number }[];
  referrers: { host: string; requests: number }[];
  pathsSince: number; enabled: boolean;
};
export type DrillConfig = { enabled: boolean; weekday: number; hour: number };
export type DrillCheck = {
  kind: string; backup: string; file: string; service?: string; source?: string; state: "passed" | "failed" | "skipped";
  result?: string; seconds: number; error?: string; backedUpAt: string;
};
export type Drill = { id: string; trigger: string; state: "running" | "passed" | "failed" | "empty"; startedAt: string; finishedAt?: string; checks: DrillCheck[]; error?: string };
export type Drills = { config: DrillConfig; drills: Drill[]; running?: string; gate: { ok: boolean; why?: string } };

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

export type AutoUpdate = {
  enabled: boolean; hour: number;
  status: { day?: string; at?: string; version?: string; state?: "current" | "installing" | "waiting" | "failed"; message?: string };
  gate: { ok: boolean; why?: string };
};

export type SharedPostgres = {
  running: boolean; version: string; databases: number; sizeBytes: number;
  services: { id: string; service: string; database: string; connections: number; deployed: boolean }[];
};
