import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "../api";
import { BrandMark, describeError } from "../ui";

// The OAuth consent page: an assistant sends the person here to connect to
// /mcp. Approving hands the app a code for its own token; it can then do
// what the person can in the panel, with secret values hidden.
export function Consent() {
  const params = new URLSearchParams(location.search);
  const q = useQuery({ queryKey: ["authorize", location.search], queryFn: () => api.authorizeInfo(params), retry: false });
  const [busy, setBusy] = useState<"allow" | "deny" | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState(false);

  const decide = async (approve: boolean) => {
    setBusy(approve ? "allow" : "deny");
    setError(null);
    try {
      const r = await api.authorize({
        clientId: params.get("client_id") ?? "", redirectUri: params.get("redirect_uri") ?? "", state: params.get("state") ?? "",
        codeChallenge: params.get("code_challenge") ?? "", codeChallengeMethod: params.get("code_challenge_method") ?? "", resource: params.get("resource") ?? "", approve,
      });
      setDone(approve);
      location.assign(r.redirect);
    } catch (e) {
      setError(describeError(e).title);
      setBusy(null);
    }
  };

  const unsupported = params.get("response_type") !== "code";
  return (
    <div className="login">
      <div className="login-card">
        <div style={{ display: "flex", alignItems: "center", gap: 10 }}>
          <BrandMark size={32} />
          <span style={{ fontWeight: 600, fontSize: 18, color: "#fff" }}>Passify</span>
        </div>
        {unsupported ? (
          <div className="error-box">Unsupported request: only response_type=code is accepted.</div>
        ) : q.error ? (
          <div className="error-box">{describeError(q.error).title}</div>
        ) : !q.data ? (
          <div className="muted"><span className="spinner" /> Loading…</div>
        ) : done ? (
          <div>Connected. Returning to {q.data.name}…</div>
        ) : (
          <>
            <div>
              <div style={{ fontSize: 17, fontWeight: 600, color: "#fff", marginBottom: 6 }}>Connect {q.data.name}?</div>
              <div className="muted" style={{ fontSize: 13, lineHeight: 1.5 }}>
                {q.data.audience === "api" ? (
                  <>It gets the full API, like this panel: it can create, deploy, change and delete services, and read secret values.
                    Allow only a tool you started yourself, such as the Passify CLI. Disconnect it any time under Agents.</>
                ) : (
                  <>It will be able to do what you can in this panel: create, deploy, change and delete services, and read their logs.
                    Secret values stay hidden from it. Disconnect it any time under Agents.</>
                )}
              </div>
            </div>
            <div style={{ display: "grid", gridTemplateColumns: "auto 1fr", gap: "6px 14px", fontSize: 13 }}>
              <span className="muted">Returns to</span><span className="mono">{q.data.redirectHost || q.data.redirectScheme + ":"}</span>
              <span className="muted">Signed in as</span><span>{q.data.who === "token" ? "API token" : q.data.who}</span>
            </div>
            {error && <div className="error-box">{error}</div>}
            <div style={{ display: "flex", gap: 8 }}>
              <button type="button" className={"btn primary" + (busy === "allow" ? " busy" : "")} disabled={!!busy} onClick={() => decide(true)} style={{ flex: 1, justifyContent: "center" }}>
                {busy === "allow" ? <><span className="spinner" /> Connecting…</> : "Allow"}
              </button>
              <button type="button" className="btn" disabled={!!busy} onClick={() => decide(false)} style={{ flex: 1, justifyContent: "center" }}>Deny</button>
            </div>
          </>
        )}
      </div>
    </div>
  );
}
