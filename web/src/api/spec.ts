export type Kind = "app" | "static" | "compose" | "database" | "bucket";
export type Builder = "" | "dockerfile" | "railpack" | "none";
export type Engine = "postgres" | "mysql" | "mariadb" | "mongo" | "redis";

export interface Domain {
  host: string;
  paths?: string[];
  port: number;
  target?: string;
  https?: boolean; proxied?: boolean;
  redirect?: { to: string; permanent?: boolean };
  access?: "public" | "password" | "signin";
  allow?: string[]; open?: string[];
  headers?: Record<string, string>; strictHttps?: boolean;
  uptime?: { path?: string; status?: number };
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
  database?: { engine: Engine; version: string; image?: string; database?: string; user?: string; password?: string; databases?: PgDatabase[]; shared?: boolean; connections?: number };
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
  bucket?: { shared?: boolean; version?: string; name?: string; accessKey?: string; secretKey?: string; quota?: number; region?: string };
}

export interface CronJob { name: string; schedule: string; command: string; timeout?: number; paused?: boolean }
export interface PortSpec { port: number; public?: number; public6?: number; target?: string }
export interface PgDatabase { name: string; user?: string; password?: string }
export interface SpecFile { target: string; content: string; secret?: boolean; service?: string; mode?: string }
