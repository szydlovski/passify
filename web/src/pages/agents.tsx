import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type ConnectedApp } from "../api";
import { ago, Crumbs, Help, useConfirm, useToast } from "../ui";
import { Waiting } from "../loading";
import { copyText } from "../clipboard";

// Agents: where assistants connect (MCP over HTTP with OAuth) and the apps
// that already did.
export function Agents({ embedded }: { embedded?: boolean } = {}) {
  const q = useQuery({ queryKey: ["apps"], queryFn: api.apps });
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const url = q.data?.mcpUrl ?? location.origin + "/mcp";
  const origin = url.replace(/\/mcp$/, "");
  const copy = (text: string) => copyText(text).then(() => toast({ title: "Copied" }));

  const disconnect = (a: ConnectedApp) => ask({
    title: `Disconnect ${a.name}?`, danger: true, confirmLabel: "Disconnect", busyLabel: "Disconnecting",
    body: <>Its tokens stop working at once. To use it again, connect it again from the app.</>,
    run: async () => {
      await api.disconnectApp(a.id);
      qc.invalidateQueries({ queryKey: ["apps"] });
    },
  });

  const body = (
      <div style={{ maxWidth: 960, display: "flex", flexDirection: "column", gap: 16 }}>
        <div className="card card-pad">
          <div className="card-head">
            <div>
              <div className="card-title">Agents and the CLI <Help>Any MCP client with OAuth, or the Passify CLI. You approve each one when it connects. What an app does shows as “app for person” in Activity.</Help></div>
            </div>
          </div>
          <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
            <input className="input mono" readOnly value={url} onFocus={(e) => e.target.select()} style={{ flex: 1 }} />
            <button type="button" className="btn" onClick={() => copy(url)}>Copy</button>
          </div>
          <div className="table-wrap">
            <table className="t stackable">
              <tbody>
                <tr>
                  <td style={{ width: 140 }}>Claude</td>
                  <td className="muted">Settings → Connectors → Add custom connector, paste the address.</td>
                </tr>
                <tr>
                  <td>Claude Code</td>
                  <td>
                    <span className="mono" style={{ fontSize: 12 }}>claude mcp add --transport http passify {url}</span>{" "}
                    <button type="button" className="btn sm" onClick={() => copy(`claude mcp add --transport http passify ${url}`)}>Copy</button>
                  </td>
                </tr>
                <tr>
                  <td>Passify CLI</td>
                  <td>
                    <span className="mono" style={{ fontSize: 12 }}>passify login {origin}</span>{" "}
                    <button type="button" className="btn sm" onClick={() => copy(`passify login ${origin}`)}>Copy</button>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <div className="card card-pad">
          <div className="card-head">
            <div>
              <div className="card-title">Connected apps</div>
            </div>
          </div>
          {!q.data ? <Waiting q={q} what="the connected apps" /> : q.data.apps.length === 0 ? (
            <div className="muted" style={{ fontSize: 13 }}>No apps connected.</div>
          ) : (
            <div className="table-wrap">
              <table className="t stackable">
                <thead><tr><th>App</th><th>Approved by</th><th>Connected</th><th>Last used</th><th /></tr></thead>
                <tbody>
                  {q.data.apps.map((a) => (
                    <tr key={a.id}>
                      <td>{a.name}{a.role === "viewer" ? <span className="pill" style={{ marginLeft: 8 }}>read-only</span>
                        : a.audience === "api" && <span className="pill warn" style={{ marginLeft: 8 }}>Full API</span>}</td>
                      <td className="muted">{a.who === "token" ? "API token" : a.who}</td>
                      <td className="muted" title={a.createdAt}>{ago(a.createdAt)}</td>
                      <td className="muted" title={a.lastUsed}>{ago(a.lastUsed)}</td>
                      <td style={{ textAlign: "right" }}><button type="button" className="btn sm" onClick={() => disconnect(a)}>Disconnect</button></td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      </div>
  );
  if (embedded) return body;
  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Agents" }]} /></div>
      <div className="page-head"><div className="title-row"><h1>Agents</h1></div></div>
      {body}
    </>
  );
}
