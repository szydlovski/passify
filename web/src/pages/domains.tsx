import { useState } from "react";
import { Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type DNSHost, type Route, type Service } from "../api";
import { DNSPill, TakeOver, useDNS } from "../dns";
import { Crumbs, describeError, Empty, Icon, Sheet, useDomainHref, useToast } from "../ui";
import { Skel, SkelRows, Waiting } from "../loading";

interface Domain { host: string; routes: Route[]; dns?: DNSHost }
type Health = { tone: "ok" | "warn" | "bad" | "idle"; label: string; why?: string };

// health folds routes, HTTPS and DNS into the one status a domain row shows.
function health(d: Domain): Health {
  const h = d.dns;
  if (h?.state === "error") return { tone: "bad", label: "DNS error", why: h.message };
  if (h?.state === "conflict") return { tone: "warn", label: "DNS conflict", why: h.message };
  if (h?.state === "other_account") return { tone: "warn", label: "Other Cloudflare account", why: h.message };
  if (h?.state === "no_address") return { tone: "warn", label: "Needs server IP", why: h.message };
  if (d.routes.every((r) => r.redirect)) return { tone: h && h.state !== "no_zone" ? "ok" : "idle", label: "Redirect", why: "Sends visitors to another address, with the same path." };
  if (d.routes.every((r) => r.stopped)) return { tone: "warn", label: "Stopped", why: "Every service on it is stopped, so it answers 503." };
  if (h?.state === "local") return { tone: "idle", label: "Local" };
  if (!h || h.state === "no_zone") return { tone: "idle", label: "DNS not managed", why: "Point its DNS at this server yourself." };
  return { tone: "ok", label: "Working" };
}

export function Domains({ embedded }: { embedded?: boolean } = {}) {
  const routes = useQuery({ queryKey: ["routes"], queryFn: api.routes });
  const services = useQuery({ queryKey: ["services"], queryFn: api.services });
  const dns = useDNS().data;
  const qc = useQueryClient();
  const toast = useToast();
  const [syncing, setSyncing] = useState(false);
  const [open, setOpen] = useState<string | null>(null);
  const [filter, setFilter] = useState<"all" | "attention">("all");
  const byId = new Map((services.data ?? []).map((s) => [s.id, s]));
  const dnsByHost = new Map((dns?.hosts ?? []).map((h) => [h.host, h]));
  const managed = (dns?.connections.length ?? 0) > 0;
  const grouped = new Map<string, Route[]>();
  // Passify's own sign-in pages on a protected domain aren't a service.
  for (const r of (routes.data ?? []).filter((x) => x.serviceId !== "passify-preview")) grouped.set(r.host, [...(grouped.get(r.host) ?? []), r]);
  const domains: Domain[] = [...grouped].sort(([a], [b]) => a.localeCompare(b)).map(([host, rs]) => ({
    host, dns: dnsByHost.get(host.toLowerCase()),
    routes: rs.sort((a, b) => (b.paths?.[0] ?? "").length - (a.paths?.[0] ?? "").length),
  }));
  const needs = domains.filter((d) => ["bad", "warn"].includes(health(d).tone));
  const shown = filter === "attention" ? needs : domains;
  const current = domains.find((d) => d.host === open);

  const sync = async () => {
    setSyncing(true);
    try {
      qc.setQueryData(["dns"], await api.syncDNS());
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    }
    setSyncing(false);
  };

  const Head = embedded ? "div" : "h1";
  return (
    <>
      {!embedded && <div className="topbar"><Crumbs items={[{ label: "Domains" }]} /></div>}
      <div className="page-head">
        <div>
          <Head className={embedded ? "card-title" : undefined}>Routed domains</Head>
          <div className="muted" style={{ fontSize: 13, marginTop: 6 }}>
            {routes.data ? <>{domains.length} {domains.length === 1 ? "domain" : "domains"}</> : <Skel w={70} />}
            {needs.length > 0 && <> · <span style={{ color: "var(--warn)" }}>{needs.length} need attention</span></>}
            {dns && !managed && <> · <Link to="/settings/network">Connect Cloudflare</Link> to manage DNS</>}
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
      {!routes.data ? <Waiting q={routes} what="the domains" skel={<SkelRows />} /> : domains.length === 0 ? (
        <Empty title="No domains routed">Give a deployed service a domain and it appears here.</Empty>
      ) : (
        <>
          {needs.length > 0 && (
            <div className="seg sm" style={{ marginBottom: 12 }}>
              <button type="button" className={filter === "all" ? "on" : ""} onClick={() => setFilter("all")}>All</button>
              <button type="button" className={filter === "attention" ? "on" : ""} onClick={() => setFilter("attention")}>Needs attention</button>
            </div>
          )}
          <div className="card dom-list">
            {shown.map((d) => {
              const st = health(d);
              const svcs = d.routes.map((r) => byId.get(r.serviceId)?.name ?? (r.serviceId === "passify" ? "Passify panel" : "—"));
              return (
                <button key={d.host} type="button" className="dom-row" onClick={() => setOpen(d.host)}>
                  <div style={{ minWidth: 0, flex: 1 }}>
                    <div className="dom-host">{d.host}</div>
                    <div className="muted" style={{ fontSize: 13 }}>
                      {svcs.length > 2 ? `${svcs.length} services` : svcs.join(" · ")}
                    </div>
                  </div>
                  {d.routes.some((r) => r.tls) || d.dns?.tunnel ? <span className="faint" title="HTTPS"><Icon name="lock" size={14} /></span> : null}
                  <span className={"pill " + st.tone} title={st.why}>{st.label}</span>
                </button>
              );
            })}
          </div>
        </>
      )}
      {current && <DomainSheet d={current} byId={byId} onClose={() => setOpen(null)} />}
    </>
  );
}

