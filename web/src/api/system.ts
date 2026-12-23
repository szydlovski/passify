import { call } from "./client";
import type { Service, Operation } from "./services";

export interface ReleaseInfo {
  repo: string; current: string; latest?: string; name?: string; url?: string; publishedAt?: string; notes?: string;
  // Every version after the running one, newest first.
  versions?: VersionNote[];
  available: boolean; devBuild?: boolean; asset?: string; checkedAt: string; error?: string;
}

export interface VersionNote { version: string; date?: string; publishedAt?: string; url?: string; notes: string }
export interface VersionNotesList { version: string; versions: VersionNote[] }

export interface UpdateRecord { from: string; to: string; actor: string; source: string; sha256: string; state: string; at: string; doneAt?: string; message?: string }

export interface SystemInfo {
  version: string; os: string; arch: string; startedAt: string; binary: string; systemd: boolean; canUpdate: boolean; why?: string; lastUpdate?: UpdateRecord;
  panelDomain?: string; panelDomainBlocked?: string;
}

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
export interface ViewerToken { exists: boolean; createdAt?: string }

export interface PanelSession {
  id: string; who: string; method: "token" | "oidc" | "viewer-token"; role?: Role; ip: string; userAgent: string;
  createdAt: string; lastSeen: string; expiresAt: string; current: boolean;
}

export interface LogsIntegration { configured: boolean; store?: "victorialogs" | "loki"; url?: string; retention?: string; user?: string; hasPassword?: boolean; project: string; services: Service[] }
export interface HistoryLine { time: string; stream?: string; container?: string; part?: string; message: string }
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

export type AutoUpdate = {
  enabled: boolean; hour: number;
  status: { day?: string; at?: string; version?: string; state?: "current" | "installing" | "waiting" | "failed"; message?: string };
  gate: { ok: boolean; why?: string };
};

export const systemApi = {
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
  revokeSession: (id: string) => call<void>("DELETE", `/auth/sessions/${id}`),
  revokeSessions: (keepCurrent: boolean) => call<{ revoked: number }>("POST", "/auth/sessions/revoke", { keepCurrent }),
  apps: () => call<{ apps: ConnectedApp[]; mcpUrl: string }>("GET", "/auth/apps"),
  disconnectApp: (id: string) => call<void>("DELETE", `/auth/apps/${id}`),
  authorizeInfo: (q: URLSearchParams) => call<AuthorizeInfo>("GET", "/oauth/authorize?" + q.toString()),
  authorize: (body: AuthorizeRequest) => call<{ redirect: string }>("POST", "/oauth/authorize", body),
  logsIntegration: () => call<LogsIntegration>("GET", "/logs"),
  setupLogs: (body: { store: string; url?: string; retention?: string; user?: string; password?: string }) => call<{ operations: Operation[] }>("POST", "/logs", body),
  removeLogs: () => call<void>("DELETE", "/logs"),
  removeOIDC: () => call<OIDCInfo>("DELETE", "/auth/oidc"),
  login: (secret: string) => call<{ signedIn: boolean }>("POST", "/auth/login", { secret }),
  logout: () => call<void>("POST", "/auth/logout"),
  system: () => call<SystemInfo>("GET", "/system"),
  release: (fresh = false) => call<ReleaseInfo>("GET", `/system/release${fresh ? "?fresh=1" : ""}`),
  setReleaseRepo: (repo: string) => call<ReleaseInfo>("PUT", "/system/release-repo", { repo }),
  installRelease: (release: string) => call<UpdateRecord>("POST", "/system/update", { release }),
  changelog: () => call<VersionNotesList>("GET", "/system/changelog"),
  whatsNew: () => call<VersionNotesList>("GET", "/system/whats-new"),
  whatsNewSeen: () => call<void>("POST", "/system/whats-new/seen"),
  autoUpdate: () => call<AutoUpdate>("GET", "/system/auto-update"),
  setAutoUpdate: (v: { enabled: boolean; hour: number }) => call<AutoUpdate>("PUT", "/system/auto-update", v),
};
