#!/usr/bin/env python3
"""Pipeville dev on Passify, phase 1: the project, shared variables (with
fresh dev secrets), and the infrastructure that needs no GitHub: Postgres,
NATS, RustFS, ntfy. Writes a batch for scripts/mcp.py to stdout's file arg:

  python scripts/pipeville/phase1.py OUT.json
  python scripts/mcp.py --url ... --token-file ... batch OUT.json

Secrets are generated once and kept in data/vm/pipeville-dev.secrets.json
(git-ignored), so re-running sends the same values. They only travel
through the MCP calls and are never printed.
"""
import json, secrets, sys

P, E, ZONE = "pipeville", "dev", "ppvl.top"


def url(sub):
    return f"https://{sub}.{ZONE}"


shared_public = {
    "OIDC_ISSUER": url("id"),
    "NODE_ENV": "production",
    "TRUST_PROXY": "true",
}
import os
SECRETS = os.path.join(os.path.dirname(__file__), "..", "..", "data", "vm", "pipeville-dev.secrets.json")
fresh = {
    "ID_ENCRYPTION_KEY": __import__("base64").b64encode(secrets.token_bytes(32)).decode(),
    "ID_COOKIE_SECRETS": secrets.token_urlsafe(48),
    "S3_ACCESS_KEY": "pipeville-dev",
    "S3_SECRET_KEY": secrets.token_urlsafe(32),
    "ANALYTICS_ADMIN_TOKEN": secrets.token_urlsafe(32),
    "ANALYTICS_SESSION_SECRET": secrets.token_urlsafe(48),
    "DOCS_SESSION_SECRET": secrets.token_urlsafe(48),
}
try:
    with open(SECRETS, encoding="utf-8") as f:
        shared_secret = json.load(f)
except FileNotFoundError:
    shared_secret = {}
for k, v in fresh.items():
    shared_secret.setdefault(k, v)
os.makedirs(os.path.dirname(SECRETS), exist_ok=True)
with open(SECRETS, "w", encoding="utf-8") as f:
    json.dump(shared_secret, f, indent=1)

DBS = ["pipeville_id", "pipeville_analytics", "pipeville_monitoring", "pipeville_crm", "pipeville_logs", "pipeville_trail"]

NATS = """services:
  nats:
    image: nats:2.12-alpine
    restart: unless-stopped
    # Dev: JetStream, no TLS or nkeys (production's hub.conf needs the WireGuard leaf).
    command: ["-js", "-sd", "/data", "-m", "8222"]
    volumes:
      - nats:/data
volumes:
  nats:
"""

RUSTFS = """services:
  rustfs:
    image: rustfs/rustfs:latest
    restart: unless-stopped
    environment:
      RUSTFS_ACCESS_KEY: ${RUSTFS_ACCESS_KEY:?set RUSTFS_ACCESS_KEY}
      RUSTFS_SECRET_KEY: ${RUSTFS_SECRET_KEY:?set RUSTFS_SECRET_KEY}
      RUSTFS_VOLUMES: /data
      RUSTFS_ADDRESS: :9000
      RUSTFS_CONSOLE_ENABLE: "true"
      RUSTFS_CONSOLE_ADDRESS: :9001
    volumes:
      - rustfs-data:/data
    healthcheck:
      test: ["CMD-SHELL", "curl -fs http://127.0.0.1:9000/health || exit 1"]
      interval: 15s
      timeout: 3s
      retries: 5
volumes:
  rustfs-data:
"""

NTFY = """services:
  ntfy:
    image: binwiederhier/ntfy:v2.38.3
    command: serve
    restart: unless-stopped
    environment:
      TZ: Europe/Warsaw
      NTFY_BASE_URL: https://notify.ppvl.top
      NTFY_LISTEN_HTTP: :80
      NTFY_BEHIND_PROXY: "true"
      NTFY_PROXY_FORWARDED_HEADER: CF-Connecting-IP
      NTFY_CACHE_FILE: /var/lib/ntfy/cache.db
      NTFY_CACHE_DURATION: 24h
      NTFY_AUTH_FILE: /var/lib/ntfy/user.db
      NTFY_AUTH_DEFAULT_ACCESS: deny-all
      NTFY_ATTACHMENT_CACHE_DIR: /var/lib/ntfy/attachments
      NTFY_ATTACHMENT_TOTAL_SIZE_LIMIT: 1G
      NTFY_ATTACHMENT_FILE_SIZE_LIMIT: 15M
      NTFY_UPSTREAM_BASE_URL: https://ntfy.sh
      NTFY_ENABLE_LOGIN: "true"
      NTFY_KEEPALIVE_INTERVAL: 45s
    volumes:
      - ntfy-data:/var/lib/ntfy
    healthcheck:
      test: ["CMD-SHELL", "wget -q --tries=1 http://localhost:80/v1/health -O - | grep -Eo '\\"healthy\\"\\\\s*:\\\\s*true' || exit 1"]
      interval: 60s
      timeout: 10s
      retries: 3
      start_period: 20s
volumes:
  ntfy-data:
"""


def svc(name, spec, deploy=True):
    return {"tool": "create_service", "args": {"project": P, "environment": E, "name": name, "spec": spec, "deploy": deploy}}


calls = [
    {"tool": "create_project", "args": {"name": P, "environments": [E]}},
    {"tool": "env_variables", "args": {"project": P, "environment": E, "set": {**shared_public, **shared_secret}}},
    svc("db", {"kind": "postgres", "postgres": {"version": "17-alpine", "database": "pipeville", "user": "pipeville",
                                                "databases": [{"name": d} for d in DBS]}}),
    svc("nats", {"kind": "compose", "compose": {"inline": NATS}}),
    svc("rustfs", {"kind": "compose", "compose": {"inline": RUSTFS},
                   "env": {"RUSTFS_ACCESS_KEY": "${{env.S3_ACCESS_KEY}}", "RUSTFS_SECRET_KEY": "${{env.S3_SECRET_KEY}}"}}),
    svc("ntfy", {"kind": "compose", "compose": {"inline": NTFY},
                 "domains": [{"host": f"notify.{ZONE}", "port": 80, "target": "ntfy"}]}),
]

with open(sys.argv[1], "w", encoding="utf-8") as f:
    json.dump(calls, f, indent=1)
print(f"wrote {len(calls)} calls to {sys.argv[1]}")
