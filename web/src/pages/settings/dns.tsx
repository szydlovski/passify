import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type ZoneRecord } from "../../api";
import { describeError, Dialog, Help, Icon, useConfirm, useToast } from "../../ui";
import { useDNS } from "../../dns";
import { SkelRows, Waiting } from "../../loading";

export function DNSCard() {
  const dns = useDNS();
  const qc = useQueryClient();
  const toast = useToast();
  const [adding, setAdding] = useState(false);
  const [name, setName] = useState("");
  const [token, setToken] = useState("");
  const [busy, setBusy] = useState(false);
  const ask = useConfirm();
  const [opened, setOpened] = useState(false);
  const [zone, setZone] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  if (!dns.data) return <Waiting q={dns} what="the DNS settings" />;

  const add = async (value = token) => {
    if (busy || !value.trim()) return;
    setBusy(true);
    setError(null);
    try {
      qc.setQueryData(["dns"], await api.addDNSConnection("cloudflare", name, value.trim()));
      setAdding(false);
      setName("");
      setToken("");
      toast({ title: "Cloudflare connected" });
    } catch (e) {
      const d = describeError(e);
      setError(d.title + (d.body ? ` ${d.body}` : ""));
    }
    setBusy(false);
  };
  const remove = async (c: { id: string; name: string; zones: string[] }) => {
    const ok = await ask({
      title: `Remove ${c.name}?`, danger: true, confirmLabel: "Remove", busyLabel: "Removing",
      body: <>Passify stops managing DNS in {c.zones.length === 1 ? <span className="mono">{c.zones[0]}</span> : `${c.zones.length} zones`}. Records it already made stay in Cloudflare and keep working; delete them there if you no longer need them.</>,
      run: async () => qc.setQueryData(["dns"], await api.removeDNSConnection(c.id)),
    });
    if (ok) toast({ title: "Connection removed" });
  };

  return (
    <div className="card card-pad">
      <div className="card-head">
        <div className="card-title" style={{ display: "flex", alignItems: "center", gap: 6 }}>
          DNS providers
          <Help>When a deployed service has a domain in a connected zone, Passify creates its record and keeps it pointing here.
            Passify only changes records it made. Existing records stay untouched until you choose to take one over.</Help>
        </div>
        {!adding && <button type="button" className="btn sm" onClick={() => setAdding(true)}>Add Cloudflare</button>}
      </div>
      <div className="muted" style={{ fontSize: 13 }}>Passify keeps DNS records for services' domains in connected zones.</div>

      {dns.data.connections.map((c) => (
        <div key={c.id} className="op-row" style={{ gap: 8 }}>
          <div className="top">
            <span style={{ fontWeight: 600 }}>{c.name} <span className="muted" style={{ fontWeight: 400 }}>· Cloudflare</span></span>
            <button type="button" className="btn sm" onClick={() => remove(c)}>Remove…</button>
          </div>
          <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
            {c.zones.map((z) => (
              <button key={z} type="button" className="zone-chip mono" title={`Every record in ${z}`} onClick={() => setZone(z)}>{z} <span className="faint">records</span></button>
            ))}
          </div>
          {c.error && <div className="error-box">{c.error}</div>}
        </div>
      ))}

      {adding && (
        <div className="op-row cf-wizard" style={{ gap: 14 }}>
          <div className="cf-step">
            <span className="cf-num">1</span>
            <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
              <div style={{ fontSize: 13, lineHeight: 1.55 }}>
                Create a token on Cloudflare. The link opens Cloudflare's own form with the name and permissions
                (<span className="mono">Zone · Read</span>, <span className="mono">DNS · Edit</span>, and <span className="mono">Cloudflare Tunnel · Edit</span> for the tunnel) already filled in.
                Pick which zones it covers, then <b>Create Token</b>. If the tunnel permission is missing from the form, add it under Account.
              </div>
              <div><a className="btn sm primary" href={cloudflareTokenURL()} target="_blank" rel="noreferrer" onClick={() => setOpened(true)}>
                Create token on Cloudflare <Icon name="external" size={13} /></a></div>
            </div>
          </div>
          <div className="cf-step">
            <span className="cf-num">2</span>
            <div style={{ display: "flex", flexDirection: "column", gap: 8, flex: 1 }}>
              <div style={{ fontSize: 13 }}>Copy the token Cloudflare shows and paste it here. Passify connects right away.</div>
              <input className="input mono" type="password" autoComplete="off" value={token} autoFocus={opened}
                placeholder="Paste the token" aria-label="Cloudflare API token" disabled={busy}
                onChange={(e) => setToken(e.target.value)}
                onPaste={(e) => { const t = e.clipboardData.getData("text").trim(); if (t) { e.preventDefault(); setToken(t); add(t); } }} />
              <label className="field">
                <span>Name <span className="faint">(optional)</span></span>
                <input className="input" value={name} placeholder="Named after its zones" onChange={(e) => setName(e.target.value)} />
              </label>
            </div>
          </div>
          {error && <div className="error-box">{error}</div>}
          <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
            <button type="button" className="btn" disabled={busy} onClick={() => { setAdding(false); setError(null); setToken(""); }}>Cancel</button>
            <button type="button" className="btn primary" disabled={!token.trim() || busy} onClick={() => add()}>
              {busy ? <><span className="spinner" /> Checking with Cloudflare…</> : "Connect"}
            </button>
            <span className="muted" style={{ fontSize: 12 }}>Checked against Cloudflare, then stored encrypted. Add one connection per account.</span>
          </div>
        </div>
      )}
      {zone && <ZoneRecordsDialog zone={zone} onClose={() => setZone(null)} />}
    </div>
  );
}

