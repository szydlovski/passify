// The platform domain: one wildcard DNS record and certificate give every
// routed service an address of its own, and previews their own copies.
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "./api";
import { useDNS } from "./dns";
import { describeError, useConfirm, useToast } from "./ui";
import { Waiting } from "./loading";

export function PlatformDomainCard() {
  const q = useQuery({ queryKey: ["platform"], queryFn: api.platform, refetchInterval: (x) => (x.state.data?.issuing ? 3000 : false) });
  const dns = useDNS().data;
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const [val, setVal] = useState<string | null>(null);
  const [renewing, setRenewing] = useState(false);
  if (!q.data) return <Waiting q={q} what="the platform domain" />;
  const v = q.data;
  const cur = v.domain;
  const next = (val ?? cur).trim().toLowerCase().replace(/^\*\./, "");
  const after = () => {
    qc.invalidateQueries({ queryKey: ["dns"] });
    qc.invalidateQueries({ queryKey: ["routes"] });
    qc.invalidateQueries({ queryKey: ["services"] });
    qc.invalidateQueries({ queryKey: ["project"] });
  };
  const save = async (d: string) => {
    const ok = await ask({
      title: d ? `Use ${d} as the platform domain?` : "Remove the platform domain?",
      confirmLabel: d ? "Save" : "Remove", busyLabel: "Saving", danger: !d,
      body: d
        ? <>Every service with a domain, and every static site, answers at <span className="mono">&lt;service&gt;-&lt;environment&gt;-&lt;project&gt;.{d}</span>, and previews get their addresses there.
          {v.covered || dns?.connections.some((c) => c.zones.some((z) => d === z || d.endsWith("." + z)))
            ? <> Passify creates the record <span className="mono">*.{d}</span> (through the Cloudflare Tunnel when it's on, else DNS only) and gets a wildcard certificate through a Cloudflare DNS challenge. Custom domains under it keep their own records.</>
            : <> Point <span className="mono">*.{d}</span> at this server yourself; the wildcard certificate needs the zone connected in Cloudflare.</>}</>
        : <>Generated addresses stop working, and previews lose theirs. Custom domains are not affected.</>,
      run: async () => { qc.setQueryData(["platform"], await api.setPlatform(d)); after(); },
    });
    if (ok) { setVal(null); toast({ title: d ? "Platform domain saved" : "Platform domain removed" }); }
  };
  const renew = async () => {
    setRenewing(true);
    try {
      qc.setQueryData(["platform"], await api.renewPlatformCert());
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    }
    setRenewing(false);
  };
  const c = v.certificate;
  const certText = v.issuing || c.state === "issuing" ? "Getting the wildcard certificate…"
    : c.state === "ok" ? `Wildcard certificate valid until ${new Date(c.notAfter!).toLocaleDateString()}${c.issuer ? ` (${c.issuer})` : ""}, renewed 30 days before.`
      : c.state === "error" ? `Certificate: ${c.message}` : "No wildcard certificate yet.";
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Platform domain</div>
          <div className="muted" style={{ fontSize: 13 }}>
            Gives every service an address without setting up DNS for it, like <span className="mono">{v.example || "web-production-shop.apps.example.com"}</span>. Pull request previews and copied environments use it too.
          </div>
        </div>
        {cur && <span className={"pill " + (c.state === "ok" && !v.issuing ? "ok" : c.state === "error" ? "bad" : "warn")}>{c.state === "ok" && !v.issuing ? "Ready" : c.state === "error" ? "Needs attention" : "Setting up"}</span>}
      </div>
      <div className="row" style={{ alignItems: "flex-end" }}>
        <label className="field" style={{ flex: 1 }}><span>Domain</span>
          <input className="input mono" value={val ?? cur} placeholder="apps.example.com" onChange={(e) => setVal(e.target.value)} /></label>
        <button type="button" className="btn primary" disabled={!next || next === cur} onClick={() => save(next)}>Save</button>
        {cur && <button type="button" className="btn" onClick={() => save("")}>Remove…</button>}
      </div>
      {cur && (
        <div className="muted" style={{ fontSize: 12, display: "flex", flexDirection: "column", gap: 4 }}>
          <span>
            DNS: <span className="mono">*.{cur}</span>{" "}
            {v.dns ? (v.dns.state === "ok" || v.dns.state === "created" || v.dns.state === "updated" ? (v.dns.message.includes(";") ? v.dns.message : "points here") : v.dns.message) : v.covered ? "is created on the next sync" : "is yours to point at this server"}
          </span>
          <span style={c.state === "error" ? { color: "var(--bad)" } : undefined}>
            {certText}{" "}
            {!v.issuing && c.state !== "issuing" && v.covered && <button type="button" className="btn sm" disabled={renewing} onClick={renew}>{c.state === "ok" ? "Renew now" : "Try again"}</button>}
          </span>
          {v.hosts.length > 0 && <span>{v.hosts.length} generated {v.hosts.length === 1 ? "address" : "addresses"} in use.</span>}
          {v.hosts.some((h) => h.shadowed) && <span style={{ color: "var(--warn)" }}>Shadowed by records Passify didn't make: <span className="mono">{v.hosts.filter((h) => h.shadowed).map((h) => h.host).join(", ")}</span>. Rename the service or remove those records.</span>}
        </div>
      )}
    </div>
  );
}
