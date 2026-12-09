import { useState, type ReactNode } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "./api";
import { describeError } from "./ui";

// AuthGate shows the sign-in screen until the daemon accepts a session.
// Any 401 from the API flips the session query back to signed out.
export function AuthGate({ children }: { children: ReactNode }) {
  const session = useQuery({ queryKey: ["session"], queryFn: api.session, staleTime: Infinity, retry: 2 });
  if (session.error) {
    return (
      <div className="login">
        <div className="login-card">
          <Brand />
          <div className="error-box">Can't reach the Passify daemon. {describeError(session.error).title}</div>
          <button type="button" className="btn" onClick={() => session.refetch()}>Try again</button>
        </div>
      </div>
    );
  }
  if (!session.data) return null;
  if (!session.data.signedIn) return <Login methods={session.data.methods} />;
  return <>{children}</>;
}

function Brand() {
  return (
    <div style={{ display: "flex", alignItems: "center", gap: 10 }}>
      <span className="brand-mark">P</span>
      <span style={{ fontWeight: 600, fontSize: 18, color: "#fff" }}>Passify</span>
    </div>
  );
}

function Login({ methods }: { methods: string[] }) {
  const qc = useQueryClient();
  const [secret, setSecret] = useState("");
  const [sending, setSending] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const hasPassword = methods.includes("password");

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (sending || !secret) return;
    setSending(true);
    setError(null);
    try {
      await api.login(secret.trim());
      // Drop data cached while signed out, but keep the session query the
      // gate is watching.
      qc.removeQueries({ predicate: (q) => q.queryKey[0] !== "session" });
      qc.setQueryData(["session"], { signedIn: true, methods });
    } catch (err) {
      setError(describeError(err).title);
      setSending(false);
    }
  };

  return (
    <div className="login">
      <form className="login-card" onSubmit={submit}>
        <Brand />
        <label className="field">
          <span>{hasPassword ? "Password or API token" : "API token"}</span>
          <input className="input" type="password" autoFocus autoComplete="current-password" value={secret}
            onChange={(e) => setSecret(e.target.value)} />
          <small>
            {hasPassword
              ? "The API token works too, from data/api-token on the server."
              : "Find it in data/api-token on the server. Set PASSIFY_PASSWORD for a password of your own."}
          </small>
        </label>
        {error && <div className="error-box">{error}</div>}
        <button type="submit" className="btn primary" disabled={!secret || sending}>
          {sending ? <><span className="spinner" /> Signing in…</> : "Sign in"}
        </button>
      </form>
    </div>
  );
}
