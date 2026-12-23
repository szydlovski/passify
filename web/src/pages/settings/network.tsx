import { useState } from "react";
import { Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../../api";
import { describeError, Help, Icon, useToast } from "../../ui";
import { useDNS } from "../../dns";
import { SkelCard, Waiting } from "../../loading";

// TrafficSettingsCard turns traffic analytics on or off.
export function TrafficSettingsCard() {
  const qc = useQueryClient();
  const toast = useToast();
  const q = useQuery({ queryKey: ["traffic-settings"], queryFn: api.trafficSettings });
  if (!q.data) return <Waiting q={q} what="the traffic settings" skel={<SkelCard lines={1} />} />;
  const set = async (enabled: boolean) => {
    try {
      qc.setQueryData(["traffic-settings"], await api.setTrafficSettings(enabled));
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    }
  };
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title" style={{ display: "flex", alignItems: "center", gap: 6 }}>
            Traffic analytics
            <Help>Requests, errors, latency, bandwidth, visitors and top paths per service, counted from the proxy's access log on this server.
              No visitor addresses are stored. Minutes are kept 48 hours, hours 90 days.</Help>
          </div>
          <div className="muted" style={{ fontSize: 13 }}>Per-service traffic, counted on this server.</div>
        </div>
        <label className="check"><input type="checkbox" checked={q.data.enabled} onChange={(e) => set(e.target.checked)} /> On</label>
      </div>
    </div>
  );
}

