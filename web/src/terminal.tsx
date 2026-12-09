import { useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";
import { api, type Service } from "./api";

type State = "connecting" | "open" | "closed";

// TerminalTab opens a shell (bash, or sh) inside one of the service's
// running containers. Closing the tab ends the shell.
export function TerminalTab({ s }: { s: Service }) {
  const names = useQuery({ queryKey: ["service", s.id, "containers"], queryFn: () => api.containers(s.id) });
  const [container, setContainer] = useState("");
  const [session, setSession] = useState(0); // bump to reconnect
  const [state, setState] = useState<State>("connecting");
  const [note, setNote] = useState("");
  const host = useRef<HTMLDivElement>(null);
  const list = names.data ?? [];
  const target = container || list[0] || "";

  useEffect(() => {
    if (!host.current || !target) return;
    const term = new Terminal({
      fontFamily: '"JetBrains Mono", ui-monospace, monospace', fontSize: 13, cursorBlink: true, scrollback: 5000,
      theme: { background: "#0a0b0d", foreground: "#e6e7ea", cursor: "#9db4ff", selectionBackground: "#2a3660" },
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(host.current);
    fit.fit();
    setState("connecting");
    setNote("");

    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    const q = new URLSearchParams({ container: target, cols: String(term.cols), rows: String(term.rows) });
    const ws = new WebSocket(`${proto}//${location.host}/api/v1/services/${s.id}/terminal?${q}`);
    ws.binaryType = "arraybuffer";
    const enc = new TextEncoder();
    ws.onopen = () => { setState("open"); term.focus(); };
    ws.onmessage = (e) => {
      if (typeof e.data === "string") {
        const m = JSON.parse(e.data) as { exit?: number; error?: string };
        if (m.error) { setNote(m.error); term.write(`\r\n\x1b[31m${m.error}\x1b[0m\r\n`); }
        if (m.exit !== undefined) setNote(`The shell exited${m.exit >= 0 ? ` with code ${m.exit}` : ""}.`);
        return;
      }
      term.write(new Uint8Array(e.data));
    };
    ws.onclose = () => setState("closed");
    const input = term.onData((d) => ws.readyState === WebSocket.OPEN && ws.send(enc.encode(d)));
    const sendSize = () => ws.readyState === WebSocket.OPEN && ws.send(JSON.stringify({ resize: [term.cols, term.rows] }));
    const resize = term.onResize(sendSize);
    const ro = new ResizeObserver(() => { try { fit.fit(); } catch { /* hidden */ } });
    ro.observe(host.current);

    return () => {
      ro.disconnect();
      input.dispose();
      resize.dispose();
      ws.close();
      term.dispose();
    };
  }, [s.id, target, session]);

  if (names.isLoading) return <div className="muted" style={{ padding: 20 }}><span className="spinner" /> Finding containers…</div>;
  if (list.length === 0) {
    return <div className="card card-pad muted">Nothing is running, so there is no container to open a shell in. Start or deploy the service first.</div>;
  }

  return (
    <div className="terminal">
      <div className="terminal-head">
        <span>
          {state === "open" ? <span style={{ color: "var(--ok)" }}>●</span> : state === "connecting" ? <span className="spinner" /> : <span className="faint">●</span>}{" "}
          {state === "open" ? "Connected" : state === "connecting" ? "Connecting" : note || "Disconnected"} · <span className="mono">{target}</span>
        </span>
        <span style={{ display: "flex", gap: 8, alignItems: "center" }}>
          {list.length > 1 && (
            <select className="select sm" value={target} onChange={(e) => setContainer(e.target.value)} aria-label="Container" style={{ width: "auto" }}>
              {list.map((n) => <option key={n} value={n}>{n}</option>)}
            </select>
          )}
          <button type="button" className="btn sm" onClick={() => setSession((n) => n + 1)}>{state === "closed" ? "Reconnect" : "Restart shell"}</button>
        </span>
      </div>
      <div ref={host} className="xterm-host" />
      <div className="terminal-foot faint">
        Runs as the container's own user. Changes to files are lost on the next deploy unless they're in a volume.
      </div>
    </div>
  );
}
