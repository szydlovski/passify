#!/usr/bin/env python3
"""Pipeville dev on Passify, phase 2: the apps, built from GitHub.

  python scripts/pipeville/phase2.py id   OUT.json   # Pipeville ID only, deployed
  python scripts/pipeville/phase2.py apps OUT.json   # APIs, web apps, docs, MCP

`apps` expects the OIDC clients to exist in the dev Pipeville ID and their
ids and secrets in shared variables (<APP>_OIDC_CLIENT_ID / _SECRET),
because a broken ${{env.X}} reference stops a deploy before it starts.
"""
import json, sys

P, E, ZONE = "pipeville", "dev", "ppvl.top"
REPO, BRANCH = "szydlovski/pipeville-suite", "main"
UI = ["packages/ui/src/**", "packages/ui/scripts/**", "packages/ui/package.json", "packages/ui/tsconfig*.json"]
ROOT = ["package.json", "pnpm-workspace.yaml", ".dockerignore"]


def url(sub):
    return f"https://{sub}.{ZONE}"


def app(name, dockerfile, watch, port, domains, env=None, health=None, args=None, volumes=None):
    spec = {
        "kind": "app",
        "git": {"repo": REPO, "branch": BRANCH, "watchPaths": watch},
        "build": {"dockerfile": dockerfile, "context": "."},
        "domains": [{"host": h, "port": port, **({"paths": p} if p else {})} for h, p in domains],
        "autoDeploy": True,
    }
    if args:
        spec["build"]["args"] = args
    if env:
        spec["env"] = env
    if health:
        spec["health"] = {"path": health, "port": port, "timeout": 120}
    if volumes:
        spec["volumes"] = volumes
    return spec


def oidc(prefix):
    return {"OIDC_ISSUER": "${{env.OIDC_ISSUER}}",
            "OIDC_CLIENT_ID": "${{env.%s_OIDC_CLIENT_ID}}" % prefix,
            "OIDC_CLIENT_SECRET": "${{env.%s_OIDC_CLIENT_SECRET}}" % prefix}


def spa(name, extra_watch, sub):
    return app(name, "docker/spa.Dockerfile", [f"apps/{name}/**", *extra_watch, *UI, "docker/spa.*", *ROOT],
               8080, [(f"{sub}.{ZONE}", None)], args={"APP": name}, health="/")


ID = app("id", "apps/id/Dockerfile", ["apps/id/**", *UI, *ROOT], 7400, [(f"id.{ZONE}", None)], health="/healthz", env={
    "NODE_ENV": "${{env.NODE_ENV}}", "PORT": "7400", "ISSUER": url("id"),
    "DATABASE_URL": "${{db.pipeville_id.url}}",
    "ENCRYPTION_KEY": "${{env.ID_ENCRYPTION_KEY}}", "COOKIE_SECRETS": "${{env.ID_COOKIE_SECRETS}}",
    "TRUST_PROXY": "true", "DEV_PAGES": "false", "MIGRATE_ON_START": "true",
    "APP_NAME": "Pipeville ID (dev)", "MAIL_TRANSPORT": "console", "MAIL_FROM": "Pipeville ID <id@ppvl.top>",
})

