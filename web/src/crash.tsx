import { isRouteErrorResponse, Link, useLocation, useRouteError } from "react-router";

// Crash replaces a page that threw while rendering. Inside the shell the
// sidebar stays, so the rest of Passify is one click away.
export function Crash() {
  const err = useRouteError();
  const loc = useLocation();
  const msg = isRouteErrorResponse(err) ? `${err.status} ${err.statusText}` : err instanceof Error ? err.message : String(err);
  const stack = err instanceof Error ? err.stack : undefined;
  return (
    <div className="crash">
      <div className="crash-card">
        <div className="crash-title">This page crashed</div>
        <div className="muted" style={{ fontSize: 14, lineHeight: 1.55 }}>
          Nothing on the server changed because of it: deployments and operations keep running.
          Reloading usually helps; if it keeps happening, the details below say what broke.
        </div>
        <div style={{ display: "flex", gap: 8 }}>
          <button type="button" className="btn primary ro-keep" onClick={() => location.reload()}>Reload</button>
          <Link to="/" className="btn">Go to overview</Link>
        </div>
        <details>
          <summary className="muted" style={{ cursor: "pointer", fontSize: 13 }}>Details</summary>
          <pre className="diff" style={{ whiteSpace: "pre-wrap", maxHeight: 280, overflow: "auto", marginTop: 8 }}>{loc.pathname}{"\n"}{msg}{stack ? "\n\n" + stack : ""}</pre>
        </details>
      </div>
    </div>
  );
}