// ZoneRecordsDialog lists every record of a zone, so nothing Passify did
// (or didn't do) is hidden, and lets you delete records you don't need.
function ZoneRecordsDialog({ zone, onClose }: { zone: string; onClose: () => void }) {
  const q = useQuery({ queryKey: ["zone", zone], queryFn: () => api.zoneRecords(zone) });
  const services = useQuery({ queryKey: ["services"], queryFn: api.services }).data ?? [];
  const ask = useConfirm();
  const toast = useToast();
  const qc = useQueryClient();
  const [filter, setFilter] = useState("");
  const byId = new Map(services.map((s) => [s.id, s]));
  const rows = (q.data ?? []).filter((r) => !filter || (r.name + r.type + r.content).toLowerCase().includes(filter.toLowerCase()));
  const del = async (r: ZoneRecord) => {
    const ok = await ask({
      title: `Delete ${r.type} ${r.name}?`, danger: true, confirmLabel: "Delete record", busyLabel: "Deleting",
      body: <>Removes <span className="mono">{r.type} {r.name} → {r.content}</span> from Cloudflare. Anything using this name stops resolving.
        {r.managed && " Passify made this record: it comes back on the next DNS check while a service still uses the name."}</>,
      run: async () => { await api.deleteZoneRecord(zone, r.id); await qc.invalidateQueries({ queryKey: ["zone", zone] }); },
    });
    if (ok) toast({ title: "Record deleted", body: `${r.type} ${r.name}` });
  };
  return (
    <Dialog title={`Records in ${zone}`} onClose={onClose} footer={<button type="button" className="btn" onClick={onClose}>Close</button>}>
      <input className="input" placeholder="Filter" value={filter} onChange={(e) => setFilter(e.target.value)} aria-label="Filter records" />
      {!q.data && <Waiting q={q} what="the records" skel={<SkelRows />} />}
      {q.data && (
        <div className="table-wrap" style={{ maxHeight: 440, overflow: "auto" }}>
          <table className="t">
            <thead><tr><th>Name</th><th>Type</th><th>Points at</th><th>Owner</th><th /></tr></thead>
            <tbody>
              {rows.map((r) => {
                const svc = r.service ? byId.get(r.service) : undefined;
                return (
                  <tr key={r.id}>
                    <td className="mono" style={{ fontSize: 12 }}>{r.name}</td>
                    <td className="mono" style={{ fontSize: 12 }}>{r.type}{r.proxied && <span title="Proxied by Cloudflare"> <Icon name="cloud" size={12} /></span>}</td>
                    <td className="mono muted" style={{ fontSize: 12, maxWidth: 220, overflowWrap: "anywhere" }}>{r.content}</td>
                    <td style={{ fontSize: 12 }}>{r.managed ? <span className="pill ok">Passify{svc ? ` · ${svc.name}` : ""}</span> : <span className="muted">not Passify</span>}</td>
                    <td style={{ textAlign: "right" }}><button type="button" className="icon-btn" title="Delete" aria-label={`Delete ${r.name}`} onClick={() => del(r)}><Icon name="trash" size={14} /></button></td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </Dialog>
  );
}

// TunnelCard runs this server behind a Cloudflare Tunnel: no open ports,
// and Cloudflare serves HTTPS for every domain in that account.
export function TunnelCard() {
  const dns = useDNS();
  const t = useQuery({ queryKey: ["tunnel"], queryFn: api.tunnel, refetchInterval: 15_000 });
  const ask = useConfirm();
  const toast = useToast();
  const qc = useQueryClient();
  const [conn, setConn] = useState("");
  const cf = (dns.data?.connections ?? []).filter((c) => c.provider === "cloudflare");
  if (!cf.length) return null;
  if (!t.data) return <Waiting q={t} what="the tunnel" />;
  const v = t.data;
  const refresh = (x: unknown) => { qc.setQueryData(["tunnel"], x); qc.invalidateQueries({ queryKey: ["dns"] }); qc.invalidateQueries({ queryKey: ["routes"] }); };

  const enable = async () => {
    const c = cf.find((x) => x.id === (conn || cf[0].id))!;
    const ok = await ask({
      title: "Turn on the Cloudflare Tunnel?", confirmLabel: "Create tunnel", busyLabel: "Creating",
      body: <>Passify creates a tunnel in the account of <b>{c.name}</b> and runs <span className="mono">cloudflared</span> next to the proxy.
        Every routed domain in {c.zones.join(", ")} becomes a proxied CNAME to the tunnel, and Cloudflare serves HTTPS. No ports need to be open.</>,
      run: async () => refresh(await api.enableTunnel(c.id)),
    });
    if (ok) toast({ title: "Tunnel created" });
  };
  const disable = async () => {
    const ok = await ask({
      title: "Turn off the tunnel?", danger: true, confirmLabel: "Delete tunnel", busyLabel: "Deleting",
      body: <>Stops <span className="mono">cloudflared</span> and deletes the tunnel in Cloudflare. Its {v.hosts.length} domain(s) go back to A records,
        which only works if this server's public IP is set below and reachable.</>,
      run: async () => refresh(await api.disableTunnel()),
    });
    if (ok) toast({ title: "Tunnel deleted" });
  };

  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Cloudflare Tunnel</div>
          <div className="muted" style={{ fontSize: 13 }}>Reach this server through Cloudflare without opening ports. Cloudflare serves HTTPS for tunnelled domains.</div>
        </div>
        {v.enabled && <span className={"pill " + (v.status === "healthy" ? "ok" : "warn")}>{v.status ?? "unknown"}</span>}
      </div>
      {v.enabled ? (
        <>
          <div className="kv2">
            <span>Tunnel</span><span><span className="mono">{v.name}</span> <span className="muted">in {v.connection}'s account</span></span>
            <span>Points at</span><span className="mono">{v.origin}</span>
            <span>Records</span><span className="mono">CNAME → {v.cname}</span>
            <span>Edge</span><span>{v.connections.length ? v.connections.map((c) => <span key={c.colo + c.openedAt} className="chip mono">{c.colo}</span>) : <span className="muted">no connections yet</span>}</span>
            <span>Domains</span><span>{v.hosts.length ? v.hosts.map((h) => <span key={h} className="chip mono">{h}</span>) : <span className="muted">none routed yet</span>}</span>
          </div>
          {v.error && <div className="error-box">{v.error}</div>}
          <div style={{ display: "flex", gap: 8 }}>
            <button type="button" className="btn sm" onClick={async () => { try { refresh(await api.restartTunnelAgent()); toast({ title: "cloudflared checked" }); } catch (e) { toast({ ...describeError(e), bad: true }); } }}>Restart agent</button>
            <button type="button" className="btn sm" onClick={disable}>Turn off…</button>
          </div>
        </>
      ) : (
        <div className="row" style={{ alignItems: "flex-end" }}>
          {cf.length > 1 && (
            <label className="field"><span>Cloudflare account</span>
              <select className="input" value={conn || cf[0].id} onChange={(e) => setConn(e.target.value)}>
                {cf.map((c) => <option key={c.id} value={c.id}>{c.name}</option>)}
              </select></label>
          )}
          <button type="button" className="btn primary" onClick={enable}>Turn on…</button>
        </div>
      )}
    </div>
  );
}

// cloudflareTokenURL opens Cloudflare's token form pre-filled with what
// Passify needs. Cloudflare has no public OAuth for outside apps, so the
// token itself still has to be copied back once.
function cloudflareTokenURL() {
  const perms = [{ key: "zone", type: "read" }, { key: "dns", type: "edit" }, { key: "argotunnel", type: "edit" }];
  const q = new URLSearchParams({ permissionGroupKeys: JSON.stringify(perms), accountId: "*", zoneId: "all", name: `Passify (${location.hostname})` });
  return `https://dash.cloudflare.com/profile/api-tokens?${q}`;
}
