import { call } from "./client";
import type { SystemInfo } from "./system";

export interface PortRange { from: number; to: number; external?: number }

export interface PublishedPort {
  service: string; serviceId: string; port: number; target?: string; public: number; public6: number; external: number;
  deployed: boolean; listening: boolean; error?: string; listening6: boolean; error6?: string; active: number;
}

export interface PortsView { settings: { ipv4?: PortRange[] }; address: { ipv4: string; ipv6: string }; ports: PublishedPort[] }
export interface CertStatus { state: "none" | "issuing" | "ok" | "error"; message?: string; at: string; notAfter?: string; issuer?: string }

export interface Platform {
  domain: string; example?: string; certificate: CertStatus; dns?: DNSHost; covered: boolean; issuing: boolean;
  hosts: { host: string; serviceId: string; shadowed?: boolean }[];
}

export interface Route { host: string; paths?: string[]; upstream: string; tls: boolean; serviceId: string; stopped?: boolean; redirect?: { url: string; permanent?: boolean }; guard?: { mode?: string; allow?: string[]; open?: string[] } }
export interface Certificate { host: string; issuer: string; notBefore: string; notAfter: string; staging?: boolean; dns?: boolean; state?: "issuing" | "error"; message?: string }
export interface DNSConnection { id: string; provider: string; name: string; zones: string[]; error?: string; createdAt: string }

export interface DNSHost {
  host: string; serviceId: string; zone?: string; connection?: string;
  state: "ok" | "created" | "updated" | "conflict" | "no_zone" | "local" | "no_address" | "other_account" | "error";
  message: string; proxied: boolean; tunnel?: boolean; checkedAt: string;
}

export interface Tunnel {
  enabled: boolean; id?: string; name?: string; connection?: string; connectionId?: string; cname?: string; origin?: string;
  status?: string; connections: { colo: string; originIp?: string; openedAt: string }[]; hosts: string[]; createdAt?: string; error?: string;
}

export interface ZoneRecord { id: string; type: string; name: string; content: string; proxied: boolean; comment?: string; managed: boolean; service?: string }
export interface DNSOverview { connections: DNSConnection[]; address: { ipv4: string; ipv6: string }; hosts: DNSHost[] }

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

export interface AccessView { passwordSet: boolean; warnings?: string[] }

export interface UptimeReport {
  target: string; state: "up" | "down" | "unknown"; checks: number; percent: number | null; averageMs: number; lastAt?: string; lastError?: string;
  buckets: { at: string; checks: number; failed: number; ms: number }[]; incidents: { from: string; to?: string; error: string }[];
}

export const edgeApi = {
  access: (id: string) => call<AccessView>("GET", `/services/${encodeURIComponent(id)}/access`),
  setAccess: (id: string, password: string) => call<AccessView>("PUT", `/services/${encodeURIComponent(id)}/access`, { password }),
  uptime: (id: string, range: string) => call<{ range: string; targets: UptimeReport[] }>("GET", `/services/${encodeURIComponent(id)}/uptime?range=${range}`),
  tunnel: () => call<Tunnel>("GET", "/dns/tunnel"),
  enableTunnel: (connectionId: string) => call<Tunnel>("POST", "/dns/tunnel", { connectionId }),
  disableTunnel: () => call<Tunnel>("DELETE", "/dns/tunnel"),
  restartTunnelAgent: () => call<Tunnel>("POST", "/dns/tunnel/agent"),
  zoneRecords: (zone: string) => call<ZoneRecord[]>("GET", `/dns/zones/${zone}/records`),
  deleteZoneRecord: (zone: string, id: string) => call<ZoneRecord>("DELETE", `/dns/zones/${zone}/records/${id}`),
  setPanelDomain: (host: string) => call<SystemInfo>("PUT", "/system/panel-domain", { host }),
  platform: () => call<Platform>("GET", "/system/platform-domain"),
  setPlatform: (domain: string) => call<Platform>("PUT", "/system/platform-domain", { domain }),
  renewPlatformCert: () => call<Platform>("POST", "/system/platform-domain/certificate"),
  ports: () => call<PortsView>("GET", "/system/ports"),
  setPorts: (body: { ipv4: PortRange[] }) => call<PortsView>("PUT", "/system/ports", body),
  dns: () => call<DNSOverview>("GET", "/dns"),
  addDNSConnection: (provider: string, name: string, token: string) => call<DNSOverview>("POST", "/dns/connections", { provider, name, token }),
  removeDNSConnection: (id: string) => call<DNSOverview>("DELETE", `/dns/connections/${id}`),
  setDNSAddress: (ipv4: string, ipv6: string) => call<DNSOverview>("PUT", "/dns/address", { ipv4, ipv6 }),
  detectDNSAddress: () => call<{ ipv4: string }>("POST", "/dns/address/detect"),
  syncDNS: () => call<DNSOverview>("POST", "/dns/sync"),
  takeOverDNS: (host: string) => call<DNSOverview>("POST", "/dns/takeover", { host }),
  certificates: () => call<Record<string, Certificate>>("GET", "/certificates"),
  issueCertificate: (host: string) => call<Certificate>("POST", "/certificates", { host }),
  routes: () => call<Route[]>("GET", "/routes"),
  traffic: (id: string, range: string) => call<TrafficReport>("GET", `/services/${encodeURIComponent(id)}/traffic?range=${range}`),
  projectTraffic: (ref: string, range: string, env?: string) =>
    call<{ report: TrafficReport; services: Record<string, { totals: TrafficSummary; spark: number[] }> }>("GET",
      `/projects/${encodeURIComponent(ref)}/traffic?range=${range}${env ? `&environment=${encodeURIComponent(env)}` : ""}`),
  trafficSettings: () => call<{ enabled: boolean }>("GET", "/system/traffic"),
  setTrafficSettings: (enabled: boolean) => call<{ enabled: boolean }>("PUT", "/system/traffic", { enabled }),
};