// PortsSettingsCard: where published TCP ports come from. A NAT server
// forwards only a few IPv4 ports, sometimes under other numbers.
export function PortsSettingsCard() {
  const q = useQuery({ queryKey: ["ports"], queryFn: api.ports });
  const qc = useQueryClient();
  const toast = useToast();
  const [rows, setRows] = useState<{ from: string; to: string; external: string }[] | null>(null);
  const [busy, setBusy] = useState(false);
  if (!q.data) return <Waiting q={q} what="the port settings" />;
  const saved = (q.data.settings.ipv4 ?? []).map((r) => ({ from: String(r.from), to: String(r.to), external: r.external ? String(r.external) : "" }));
  const cur = rows ?? saved;
  const dirty = JSON.stringify(cur) !== JSON.stringify(saved);
  const set = (i: number, patch: Partial<(typeof cur)[number]>) => setRows(cur.map((r, k) => (k === i ? { ...r, ...patch } : r)));
  const digits = (v: string) => v.replace(/\D/g, "");
  const save = async () => {
    setBusy(true);
    try {
      const ipv4 = cur.filter((r) => r.from).map((r) => ({ from: Number(r.from), to: Number(r.to || r.from), ...(r.external ? { external: Number(r.external) } : {}) }));
      qc.setQueryData(["ports"], await api.setPorts({ ipv4 }));
      setRows(null);
      toast({ title: "Port settings saved", body: "They apply to ports picked from now on." });
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    }
    setBusy(false);
  };
  const ports = q.data.ports;
  return (
    <div className="card card-pad" id="ports">
      <div className="card-title" style={{ display: "flex", alignItems: "center", gap: 6 }}>
        TCP ports
        <Help>Services can publish raw TCP ports (a database, a game server) in their Settings → Domains. Passify picks IPv4 ports from these ranges.
          On a NAT server, list the ports your provider forwards, with the outside number when it differs. IPv6 has every port, so a service can keep its usual port there.</Help>
      </div>
      <div className="muted" style={{ fontSize: 13 }}>IPv4 ranges Passify picks published ports from.</div>
      {cur.map((r, i) => (
        <div key={i} className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
          <label className="field" style={{ flex: "1 1 100px" }}><span>From</span>
            <input className="input mono" value={r.from} inputMode="numeric" placeholder="20000" onChange={(e) => set(i, { from: digits(e.target.value) })} /></label>
          <label className="field" style={{ flex: "1 1 100px" }}><span>To</span>
            <input className="input mono" value={r.to} inputMode="numeric" placeholder="20019" onChange={(e) => set(i, { to: digits(e.target.value) })} /></label>
          <label className="field" style={{ flex: "1 1 160px" }}><span>Outside, from <span className="faint">(if different)</span></span>
            <input className="input mono" value={r.external} inputMode="numeric" placeholder="same" onChange={(e) => set(i, { external: digits(e.target.value) })} /></label>
          <button type="button" className="icon-btn" style={{ marginBottom: 5 }} aria-label="Remove range" title="Remove" onClick={() => setRows(cur.filter((_, k) => k !== i))}><Icon name="x" size={15} /></button>
        </div>
      ))}
      {cur.length === 0 && <div className="muted" style={{ fontSize: 12 }}>No ranges: any free port, the container's own port first.</div>}
      <div style={{ display: "flex", gap: 8 }}>
        <button type="button" className="btn sm" onClick={() => setRows([...cur, { from: "", to: "", external: "" }])}><Icon name="plus" size={13} /> Add a range</button>
        <button type="button" className="btn sm primary" disabled={!dirty || busy} onClick={save}>{busy ? <><span className="spinner" /> Saving…</> : "Save"}</button>
      </div>
      {ports.length > 0 && (
        <table className="t" style={{ fontSize: 12 }}>
          <thead><tr><th>Service</th><th>Container</th><th>IPv4</th><th>IPv6</th><th>State</th></tr></thead>
          <tbody>
            {ports.map((p) => {
              const [proj, env, name] = p.service.split(".");
              return (
                <tr key={p.service + p.port + (p.target ?? "")}>
                  <td><Link to={`/p/${proj}/${env}/${name}/domains`}>{p.service}</Link></td>
                  <td className="mono">{p.target ? `${p.target}:` : ""}{p.port}</td>
                  <td className="mono">{p.external !== p.public ? `${p.external} → ${p.public}` : p.public}</td>
                  <td className="mono">{p.public6}</td>
                  <td>{!p.deployed ? "not deployed" : p.listening ? (p.listening6 ? "listening" : `IPv4 only${p.error6 ? ` (${p.error6})` : ""}`) : p.error ?? "closed"}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
    </div>
  );
}

export function AddressCard() {
  const dns = useDNS().data;
  const qc = useQueryClient();
  const toast = useToast();
  const [ipv4, setIpv4] = useState<string | null>(null);
  const [ipv6, setIpv6] = useState<string | null>(null);
  const [busy, setBusy] = useState<"" | "save" | "detect">("");
  if (!dns) return null;
  const v4 = ipv4 ?? dns.address.ipv4;
  const v6 = ipv6 ?? dns.address.ipv6;
  const dirty = v4 !== dns.address.ipv4 || v6 !== dns.address.ipv6;

  const save = async () => {
    setBusy("save");
    try {
      qc.setQueryData(["dns"], await api.setDNSAddress(v4, v6));
      setIpv4(null);
      setIpv6(null);
      toast({ title: "Address saved", body: "Managed DNS records now point here." });
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    }
    setBusy("");
  };
  const detect = async () => {
    setBusy("detect");
    try {
      setIpv4((await api.detectDNSAddress()).ipv4);
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    }
    setBusy("");
  };

  return (
    <div className="card card-pad">
      <div className="card-head">
        <div className="card-title">This server's public address</div>
        {!dns.address.ipv4 && !dns.address.ipv6 && <span className="pill warn">Not set</span>}
      </div>
      <div className="muted" style={{ fontSize: 13 }}>Managed DNS records point at these addresses.</div>
      <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
        <label className="field" style={{ flex: "2 1 180px" }}>
          <span>IPv4</span>
          <input className="input mono" value={v4} placeholder="203.0.113.10" onChange={(e) => setIpv4(e.target.value)} />
        </label>
        <label className="field" style={{ flex: "3 1 220px" }}>
          <span>IPv6 <span className="faint">(optional)</span></span>
          <input className="input mono" value={v6} placeholder="2001:db8::10" onChange={(e) => setIpv6(e.target.value)} />
        </label>
        <button type="button" className="btn" style={{ flex: "0 0 auto" }} disabled={!!busy} onClick={detect}>
          {busy === "detect" ? <><span className="spinner" /> Detecting…</> : "Detect"}
        </button>
        <button type="button" className="btn primary" style={{ flex: "0 0 auto" }} disabled={!dirty || !!busy} onClick={save}>
          {busy === "save" ? <><span className="spinner" /> Saving…</> : "Save"}
        </button>
      </div>
      {/^(localhost|127\.)/.test(window.location.hostname) && (
        <div className="muted" style={{ fontSize: 12, display: "flex", alignItems: "center", gap: 6 }}>
          This Passify runs on your computer.
          <Help>An address set here makes real domains point at it, which only helps if the internet can reach this machine.</Help>
        </div>
      )}
    </div>
  );
}