APPS = {
    "analytics-api": app("analytics-api", "apps/analytics-api/Dockerfile",
                     ["apps/analytics-api/**", "apps/analytics-tracker/**", "packages/auth/**", *ROOT], 3000,
                     [(f"analytics.{ZONE}", ["/api", "/s.js", "/health"])], health="/health",
                     volumes=[{"name": "geoip", "target": "/data"}], env={
            "PORT": "3000", "DATABASE_URL": "${{db.pipeville_analytics.url}}", "PUBLIC_URL": url("analytics"),
            "ADMIN_TOKEN": "${{env.ANALYTICS_ADMIN_TOKEN}}", "SESSION_SECRET": "${{env.ANALYTICS_SESSION_SECRET}}",
            "TRUST_PROXY_HOPS": "1", "MIGRATE_ON_START": "true", "OIDC_ADMIN_GROUPS": "admins", **oidc("ANALYTICS")}),
    "monitoring-api": app("monitoring-api", "apps/monitoring-api/Dockerfile",
                      ["apps/monitoring-api/**", "packages/auth/**", *ROOT], 7500,
                      [(f"monitoring.{ZONE}", ["/api", "/auth"])], health="/api/health", env={
            "NODE_ENV": "${{env.NODE_ENV}}", "PORT": "7500", "APP_URL": url("monitoring"),
            "DATABASE_URL": "${{db.pipeville_monitoring.url}}", "DB_SCHEMA": "monitoring",
            # Dev watches nothing: Dokploy, Cloudflare and GitHub sources need production tokens.
            "SCHEDULER": "off", "OIDC_ADMIN_GROUPS": "admins", **oidc("MONITORING")}),
    "crm-api": app("crm-api", "apps/crm-api/Dockerfile",
               ["apps/crm-api/**", "packages/auth/**", "packages/events/**", *ROOT], 7600,
               [(f"crm.{ZONE}", ["/api", "/auth"])], health="/api/health", env={
            "NODE_ENV": "${{env.NODE_ENV}}", "PORT": "7600", "APP_URL": url("crm"),
            "DATABASE_URL": "${{db.pipeville_crm.url}}", "DB_SCHEMA": "crm",
            "S3_ENDPOINT": "http://${{rustfs.host}}:9000", "S3_REGION": "us-east-1", "S3_BUCKET": "crm",
            "S3_ACCESS_KEY": "${{env.S3_ACCESS_KEY}}", "S3_SECRET_KEY": "${{env.S3_SECRET_KEY}}",
            "NATS_URL": "nats://${{nats.host}}:4222", **oidc("CRM")}),
    "logs-api": app("logs-api", "apps/logs-api/Dockerfile",
                ["apps/logs-api/**", "apps/logs-agent/**", "packages/auth/**", *ROOT], 7800,
                [(f"logs.{ZONE}", ["/api", "/auth"])], health="/api/health", env={
            "NODE_ENV": "${{env.NODE_ENV}}", "PORT": "7800", "APP_URL": url("logs"),
            "DATABASE_URL": "${{db.pipeville_logs.url}}", "DB_SCHEMA": "logs", "OIDC_ADMIN_GROUPS": "admins", **oidc("LOGS")}),
    "trail-api": app("trail-api", "apps/trail-api/Dockerfile",
                 ["apps/trail-api/**", "packages/auth/**", "packages/events/**", *ROOT], 7900,
                 [(f"trail.{ZONE}", ["/api"])], health="/api/health", env={
            "NODE_ENV": "${{env.NODE_ENV}}", "PORT": "7900", "APP_URL": url("trail"),
            "DATABASE_URL": "${{db.pipeville_trail.url}}", "DB_SCHEMA": "trail",
            "NATS_URL": "nats://${{nats.host}}:4222", "TRAIL_ENSURE_STREAM": "yes",
            "OIDC_READ_GROUPS": "admins", **oidc("TRAIL")}),
    "mcp": app("mcp", "apps/mcp/Dockerfile", ["apps/mcp/**", "packages/auth/**", *ROOT], 7700,
               [(f"mcp.{ZONE}", None)], health="/health", env={
            "NODE_ENV": "${{env.NODE_ENV}}", "PORT": "7700", "MCP_URL": url("mcp") + "/mcp", "PIPEVILLE_ID_URL": url("id"),
            "MCP_CLIENT_ID": "${{env.MCP_OIDC_CLIENT_ID}}", "MCP_CLIENT_SECRET": "${{env.MCP_OIDC_CLIENT_SECRET}}",
            "MONITORING_URL": url("monitoring"), "ANALYTICS_URL": url("analytics"), "CRM_URL": url("crm"),
            "LOGS_URL": url("logs"), "TRAIL_URL": url("trail"), "UPTIME_URL": "off"}),
    "docs": app("docs", "apps/docs/Dockerfile",
                ["apps/docs/**", *UI, "pnpm-lock.yaml", "tsconfig.base.json", *ROOT], 8080,
                [(f"docs.{ZONE}", None)], health="/healthz", env={
            "PORT": "8080", "APP_URL": url("docs"), "SESSION_SECRET": "${{env.DOCS_SESSION_SECRET}}", **oidc("DOCS")}),
    "analytics-spa": spa("analytics-spa", [], "analytics"),
    "monitoring-spa": spa("monitoring-spa", ["apps/monitoring-api/shared/**", "apps/monitoring-api/package.json"], "monitoring"),
    "crm-spa": spa("crm-spa", ["apps/crm-api/shared/**", "apps/crm-api/package.json", "packages/app/**", "tsconfig.base.json"], "crm"),
    "logs-spa": spa("logs-spa", ["apps/logs-api/shared/**", "packages/app/**", "tsconfig.base.json"], "logs"),
    "trail-spa": spa("trail-spa", ["apps/trail-api/shared/**", "apps/trail-api/package.json", "packages/app/**", "tsconfig.base.json"], "trail"),
    # Reads this VM's container logs (Docker socket, read-only) into dev Logs. Its host and key
    # come from Logs (Hosts); the key is the LOGS_AGENT_KEY shared variable.
    "logs-agent": {
        "kind": "app",
        "git": {"repo": REPO, "branch": BRANCH, "watchPaths": ["apps/logs-agent/**"]},
        "build": {"dockerfile": "apps/logs-agent/Dockerfile", "context": "apps/logs-agent"},
        "env": {"LOGS_URL": url("logs"), "LOGS_AGENT_KEY": "${{env.LOGS_AGENT_KEY}}",
                "HOST_NAME": "passify-dev", "LOG_PATHS": "/var/log"},
        "volumes": [{"source": "/var/run/docker.sock", "target": "/var/run/docker.sock", "readOnly": True},
                    {"source": "/var/log", "target": "/var/log", "readOnly": True}],
        "autoDeploy": True,
    },
}


def create(name, spec, deploy=True):
    return {"tool": "create_service", "args": {"project": P, "environment": E, "name": name, "spec": spec, "deploy": deploy}}


which, out = sys.argv[1], sys.argv[2]
calls = [create("id", ID)] if which == "id" else [create(n, s) for n, s in APPS.items()]
with open(out, "w", encoding="utf-8") as f:
    json.dump(calls, f, indent=1)
print(f"wrote {len(calls)} calls to {out}")
