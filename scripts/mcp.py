#!/usr/bin/env python3
"""Calls Passify MCP tools from a shell, over the same stdio protocol an
agent uses, so scripted setup goes through exactly the MCP surface.

  python scripts/mcp.py --url http://VM:7171 --token-file data/vm/passify-dev.token list
  python scripts/mcp.py ... call list_projects '{}'
  python scripts/mcp.py ... call create_service @spec.json     # args from a file

Several calls in one go (one MCP session):
  python scripts/mcp.py ... batch calls.json   # [{"tool": "...", "args": {...}}, ...]
"""
import argparse, json, os, subprocess, sys

sys.stdout.reconfigure(encoding="utf-8")

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


class Session:
    def __init__(self, exe, url, token_file, actor):
        cmd = [exe, "-url", url, "-token-file", token_file, "-actor", actor]
        self.p = subprocess.Popen(cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=sys.stderr, text=True, encoding="utf-8")
        self.n = 0
        self.rpc("initialize", {"protocolVersion": "2025-06-18", "capabilities": {},
                                "clientInfo": {"name": "passify-mcp.py", "version": "1"}})
        self.send({"jsonrpc": "2.0", "method": "notifications/initialized"})

    def send(self, msg):
        self.p.stdin.write(json.dumps(msg) + "\n")
        self.p.stdin.flush()

    def rpc(self, method, params):
        self.n += 1
        self.send({"jsonrpc": "2.0", "id": self.n, "method": method, "params": params})
        while True:
            line = self.p.stdout.readline()
            if not line:
                raise SystemExit("passify-mcp exited")
            msg = json.loads(line)
            if msg.get("id") == self.n:
                if "error" in msg:
                    raise SystemExit(f"{method}: {msg['error']}")
                return msg["result"]

    def call(self, tool, args):
        r = self.rpc("tools/call", {"name": tool, "arguments": args})
        text = "\n".join(c.get("text", "") for c in r.get("content", []) if c.get("type") == "text")
        return bool(r.get("isError")), text

    def close(self):
        self.p.stdin.close()
        self.p.wait(timeout=10)


def load(arg):
    if arg.startswith("@"):
        with open(arg[1:], encoding="utf-8") as f:
            return json.load(f)
    return json.loads(arg)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--url", default=os.environ.get("PASSIFY_URL", "http://127.0.0.1:7171"))
    ap.add_argument("--token-file", default=os.environ.get("PASSIFY_TOKEN_FILE", os.path.join(ROOT, "data", "api-token")))
    ap.add_argument("--actor", default="claude (mcp)")
    ap.add_argument("--exe", default=os.path.join(ROOT, "passify-mcp.exe" if os.name == "nt" else "passify-mcp"))
    ap.add_argument("cmd", choices=["list", "call", "batch"])
    ap.add_argument("rest", nargs="*")
    a = ap.parse_args()

    s = Session(a.exe, a.url, a.token_file, a.actor)
    failed = False
    try:
        if a.cmd == "list":
            for t in s.rpc("tools/list", {})["tools"]:
                print(f"{t['name']:20} {t.get('title', '')}")
        elif a.cmd == "call":
            err, text = s.call(a.rest[0], load(a.rest[1]) if len(a.rest) > 1 else {})
            print(text)
            failed = err
        else:
            for step in load("@" + a.rest[0]):
                err, text = s.call(step["tool"], step.get("args", {}))
                print(f"=== {step['tool']} {'FAILED' if err else 'ok'}")
                print(text)
                if err:
                    failed = True
                    if not step.get("continue"):
                        break
    finally:
        s.close()
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
