import { call } from "./client";
import type { Engine } from "./spec";
import type { Operation } from "./services";

export interface ServerInfo {
  id: string; name: string; os: string; docker: string; cpus: number; memoryBytes: number;
  containers: number; containersRunning: number; images: number; status: string;
  httpPort: number; httpsPort: number; github: boolean;
  remote?: boolean; lastSeen?: string; hostname?: string; version?: string;
  services?: number; mesh?: MeshInfo; sharedHost?: string;
  problem?: string; reachedAt?: string;
}

export interface MeshSettings { listenPort?: number; endpoint4?: string; endpoint6?: string; noIPv6?: boolean }

// MeshInfo: a server's side of the WireGuard mesh.
export interface MeshInfo {
  address: string; settings: MeshSettings; endpoint4?: string; endpoint6?: string;
  mode?: string; error?: string; publicKey?: string; handshake?: number; joined: boolean;
}

export interface MountInfo {
  kind: "volume" | "bind"; name?: string; source: string; target: string; readOnly: boolean;
  size: number; createdAt?: string; driver?: string; usedBy: string[];
}

export interface Registry { host: string; username: string; createdAt: string }
export interface ComposeDB { service: string; engine: Engine; version: string; databases: string[]; volumes?: string[]; adopted: boolean; problem?: string }

// MovePlan: what moving a database out of a compose stack does.
export interface MovePlan {
  service: string; name: string; engine: Engine; version: string; databases: string[]; host: string; inline: boolean;
  edit: { file: string; changes: string[]; check?: string[] }; editProblem?: string; variables?: string[]; lost?: string[];
}

export interface MetricSample {
  t: number; cpu: number; load: number; memUsed: number; memTotal: number;
  diskRead: number; diskWrite: number; netRx: number; netTx: number;
  net?: Record<string, { rx: number; tx: number }>;
  disks?: Record<string, { used: number; total: number }>;
  services?: Record<string, { cpu: number; memory: number }>;
}

export interface ServerMetrics { range: string; step: number; points: MetricSample[]; latest: MetricSample | null; services: Record<string, string> }
export interface PruneReport { imagesRemoved: string[]; spaceReclaimed: number; registryRemoved: number; registryReclaimed: number; errors?: string[] }

// DataMovePlan: what moving a service to another server with its data does.
export interface DataMovePlan {
  from: string; to: string; bytes: number; free: number;
  volumes: { name: string; volume: string; bytes: number }[]; replaces?: string[]; callers?: string[]; notes?: string[];
}

// Kept: an old copy of a service's data, deleted at until.
export interface Kept { id: string; kind: "upgrade" | "move"; label: string; server?: string; volumes: string[]; external?: boolean; since: string; until: string }

export type SharedPostgres = {
  running: boolean; version: string; databases: number; sizeBytes: number;
  services: { id: string; service: string; database: string; connections: number; deployed: boolean }[];
};

export type SharedStorage = {
  running: boolean; sizeBytes: number;
  services: { id: string; service: string; bucket: string; quota?: number; deployed: boolean; objects: number; bytes: number }[];
  kept: { bucket: string; objects: number; bytes: number }[];
};

export const dataApi = {
  registries: () => call<Registry[]>("GET", "/registries"),
  setRegistry: (host: string, body: { username: string; password: string }) => call<Registry[]>("PUT", `/registries/${encodeURIComponent(host)}`, body),
  removeRegistry: (host: string) => call<void>("DELETE", `/registries/${encodeURIComponent(host)}`),
  moveDatabase: (id: string, db: string, name: string) => call<Operation>("POST", `/services/${id}/databases/${encodeURIComponent(db)}/move`, { name }),
  planMoveDatabase: (id: string, db: string, name?: string) => call<MovePlan>("POST", `/services/${id}/databases/${encodeURIComponent(db)}/move`, { name, plan: true }),
  cancelMoveDatabase: (id: string, db: string) => call<Operation>("DELETE", `/services/${id}/databases/${encodeURIComponent(db)}/move`),
  composeDatabases: (id: string) => call<{ databases: ComposeDB[]; moving?: { service: string; name: string; waiting: boolean } | null }>("GET", `/services/${id}/databases`),
  adoptDatabase: (id: string, name: string, adopted: boolean) => call<{ databases: ComposeDB[] }>("PUT", `/services/${id}/databases/${encodeURIComponent(name)}`, { adopted }),
  upgradeDatabase: (id: string, body: { version: string; image?: string }) => call<Operation>("POST", `/services/${id}/database/upgrade`, body),
  // Measuring the data walks every file.
  planMove: (id: string, server: string) => call<DataMovePlan>("POST", `/services/${id}/move`, { server, plan: true }, false, 15 * 60_000),
  moveWithData: (id: string, server: string, replace: boolean) => call<Operation>("POST", `/services/${id}/move`, { server, replace }, false, 15 * 60_000),
  kept: (id: string) => call<Kept[]>("GET", `/services/${id}/kept`),
  deleteKept: (id: string, kept: string) => call<void>("DELETE", `/services/${id}/kept/${kept}`),
  restoreKept: (id: string, kept: string) => call<Operation>("POST", `/services/${id}/kept/${kept}/restore`),
  pruneImages: () => call<PruneReport>("POST", "/system/prune"),
  sharedPostgres: () => call<SharedPostgres>("GET", "/system/shared-postgres"),
  sharedStorage: () => call<SharedStorage>("GET", "/system/shared-storage"),
  deleteKeptBucket: (name: string) => call<void>("DELETE", `/system/shared-storage/${encodeURIComponent(name)}`, undefined, false, 15 * 60_000),
  // Measuring walks every file, which takes minutes on a big volume.
  volumes: (id: string, size = false) => size
    ? call<MountInfo[]>("GET", `/services/${id}/volumes?size=1`, undefined, false, 15 * 60_000)
    : call<MountInfo[]>("GET", `/services/${id}/volumes`),
  servers: () => call<ServerInfo[]>("GET", "/servers"),
  addServer: (name: string) => call<{ server: ServerInfo; token: string; command: string; install: string }>("POST", "/servers", { name }),
  setServerMesh: (id: string, m: MeshSettings) => call<void>("PUT", `/servers/${encodeURIComponent(id)}/mesh`, m),
  removeServer: (id: string, force = false) => call<void>("DELETE", `/servers/${id}${force ? "?force=1" : ""}`),
  renameServer: (id: string, name: string) =>
    call<{ id: string; name: string; services: number; warning?: string }>("PATCH", `/servers/${encodeURIComponent(id)}`, { name }),
  serverMetrics: (id: string, range: string) => call<ServerMetrics>("GET", `/servers/${encodeURIComponent(id)}/metrics?range=${range}`),
};
