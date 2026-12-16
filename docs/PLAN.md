# Passify — build plan

**North star:** run every service on its owner's servers, with a good engine
and a panel that feels finished.

## Engine decisions

- **Plain Docker, no Swarm.** One container per app, named
  `project-env-service-xxxxx`, labelled with `dev.passify.*`.
- **Desired state + revisions.** Every spec edit is a new revision; deploys
  apply a revision; rollback re-applies an old one as a new revision.
- **Operations.** Every change is an `op_…` with steps and a log. One
  operation per service at a time; a second click gets `409 busy` with the
  running op id. `Idempotency-Key` makes retries safe.
- **Zero downtime.** Start new → health check → switch Caddy → drain → remove
  old. Stateful services (volumes, Postgres) stop the old one first and restart
  it if the new one fails. Verified: 357 requests during a redeploy, 0 errors.
- **Health.** Docker HEALTHCHECK if the image has one (Postgres gets
  `pg_isready`); else HTTP probe when the daemon runs in Docker; else "stays up
  5 s without restarting". Crashes show the container's last 40 log lines.
- **Networks.** `passify` (edge, Caddy + all services) and one network per
  environment where services find each other by name (`db`, `api`).
- **Proxy.** Whole Caddy config regenerated and loaded atomically on every
  change; re-pushed every minute. Stopped services answer 503, unknown hosts 404.
- **Logs.** Container logs rotate (10 MB × 3), so disks don't fill up.

## Milestones

Done: engine, panel (direction D), GitHub App with searchable repo picker,
compose file view/edit, line-level plan diffs, stop grace (`stopGrace`,
default 10 s), panel sign-in (password or API token, signed cookie), the
daemon serving the built panel, and Cloudflare DNS: several connections,
records created and kept for routed domains, tagged per installation so a
dev Passify never touches production records (conflicts need an explicit
take-over).

Done since: production hardening — panel on loopback by default (reached
through its HTTPS domain or an SSH tunnel), forwarded headers trusted only
from Passify's own proxies, server-side revocable sessions, provider sign-in
limited to groups, one sign-in token, encrypted backups in two systems
(Passify's own data nightly, client apps' chosen databases and volumes on
their own schedules; local and/or S3, verified restore path), notifications
by Web Push to the panel installed as a PWA, email (SMTP or Resend) and
webhook (failed operations, failed backups, low disk), and daily image
cleanup.

Then: HTTP health probes, a Slack
channel for notifications, remote servers.
