import { useState } from "react";
import { Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Service } from "../../api";
import { describeError, Empty, Icon, isLocalHost, useDomainHref, useToast } from "../../ui";
import { DNSPill, managedZone, TakeOver, useDNS } from "../../dns";
import { PortsCard } from "../../serviceExtras";
import { applyOptions, DomainOptions, RedirectField, RedirectPermanent, twinOf } from "../../domainOptions";
import type { DomainRow, Edit } from "./draft";

export function DomainsTab({ s, e }: { s: Service; e: Edit }) {
  const dns = useDNS().data;
  const certs = useQuery({
    queryKey: ["certificates"], queryFn: api.certificates, staleTime: 30_000,
    refetchInterval: (q) => Object.values(q.state.data ?? {}).some((c) => c.state === "issuing") ? 3000 : false,
  }).data;
  const href = useDomainHref();
  const savedHosts = new Set((s.spec?.domains ?? []).map((d) => d.host.toLowerCase()));
  const deployed = s.deployedRevision > 0;
  const rows = e.draft.domains;
  const set = (i: number, patch: Partial<DomainRow>) => e.set((d) => ({ ...d, domains: d.domains.map((x, j) => (j === i ? { ...x, ...patch } : x)) }));
  const options = (i: number, patch: Partial<DomainRow>) => e.set((d) => ({ ...d, domains: applyOptions(d.domains, i, patch) }));
  const addRedirect = (from: string, to: string, plain = false) => e.set((d) => ({ ...d, domains: [...d.domains, { host: from, port: 0, pathsText: "", redirect: { to: plain ? `http://${to}` : to }, ...(plain ? { https: false } : {}) }] }));
  const served = rows.filter((d) => !d.redirect);
  const add = (platform = false) => e.set((d) => ({ ...d, domains: [...d.domains, { host: "", port: d.domains.find((x) => !x.redirect)?.port || (s.kind === "bucket" ? 3902 : s.kind === "compose" || s.kind === "static" ? 80 : 3000), pathsText: "", target: d.domains.find((x) => !x.redirect)?.target, ...(platform ? { platform: true } : {}) }] }));
  const platform = useQuery({ queryKey: ["platform"], queryFn: api.platform, staleTime: 60_000 }).data?.domain ?? "";
  const generated = platform ? `${s.name}-${s.environment}-${s.project}.${platform}` : "";
  const hasPlatform = rows.some((d) => d.platform);
  const platformSaved = (s.spec?.domains ?? []).some((d) => !d.host);
  const aliases = (s.urls ?? []).filter((u) => platform && new URL(u).host.endsWith("." + platform) && !(platformSaved && new URL(u).host === generated));
  const ports = s.kind !== "static" && !s.spec?.bucket?.shared && (
    <PortsCard s={s} value={e.draft.ports ?? []} saved={s.spec?.ports ?? []} onChange={(p) => e.set((d) => ({ ...d, ports: p }))} />
  );
  if (s.kind === "database") return <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>{ports}</div>;
  const portField = (d: DomainRow, i: number) => d.redirect ? null : s.kind === "bucket" ? (
    <label className="field" style={{ flex: "1 1 140px" }}><span>Serves</span>
      <select className="select" value={d.port === 3902 ? 3902 : 3900} onChange={(ev) => set(i, { port: Number(ev.target.value) })}>
        <option value={3900}>S3 API</option>
        <option value={3902}>Public files (read-only)</option>
      </select></label>
  ) : s.kind !== "static" && (
    <label className="field" style={{ flex: "1 1 80px" }}><span>Port</span>
      <input className="input mono" value={String(d.port)} inputMode="numeric" onChange={(ev) => set(i, { port: Number(ev.target.value.replace(/\D/g, "")) })} /></label>
  );

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>
      <div className="muted" style={{ fontSize: 13, maxWidth: 760, lineHeight: 1.55 }}>
        {s.kind === "static" ? "Each domain serves the site's files." : "Each domain sends its traffic to a port of this service."} Passify's proxy gets an HTTPS certificate from Let's Encrypt and renews it.
        {dns && dns.connections.length > 0 ? " Domains in a connected Cloudflare zone get their DNS record from Passify too." : <> Connect Cloudflare in <Link to="/settings/network">Settings</Link> and Passify also creates the DNS records.</>}
      </div>
      {rows.length === 0 && (
        <Empty title="No domains" action={<div style={{ display: "flex", gap: 8 }}>
          <button type="button" className="btn primary" onClick={() => add()}>Add domain</button>
          {platform && <button type="button" className="btn" onClick={() => add(true)}>Use {generated.length > 40 ? "a platform address" : generated}</button>}
        </div>}>
          {s.kind === "app" ? <>Without one, {s.name} is a worker: it runs without a public address, and other services in {s.environment} reach it at <span className="mono">{s.name}</span>.</> :
            <>Without one, {s.name} is only reachable by other services in {s.environment}, at <span className="mono">{s.name}</span>.</>}
        </Empty>
      )}
      {rows.map((d, i) => {
        if (d.platform) {
          return (
            <div key={i} className="card card-pad domain-card">
              <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
                <label className="field" style={{ flex: "3 1 220px" }}><span>Platform address</span>
                  <input className="input mono" value={generated || "set a platform domain in Settings → Server"} disabled /></label>
                <label className="field" style={{ flex: "2 1 140px" }}><span>Paths</span>
                  <input className="input mono" value={d.pathsText} onChange={(ev) => set(i, { pathsText: ev.target.value })} placeholder="/ (everything)" /></label>
                {s.kind === "compose" && (
                  <label className="field" style={{ flex: "1 1 110px" }}><span>Compose service</span>
                    <input className="input mono" value={d.target ?? ""} onChange={(ev) => set(i, { target: ev.target.value || undefined })} /></label>
                )}
                {portField(d, i)}
                <button type="button" className="icon-btn" style={{ marginBottom: 5 }} aria-label="Remove platform address" title="Remove"
                  onClick={() => e.set((x) => ({ ...x, domains: x.domains.filter((_, j) => j !== i) }))}><Icon name="x" size={15} /></button>
              </div>
              <div className="muted" style={{ fontSize: 12 }}>
                Covered by the platform domain's wildcard record and certificate, so there's nothing to set up.
                {s.deployedRevision > 0 && generated && platformSaved && <> Open <a href={`https://${generated}`} target="_blank" rel="noreferrer">https://{generated}</a></>}
              </div>
              <DomainOptions d={d} set={(p) => options(i, p)} tls />
            </div>
          );
        }
        const host = d.host.trim().toLowerCase();
        const zone = host ? managedZone(dns, host) : null;
        const h = dns?.hosts.find((x) => x.host === host);
        const cert = certs?.[host];
        const isSaved = savedHosts.has(host);
        const twin = d.redirect ? "" : twinOf(host);
        return (
          <div key={i} className="card card-pad domain-card">
            <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
              <label className="field" style={{ flex: "3 1 220px" }}><span>Domain</span>
                <input className="input" value={d.host} onChange={(ev) => set(i, { host: ev.target.value })} placeholder="app.example.com" autoFocus={!d.host} /></label>
              <label className="field" style={{ flex: "2 1 140px" }}><span>Paths</span>
                <input className="input mono" value={d.pathsText} onChange={(ev) => set(i, { pathsText: ev.target.value })} placeholder="/ (everything)" /></label>
              {d.redirect && <RedirectField d={d} set={(p) => set(i, p)} />}
              {s.kind === "compose" && !d.redirect && (
                <label className="field" style={{ flex: "1 1 110px" }}><span>Compose service</span>
                  <input className="input mono" value={d.target ?? ""} onChange={(ev) => set(i, { target: ev.target.value || undefined })} /></label>
              )}
              {portField(d, i)}
              <button type="button" className="icon-btn" style={{ marginBottom: 5 }} aria-label={`Remove ${d.host || "domain"}`} title="Remove"
                onClick={() => e.set((x) => ({ ...x, domains: x.domains.filter((_, j) => j !== i) }))}><Icon name="x" size={15} /></button>
            </div>
            <div className="row" style={{ gap: 18, flexWrap: "wrap" }}>
              <label className="check"><input type="checkbox" checked={d.https !== false} onChange={(ev) => set(i, { https: ev.target.checked ? undefined : false })} /> HTTPS</label>
              {zone && (
                <label className="check" title="Send traffic through Cloudflare's proxy (orange cloud). Leave off unless you want Cloudflare's CDN or protection.">
                  <input type="checkbox" checked={!!d.proxied} onChange={(ev) => set(i, { proxied: ev.target.checked || undefined })} /> Through Cloudflare's proxy
                </label>
              )}
              {d.redirect && <RedirectPermanent d={d} set={(p) => set(i, p)} />}
              {twin && !rows.some((x) => x.host.trim().toLowerCase() === twin) && (
                <button type="button" className="btn sm" onClick={() => addRedirect(twin, host, d.https === false)}>Add {twin.startsWith("www.") ? "www" : twin} and redirect it</button>
              )}
            </div>
            <DomainOptions d={d} set={(p) => options(i, p)} tls={d.https !== false} />

            {host && (
              <div className="domain-status">
                <StatusLine icon="cloud" title="DNS">
                  {isLocalHost(host) ? <>No DNS needed: <span className="mono">.localhost</span> names reach this computer.</> :
                    zone ? (
                      <>
                        Managed by Passify through <b>{zone.connection}</b> (zone <span className="mono">{zone.zone}</span>).{" "}
                        {!isSaved ? "The record is created when you save and deploy." :
                          h ? <><DNSPill h={h} /> <span className="muted">{h.state === "ok" || h.state === "created" || h.state === "updated" ? "" : h.message}</span> <TakeOver h={h} /></> : "Checked on the next sync."}
                      </>
                    ) : (
                      <>You manage this record: point <span className="mono">{host}</span> at this server{dns?.address.ipv4 ? <> (<span className="mono">{dns.address.ipv4}</span>)</> : ""}.{" "}
                        {dns && dns.connections.length === 0 && <Link to="/settings/network">Connect Cloudflare</Link>}</>
                    )}
                </StatusLine>
                <StatusLine icon="lock" title="Certificate">
                  {d.https === false ? "None: served over plain HTTP." :
                    isLocalHost(host) ? "Caddy's local certificate authority (browsers will warn)." :
                      cert?.state === "issuing" ? <><span className="spinner" /> Getting it through the {zone?.zone ?? "domain's"} zone, about a minute…</> :
                      cert && Date.parse(cert.notAfter) > Date.now() ? (
                        <>{cert.issuer}{cert.staging ? " (staging)" : ""} · expires {new Date(cert.notAfter).toLocaleDateString()}{" "}
                          <span className="muted">({Math.round((Date.parse(cert.notAfter) - Date.now()) / 86_400_000)} days, renewed automatically about 30 days before)</span></>
                      ) : (
                        <>
                          {cert?.state === "error" ? <span style={{ color: "var(--warn)" }}>Couldn't get it through DNS: {cert.message}</span> :
                            !isSaved || !deployed ? "Requested from Let's Encrypt once this is saved and deployed." :
                              "Not issued yet. Let's Encrypt issues it once DNS points here and ports 80 and 443 are reachable."}
                          {zone && <> <GetCertificate host={host} again={cert?.state === "error"} /></>}
                        </>
                      )}
                </StatusLine>
                {isSaved && deployed && (
                  <StatusLine icon="external" title="Open">
                    <a href={href(host, (d.pathsText.split(",")[0] || "").trim(), d.https !== false)} target="_blank" rel="noreferrer">{href(host, (d.pathsText.split(",")[0] || "").trim(), d.https !== false)}</a>
                  </StatusLine>
                )}
              </div>
            )}
          </div>
        );
      })}
      {rows.length > 0 && (
        <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
          <button type="button" className="btn sm" onClick={() => add()}><Icon name="plus" size={13} /> Add domain</button>
          <button type="button" className="btn sm" onClick={() => addRedirect("", served.find((d) => d.host)?.host.trim().toLowerCase() ?? "")}><Icon name="plus" size={13} /> Add redirect</button>
          {platform && !hasPlatform && <button type="button" className="btn sm" onClick={() => add(true)}><Icon name="plus" size={13} /> Add platform address</button>}
        </div>
      )}
      {aliases.length > 0 && (
        <div className="muted" style={{ fontSize: 12 }}>
          Also answers at {aliases.map((u, i) => <span key={u}>{i ? ", " : ""}<a href={u} target="_blank" rel="noreferrer">{u.replace(/^https?:\/\//, "")}</a></span>)}, the platform's copy of its custom domains.
        </div>
      )}
      {ports}
    </div>
  );
}

// GetCertificate gets a host's certificate through its connected zone, so a
// domain that is still live elsewhere can move here without an HTTPS gap.
function GetCertificate({ host, again }: { host: string; again: boolean }) {
  const qc = useQueryClient();
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const go = async () => {
    setBusy(true);
    try {
      await api.issueCertificate(host);
      await qc.invalidateQueries({ queryKey: ["certificates"] });
    } catch (err) {
      toast({ ...describeError(err), bad: true });
    }
    setBusy(false);
  };
  return (
    <button type="button" className="btn sm" disabled={busy} onClick={go}
      title="Passify proves the domain is yours with a DNS record, so this works before the domain points at this server.">
      {again ? "Try again" : "Get certificate now"}
    </button>
  );
}

function StatusLine({ icon, title, children }: { icon: string; title: string; children: React.ReactNode }) {
  return (
    <div className="status-line">
      <span className="status-icon"><Icon name={icon} size={14} /></span>
      <span className="status-title">{title}</span>
      <span className="status-text">{children}</span>
    </div>
  );
}
