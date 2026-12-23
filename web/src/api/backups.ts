import { call } from "./client";
import type { Operation } from "./services";

export interface S3Config { endpoint: string; region: string; bucket: string; prefix: string; accessKeyId: string; secretAccessKey?: string }
export type BackupKind = "system" | "apps";

export interface BackupItem {
  kind: "data" | "postgres" | "mysql" | "mariadb" | "mongo" | "sqlite" | "volume" | "bucket" | "service"; name: string; serviceId?: string; service?: string; database?: string; volume?: string;
  size: number; verified: boolean; uploaded: boolean; local?: boolean; copies?: BackupCopy[]; error?: string;
}

// BackupCopy is one file in one storage location.
export interface BackupCopy { storage: string; name: string; ok: boolean; assumed?: boolean; size?: number; at?: string; error?: string }

export interface BackupRun {
  id: string; kind: BackupKind; trigger: string; state: "running" | "copying" | "succeeded" | "partial" | "failed"; startedAt: string; finishedAt?: string;
  items: BackupItem[]; error?: string; offsite: boolean; local: boolean;
}

export interface TargetStatus { lastOk?: string; failingSince?: string; error?: string; nextTry?: string }
export interface TargetInput { storage: string; keepDays: number; keepWeeks: number; keepMonths: number }
export interface BackupTarget { storage: { id: string; name: string }; keepDays: number; keepWeeks: number; keepMonths: number; status?: TargetStatus }
export interface BackupDestination { local: boolean; keepLocal: number; targets: BackupTarget[] }

export type StorageType = "s3" | "folder" | "sftp";
export interface SFTPInput { host: string; port: number; user: string; password?: string; privateKey?: string; path: string; hostKey: string }
export interface FolderInput { path: string; sameDisk?: boolean }
export type StorageInput = { name: string; type: StorageType; folder?: FolderInput; sftp?: SFTPInput } & Partial<S3Config>;
export type StorageLocation = Omit<S3Config, "secretAccessKey"> & {
  id: string; name: string; type: StorageType; hasSecret: boolean; usedBy: BackupKind[]; status?: TargetStatus; folder?: FolderInput;
  sftp?: Omit<SFTPInput, "password" | "privateKey"> & { fingerprint: string; hasPassword: boolean; hasKey: boolean };
};
// targets: null follows the usual places, [] keeps copies on this server only.
export interface BackupPolicy { serviceId: string; enabled: boolean; hour: number; databases?: string[]; volumes?: string[]; sqlite?: string[]; bucket?: boolean; targets: TargetInput[] | null }

export interface Backups {
  system: BackupDestination & { enabled: boolean; hour: number; running?: string; runs: BackupRun[]; warning?: string };
  apps: BackupDestination & {
    services: { serviceId: string; service: string; kind: string; databases: string[]; volumes: string[]; bucket?: boolean; policy?: BackupPolicy; targets: BackupTarget[] }[];
    running?: string; runs: BackupRun[]; warning?: string;
  };
}

export type DrillConfig = { enabled: boolean; weekday: number; hour: number };

export type DrillCheck = {
  kind: string; backup: string; file: string; service?: string; source?: string; from?: string; state: "passed" | "failed" | "skipped";
  result?: string; seconds: number; error?: string; backedUpAt: string;
};

// DrillCopies is what a drill found in one storage location.
export type DrillCopies = { storage: string; name: string; state: "passed" | "failed" | "unreachable" | "skipped"; files: number; missing?: string[]; sample?: string; error?: string };

export type Drill = { id: string; trigger: string; state: "running" | "passed" | "failed" | "empty"; startedAt: string; finishedAt?: string; checks: DrillCheck[]; copies?: DrillCopies[]; error?: string };
export type Drills = { config: DrillConfig; drills: Drill[]; running?: string; gate: { ok: boolean; why?: string } };

export const backupsApi = {
  backups: () => call<Backups>("GET", "/backups"),
  setSystemBackups: (body: { enabled: boolean; hour: number; keepLocal: number; targets: TargetInput[] }) => call<Backups>("PUT", "/backups/system", body),
  setAppBackups: (body: { local: boolean; keepLocal: number; targets: TargetInput[] }) => call<Backups>("PUT", "/backups/apps", body),
  setBackupPolicy: (service: string, body: { enabled: boolean; hour: number; databases: string[]; volumes: string[]; sqlite: string[]; bucket: boolean; targets: TargetInput[] | null }) =>
    call<Backups>("PUT", `/backups/apps/services/${encodeURIComponent(service)}`, body),
  storage: () => call<{ locations: StorageLocation[] }>("GET", "/storage"),
  saveStorage: (id: string | null, body: StorageInput) => call<StorageLocation>(id ? "PUT" : "POST", id ? `/storage/${id}` : "/storage", body),
  testStorage: (body: StorageInput & { id?: string }) => call<{ ok: boolean }>("POST", "/storage/test", body),
  hostKey: (host: string, port: number) => call<{ hostKey: string; fingerprint: string }>("POST", "/storage/hostkey", { host, port }),
  retryCopies: (storage: string) => call<{ ok: boolean }>("POST", "/backups/copies/retry", { storage }),
  backupRuns: (kind: BackupKind, before: string, service?: string) =>
    call<{ runs: BackupRun[] }>("GET", `/backups/${kind}/runs?before=${before}${service ? `&service=${encodeURIComponent(service)}` : ""}`),
  deleteStorage: (id: string) => call<void>("DELETE", `/storage/${id}`),
  sqliteFiles: (service: string) => call<{ files: { name: string; size: number }[] }>("GET", `/backups/apps/services/${encodeURIComponent(service)}/sqlite`),
  runBackup: (kind: BackupKind, services?: string[]) => call<BackupRun>("POST", "/backups/run", { kind, services }),
  backupKey: () => call<{ backupKey: string }>("GET", "/backups/key"),
  restoreBackup: (body: { run: string; file: string; service: string; database?: string; newDatabase?: boolean; volume?: string; from?: string }) =>
    call<Operation>("POST", "/backups/restore", body, true),
  drills: () => call<Drills>("GET", "/backups/drills"),
  setDrills: (c: DrillConfig) => call<Drills>("PUT", "/backups/drills", c),
  runDrill: () => call<Drill>("POST", "/backups/drills/run"),
};
