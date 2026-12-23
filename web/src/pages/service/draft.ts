import type { Domain, Spec } from "../../api";

// Settings live in one draft shared by the Domains, Variables, Volumes,
// Compose and Settings tabs, so edits on several tabs are reviewed and saved
// together from the floating bar.
// A row with platform set is the service's generated address (host "").
export type DomainRow = Domain & { pathsText: string; platform?: boolean };

export type Draft = Omit<Spec, "domains"> & { domains: DomainRow[] };

export function toDraft(sp: Spec): Draft {
  return { ...structuredClone(sp), domains: (sp.domains ?? []).map((d) => ({ ...d, pathsText: (d.paths ?? []).join(", "), ...(d.host ? {} : { platform: true }) })) };
}

export function fromDraft(d: Draft): Spec {
  const out: Spec = { ...d, domains: undefined };
  const domains = d.domains.filter((x) => x.platform || x.host.trim()).map(({ pathsText, platform, ...x }) => {
    const paths = pathsText.split(",").map((p) => p.trim()).filter(Boolean);
    const o: Domain = { ...x, host: platform ? "" : x.host.trim().toLowerCase(), port: Number(x.port) || 80 };
    if (o.redirect) {
      o.port = 0;
      delete o.target; delete o.access; delete o.allow; delete o.open; delete o.uptime;
      if (!o.redirect.permanent) o.redirect = { to: o.redirect.to };
    }
    if (o.uptime) o.uptime = { ...(o.uptime.path ? { path: o.uptime.path } : {}), ...(o.uptime.status ? { status: o.uptime.status } : {}) };
    for (const k of ["access", "allow", "open", "headers", "strictHttps", "uptime", "https", "proxied"] as const) if (o[k] === undefined) delete o[k];
    if (platform) { delete o.proxied; delete o.https; }
    if (o.https === false) delete o.strictHttps; // its box is hidden then
    if (paths.length) o.paths = paths; else delete o.paths;
    return o;
  });
  if (domains.length) out.domains = domains; else delete out.domains;
  if (out.env && !Object.keys(out.env).length) delete out.env;
  if (out.git?.watchPaths) {
    const w = out.git.watchPaths.map((p) => p.trim()).filter(Boolean);
    out.git = { ...out.git, watchPaths: w.length ? w : undefined };
    if (!w.length) delete out.git.watchPaths;
  }
  if (out.volumes) {
    out.volumes = out.volumes.filter((v) => v.target.trim());
    if (!out.volumes.length) delete out.volumes;
  }
  if (out.files) {
    out.files = out.files.filter((f) => f.target.trim()).map((f) => {
      const o = { ...f, target: f.target.trim() };
      if (!o.secret) delete o.secret;
      if (!o.service) delete o.service;
      if (!o.mode) delete o.mode;
      return o;
    });
    if (!out.files.length) delete out.files;
  }
  if (out.database?.databases) {
    const dbs = out.database.databases.filter((d) => d.name.trim()).map((d) => {
      const o = { ...d, name: d.name.trim() };
      if (!o.user?.trim()) delete o.user;
      return o;
    });
    out.database = { ...out.database, databases: dbs.length ? dbs : undefined };
    if (!dbs.length) delete out.database.databases;
  }
  if (out.cron) {
    out.cron = out.cron.filter((j) => j.name.trim() || j.command.trim());
    if (!out.cron.length) delete out.cron;
  }
  if (out.ports) {
    out.ports = out.ports.filter((p) => p.port > 0).map((p) => {
      const o = { ...p };
      if (!o.public) delete o.public;
      if (!o.public6) delete o.public6;
      if (!o.target) delete o.target;
      return o;
    });
    if (!out.ports.length) delete out.ports;
  }
  if (out.build) {
    if (out.build.args && !Object.keys(out.build.args).length) delete out.build.args;
    if (out.build.secrets && !Object.keys(out.build.secrets).length) delete out.build.secrets;
  }
  return out;
}

// stable stringifies with sorted keys, so field order never counts as a change.
export function stable(v: unknown): string {
  return JSON.stringify(v, (_, x) => (x && typeof x === "object" && !Array.isArray(x) ? Object.fromEntries(Object.entries(x).sort(([a], [b]) => a.localeCompare(b))) : x));
}

export type Edit = { draft: Draft; set: (fn: (d: Draft) => Draft) => void; locked: boolean; dirty?: boolean };
