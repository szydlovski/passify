import { useState, type ReactNode } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Session } from "./api";
import { describeError } from "./ui";
import { AppearanceSync, InstanceMark, useAppearance } from "./appearance";

// AuthGate shows the sign-in screen until the daemon accepts a session.
// Any 401 from the API flips the session query back to signed out.
export function AuthGate({ children }: { children: ReactNode }) {
  const session = useQuery({ queryKey: ["session"], queryFn: api.session, staleTime: Infinity, retry: 2 });
  // A failed re-check keeps the page (and unsaved edits); only a first check
  // that fails has nothing to show.
  if (session.error && !session.data) {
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
  if (!session.data) return <div className={"boot" + (performance.now() > 450 ? " on" : "")} role="status"><span className="spinner" /><span className="sr-only">Loading</span></div>;
  if (!session.data.signedIn) return <Login session={session.data} />;
  return <>{children}</>;
}

export function Brand({ title = "Sign in" }: { title?: string }) {
  const look = useAppearance();
  return (
    <div style={{ display: "flex", alignItems: "center", gap: 10 }}>
      <AppearanceSync title={title} />
      <InstanceMark size={32} />
      <span style={{ fontWeight: 600, fontSize: 18, color: "var(--text-strong)" }}>{look.name}</span>
    </div>
  );
}

// The provider's callback sends people back here with ?signin_error= when
// it fails; show that once and clean the address bar.
function takeSigninError(): string | null {
  const params = new URLSearchParams(location.search);
  const e = params.get("signin_error");
  if (e) {
    params.delete("signin_error");
    const q = params.toString();
    history.replaceState(null, "", location.pathname + (q ? "?" + q : "") + location.hash);
  }
  return e && e.charAt(0).toUpperCase() + e.slice(1);
}

function Login({ session }: { session: Session }) {
  const { provider } = session;
  const qc = useQueryClient();
  const [secret, setSecret] = useState("");
  const [sending, setSending] = useState(false);
  const [redirecting, setRedirecting] = useState(false);
  const [error, setError] = useState<{ title: string; body?: string } | null>(() => { const e = takeSigninError(); return e ? { title: e } : null; });
  // With a provider, the token form waits behind a small text button.
  const [showSecret, setShowSecret] = useState(!provider);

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
      await qc.invalidateQueries({ queryKey: ["session"] });
    } catch (err) {
      setError(describeError(err));
      setSending(false);
    }
  };

  return (
    <div className="login">
      <form className="login-card" onSubmit={submit}>
        <Brand />
        {provider && (
          <a className={"btn primary" + (redirecting ? " busy" : "")} href={"/api/v1/auth/oidc/start" + (location.pathname === "/" ? "" : "?next=" + encodeURIComponent(location.pathname + location.search))}
            onClick={() => setRedirecting(true)} style={{ justifyContent: "center", textDecoration: "none" }}>
            {redirecting ? <><span className="spinner" /> Opening {provider.name}…</> : <>Sign in with {provider.name}</>}
          </a>
        )}
        {error && <div className="error-box"><b>{error.title}</b>{error.body && <div>{error.body}</div>}</div>}
        {provider && !showSecret && (
          <button type="button" className="link-btn login-alt" onClick={() => setShowSecret(true)}>
            Sign in with a token
          </button>
        )}
        {showSecret && (
          <>
            {provider && <hr className="login-sep" />}
            <label className="field">
              <span>API token</span>
              <input className="input" type="password" autoFocus autoComplete="current-password" value={secret}
                onChange={(e) => setSecret(e.target.value)} />
              <small>Or a read-only token from Settings → Access.</small>
            </label>
            <button type="submit" className={"btn" + (provider ? "" : " primary")} disabled={!secret || sending}>
              {sending ? <><span className="spinner" /> Signing in…</> : "Sign in"}
            </button>
          </>
        )}
      </form>
    </div>
  );
}
