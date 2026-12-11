import { useState } from "react";
import { Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import { DNSPill, TakeOver, useDNS } from "../dns";
import { Crumbs, describeError, Empty, useDomainHref, useToast } from "../ui";

export function Domains() {
  const routes = useQuery({ queryKey: ["routes"], queryFn: api.routes });
  const services = useQuery({ queryKey: ["services"], queryFn: api.services });
  const dns = useDNS().data;
  const href = useDomainHref();
  const srv = useQuery({ queryKey: ["servers"], queryFn: api.servers }).data?.[0];
  const qc = useQueryClient();
  const toast = useToast();
  const [syncing, setSyncing] = useState(false);
  const byId = new Map((services.data ?? []).map((s) => [s.id, s]));
  const dnsByHost = new Map((dns?.hosts ?? []).map((h) => [h.host, h]));
  const rows = [...(routes.data ?? [])].sort((a, b) => a.host.localeCompare(b.host) || (b.paths?.[0] ?? "").length - (a.paths?.[0] ?? "").length);
  const managed = (dns?.connections.length ?? 0) > 0;
  const groups = [...rows.reduce((m, r) => m.set(r.host, [...(m.get(r.host) ?? []), r]), new Map<string, typeof rows>())];

  const sync = async () => {
    setSyncing(true);
    try {
      qc.setQueryData(["dns"], await api.syncDNS());
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    }
    setSyncing(false);
  };

  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Domains" }]} /></div>
      <div className="page-head">
        <div>
          <h1>Domains</h1>
          <div className="muted" style={{ fontSize: 13, marginTop: 6, maxWidth: 720, lineHeight: 1.55 }}>
            Every domain Passify's proxy answers for. A domain works once its DNS points at this server, and HTTPS
            certificates are then issued automatically.{" "}
            {managed
              ? "Domains in a connected Cloudflare zone get their records from Passify."
              : <><Link to="/settings/integrations">Connect Cloudflare</Link> and Passify creates the records for you.</>}{" "}
            Names ending in <span className="mono">.localhost</span> always point at your own computer.
            {srv && srv.httpPort !== 80 && <> This server's proxy listens on ports <span className="mono">{srv.httpPort}</span> and <span className="mono">{srv.httpsPort}</span>, so links include the port.</>}
          </div>
        </div>
        {managed && (
          <div className="actions">
            <button type="button" className="btn" disabled={syncing} onClick={sync}>
              {syncing ? <><span className="spinner" /> Checking…</> : "Check DNS now"}
            </button>
          </div>
        )}
      </div>
      {rows.length === 0 ? (
        <Empty title="No domains routed">Give a deployed service a domain and it appears here.</Empty>
      ) : (
        <div className="card table-wrap">
          <table className="t domains-t">
            <thead><tr><th>Domain</th><th>Path</th><th>Service</th><th>Upstream</th><th>HTTPS</th><th>DNS</th></tr></thead>
            <tbody>
              {groups.map(([host, rs]) => {
                const h = dnsByHost.get(host.toLowerCase());
                return rs.map((r, i) => {
                  const s = byId.get(r.serviceId);
                  const first = i === 0;
                  return (
                    <tr key={host + i} className={first ? "host-first" : "host-more"}>
                      {first && (
                        <td rowSpan={rs.length}>
                          <a href={href(host, "", r.tls || !!h?.tunnel)} target="_blank" rel="noreferrer" style={{ color: "#fff" }}>{host}</a>
                          {rs.length > 1 && <div className="faint" style={{ fontSize: 11 }}>{rs.length} services share this host</div>}
                        </td>
                      )}
                      <td className="mono" style={{ fontSize: 12.5 }}>{r.paths?.length ? r.paths.join(", ") : <span className="muted">{rs.length > 1 ? "/ (everything else)" : "/"}</span>}</td>
                      <td>{s ? <Link to={`/p/${s.project}/${s.environment}/${s.name}`} style={{ color: "var(--text-2)" }}><span className="muted">{s.project} / </span>{s.name}</Link>
                        : r.serviceId === "passify" ? <Link to="/settings/server" style={{ color: "var(--text-2)" }}>Passify panel</Link> : "—"}</td>
                      <td className="mono muted" style={{ fontSize: 12 }}>{r.stopped ? <span style={{ color: "var(--warn)" }}>stopped · 503</span> : r.upstream}</td>
                      {first && (
                        <td rowSpan={rs.length}>
                          {h?.tunnel ? <span className="pill ok" title="Cloudflare serves HTTPS and forwards through the tunnel">Cloudflare</span>
                            : r.tls ? <span className="pill ok">Let's Encrypt</span> : <span className="pill idle">HTTP only</span>}
                        </td>
                      )}
                      {first && (
                        <td rowSpan={rs.length}>
                          <div style={{ display: "flex", flexDirection: "column", gap: 4, alignItems: "flex-start" }}>
                            <DNSPill h={h} />
                            {h?.tunnel && h.state === "ok" && <span className="muted" style={{ fontSize: 12 }}>via Cloudflare Tunnel</span>}
                            {h && h.state !== "ok" && h.state !== "local" && <span className="muted" style={{ fontSize: 12, maxWidth: 320 }}>{h.message}</span>}
                            {h && <TakeOver h={h} />}
                          </div>
                        </td>
                      )}
                    </tr>
                  );
                });
              })}
            </tbody>
          </table>
          <div className="muted" style={{ fontSize: 12, padding: "0 18px 14px" }}>
            When several services share a host, the longest matching path wins; the service on <span className="mono">/</span> gets everything else.
          </div>
        </div>
      )}
    </>
  );
}
