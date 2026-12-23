import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../../api";
import { useConfirm, useToast } from "../../ui";
import { useDNS } from "../../dns";
import { Waiting } from "../../loading";

// PanelDomainCard gives the panel a domain of its own, routed by the proxy
// like any service's (so DNS and the tunnel follow it).
export function PanelDomainCard() {
  const sys = useQuery({ queryKey: ["system"], queryFn: api.system });
  const dns = useDNS().data;
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const [host, setHost] = useState<string | null>(null);
  if (!sys.data) return <Waiting q={sys} what="the panel domain" />;
  const cur = sys.data.panelDomain ?? "";
  const val = host ?? cur;
  const st = dns?.hosts.find((h) => h.host === cur);
  const save = async (next: string) => {
    const ok = await ask({
      title: next ? `Serve the panel at ${next}?` : "Remove the panel's domain?",
      confirmLabel: next ? "Save" : "Remove", busyLabel: "Saving", danger: !next,
      body: next
        ? <>The proxy routes <span className="mono">{next}</span> to this panel, and its DNS record (or tunnel route) is made like a service's.
          Anyone who reaches it still has to sign in, so keep the API token safe.</>
        : <>The panel stays reachable at its own address ({location.host}); the record for {cur} is removed.</>,
      run: async () => {
        qc.setQueryData(["system"], await api.setPanelDomain(next));
        qc.invalidateQueries({ queryKey: ["dns"] });
        qc.invalidateQueries({ queryKey: ["routes"] });
      },
    });
    if (ok) { setHost(null); toast({ title: next ? "Panel domain saved" : "Panel domain removed" }); }
  };
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Panel domain</div>
          <div className="muted" style={{ fontSize: 13 }}>Reach this panel at a domain of its own, through the proxy (and the tunnel, when it's on). Also gives GitHub a public address for push webhooks.</div>
        </div>
        {cur && <span className={"pill " + (st?.state === "ok" ? "ok" : "warn")}>{st?.state === "ok" ? (st.tunnel ? "via tunnel" : "DNS ok") : st?.state ?? "pending"}</span>}
      </div>
      {sys.data.panelDomainBlocked ? <div className="error-box">{sys.data.panelDomainBlocked}</div> : (
        <div className="row" style={{ alignItems: "flex-end" }}>
          <label className="field" style={{ flex: 1 }}><span>Domain</span>
            <input className="input mono" value={val} placeholder="passify.example.com" onChange={(e) => setHost(e.target.value.trim().toLowerCase())} /></label>
          <button type="button" className="btn primary" disabled={!val || val === cur} onClick={() => save(val)}>Save</button>
          {cur && <button type="button" className="btn" onClick={() => save("")}>Remove…</button>}
        </div>
      )}
      {cur && <div className="muted" style={{ fontSize: 12 }}>
        Open <a href={`https://${cur}`} target="_blank" rel="noreferrer">https://{cur}</a>{st && st.state !== "ok" ? ` · ${st.message}` : ""}
      </div>}
    </div>
  );
}
