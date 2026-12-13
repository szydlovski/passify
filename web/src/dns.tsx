import { Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type DNSHost, type DNSOverview } from "./api";
import { isLocalHost, useConfirm, useToast } from "./ui";

export function useDNS() {
  return useQuery({ queryKey: ["dns"], queryFn: api.dns, staleTime: 15_000 });
}

// managedZone finds the most specific connected zone a host falls in.
export function managedZone(dns: DNSOverview | undefined, host: string) {
  const h = host.trim().toLowerCase();
  let best: { zone: string; connection: string } | null = null;
  for (const c of dns?.connections ?? []) {
    for (const z of c.zones) {
      if ((h === z || h.endsWith("." + z)) && (!best || z.length > best.zone.length)) best = { zone: z, connection: c.name };
    }
  }
  return best;
}

const tone: Record<DNSHost["state"], string> = {
  ok: "ok", created: "ok", updated: "ok", conflict: "warn", no_zone: "idle", local: "idle", no_address: "warn", other_account: "warn", error: "bad",
};
const label: Record<DNSHost["state"], string> = {
  ok: "DNS set", created: "DNS set", updated: "DNS set", conflict: "Conflict", no_zone: "Not managed",
  local: "Local", no_address: "Needs server IP", other_account: "Other Cloudflare account", error: "DNS error",
};

export function DNSPill({ h }: { h?: DNSHost }) {
  if (!h) return <span className="pill idle" title="Not checked yet">—</span>;
  return (
    <span className={"pill " + tone[h.state]} title={h.message}>
      {label[h.state]}{h.connection && ["ok", "created", "updated"].includes(h.state) ? ` · ${h.zone}` : ""}
    </span>
  );
}

// TakeOver asks before letting Passify replace a record it didn't make.
export function TakeOver({ h }: { h: DNSHost }) {
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  if (h.state !== "conflict") return null;
  const go = async () => {
    const ok = await ask({
      title: `Take over ${h.host}?`, confirmLabel: "Replace record", busyLabel: "Updating",
      body: <>{h.message} Passify will point <span className="mono">{h.host}</span> at this server and manage the record from now on. Whatever it points at today stops receiving traffic for this name.</>,
      run: async () => qc.setQueryData(["dns"], await api.takeOverDNS(h.host)),
    });
    if (ok) toast({ title: `Passify now manages ${h.host}` });
  };
  return <button type="button" className="btn sm" onClick={go}>Take over…</button>;
}

// DNSHint tells someone typing a domain what will happen to its DNS.
export function DNSHint({ host }: { host: string }) {
  const dns = useDNS().data;
  const h = host.trim().toLowerCase();
  if (!h || !dns) return null;
  if (isLocalHost(h)) return <small>.localhost names reach this computer without DNS.</small>;
  const z = managedZone(dns, h);
  if (z) {
    return (
      <small>
        Passify points it at this server through {z.connection} (zone {z.zone}).
        {!dns.address.ipv4 && !dns.address.ipv6 && <> First <Link to="/settings/network">set this server's public IP</Link>.</>}
      </small>
    );
  }
  if (dns.connections.length === 0) {
    return <small>Point its DNS at this server, or <Link to="/settings/network">connect Cloudflare</Link> and Passify will do it.</small>;
  }
  return <small>No connected DNS zone covers this domain: point it at this server yourself.</small>;
}