function DomainSheet({ d, byId, onClose }: { d: Domain; byId: Map<string, Service>; onClose: () => void }) {
  const href = useDomainHref();
  const srv = useQuery({ queryKey: ["servers"], queryFn: api.servers }).data?.[0];
  const h = d.dns;
  const tls = d.routes.some((r) => r.tls);
  const st = health(d);
  return (
    <Sheet title={d.host} onClose={onClose}>
      <div style={{ display: "flex", alignItems: "center", gap: 8, marginBottom: 16 }}>
        <span className={"pill " + st.tone}>{st.label}</span>
        <a className="btn sm" href={href(d.host, "", tls || !!h?.tunnel)} target="_blank" rel="noreferrer">Open <Icon name="external" size={12} /></a>
      </div>
      {st.why && <div className="muted" style={{ fontSize: 13, marginBottom: 16 }}>{st.why}</div>}

      <div className="section-label">Routes</div>
      <div className="dom-routes">
        {d.routes.map((r, i) => {
          const s = byId.get(r.serviceId);
          return (
            <div key={i} className="dom-route">
              <span className="mono" style={{ fontSize: 12.5 }}>{r.paths?.length ? r.paths.join(", ") : d.routes.length > 1 ? "/ (everything else)" : "/"}</span>
              <span>{s ? <Link to={`/p/${s.project}/${s.environment}/${s.name}`}><span className="muted">{s.project} / </span>{s.name}</Link>
                : r.serviceId === "passify" ? <Link to="/settings/domains">Passify panel</Link> : "—"}</span>
              <span className="mono muted" style={{ fontSize: 12 }}>{r.redirect ? `redirects to ${r.redirect.url.replace("https://", "")}` : r.stopped ? <span style={{ color: "var(--warn)" }}>stopped · 503</span> : r.upstream}{r.guard && <> · {r.guard.mode === "password" ? "password" : r.guard.mode === "signin" ? "sign-in" : "some addresses only"}</>}</span>
            </div>
          );
        })}
      </div>
      {d.routes.length > 1 && <div className="muted" style={{ fontSize: 12, marginTop: 6 }}>The longest matching path wins.</div>}

      <dl className="kv" style={{ marginTop: 20 }}>
        <div>
          <dt>HTTPS</dt>
          <dd>{h?.tunnel ? "Cloudflare, through the tunnel" : tls ? "Let's Encrypt, renewed automatically" : "HTTP only"}</dd>
        </div>
        <div>
          <dt>DNS</dt>
          <dd><DNSPill h={h} /></dd>
        </div>
        {srv && srv.httpPort !== 80 && (
          <div>
            <dt>Proxy ports</dt>
            <dd className="mono">{srv.httpPort} / {srv.httpsPort}</dd>
          </div>
        )}
      </dl>
      {h && !["ok", "local"].includes(h.state) && h.message && <div className="muted" style={{ fontSize: 13, marginTop: 12 }}>{h.message}</div>}
      {h && <div style={{ marginTop: 12 }}><TakeOver h={h} /></div>}
    </Sheet>
  );
}
