# Passify on a local VM, then Pipeville Suite dev at *.ppvl.top

Two rules for every step:

- **Done through the MCP.** Everything after the VM exists is configured by
  an agent through Passify's MCP server. A missing tool gets added to the MCP,
  never worked around with SSH or `docker` by hand.
- **Visible in the panel.** Everything that gets created can be seen in the
  panel, and the same thing can be done there: projects, services, variables,
  domains, DNS records, volumes, networks, tunnels and Passify's own version.
  Nothing happens behind the scenes.

## 1. The VM

**What:** a Hyper-V VM running Ubuntu 24.04 (cloud image + cloud-init), with
4 vCPU, 8 GB RAM and a 60 GB disk. It runs Docker Engine and `passifyd` as a
systemd service. This machine has the room: 64 GB RAM, 20 threads, 206 GB free.

**Why Hyper-V:** it's already running here. WSL and Docker Desktop are not a
real server: they share networking and Docker with this machine. A VM is the
same setup as a VPS, so the install and update flow gets tested for real.

**How (changed):** Multipass on Hyper-V instead of a hand-made Hyper-V VM.
Ubuntu's Hyper-V-ready image is the Azure one, whose cloud-init only looks for
Azure, so a plain VM would need an ISO or seed disk built by hand. Multipass
does the image, cloud-init and networking (Default Switch), and its service
runs elevated, so your account needs no Hyper-V group. You install it once:

    winget install Canonical.Multipass

Then `scripts/new-vm.ps1` does the rest: builds the release
(`scripts/release.sh`), launches the VM, copies `passifyd` and a fresh API
token in (kept in `data/vm/<name>.token`) and runs `scripts/install.sh`.

**Install:** `scripts/install.sh` works on any fresh Ubuntu/Debian server:
Docker Engine from Docker's apt repo, `/opt/passify/passifyd`, settings in
`/etc/passify/passify.env`, `passify.service` (Restart=always, KillMode=process
so containers outlive the daemon) and `passify-rollback.service`, which puts
`passifyd.prev` back after three failed starts in two minutes.

## 2. Updates

- **Version in the panel.** `passifyd` gets a build version (git-less for now:
  a timestamp plus content hash). Server page shows "Passify 2026.12.09-ab12cd".
- **Release channel.** `go build` + panel build produce one archive
  (`passifyd` with the panel embedded via `embed`, so updates are one file).
  For now the channel is a folder on this machine served over HTTP. Later it
  is GitHub Releases on the Passify repo.
- **Update flow.** `POST /api/v1/system/update` (and an MCP tool, and an
  Update button on the Server page):
  1. download the new binary next to the old one,
  2. check it (`passifyd --version`),
  3. swap, and restart through systemd.
  Containers and Caddy keep running during the restart; the daemon re-reads
  state on boot, so apps stay up. If the new daemon doesn't answer health
  within 30s, systemd's `ExecStartPre` restores the previous binary.
- **Shown as an operation** with its log, like a deploy, so the panel and the
  activity feed show who updated, from which version to which.

## 3. Reaching *.ppvl.top

The VM sits behind this machine's NAT and your home router, so the internet
can't reach it for Let's Encrypt or for visitors.

**Recommended: Cloudflare Tunnel, managed by Passify.**
- Passify runs `cloudflared` as a system container (like Caddy), with one
  tunnel per server.
- Every domain in a Cloudflare zone Passify manages gets a CNAME to the tunnel
  instead of an A record. Cloudflare handles public TLS; the tunnel forwards
  to Caddy.
- **No ports opened, works on any network, and the VM can move.**
- **In the panel:** Settings shows the tunnel (status, connections, which
  hosts use it). Each domain's DNS line says "Through Cloudflare Tunnel".
- **Needs:** the Cloudflare token gets one more permission:
  *Account · Cloudflare Tunnel · Edit*. The pre-filled token link adds it.

**Alternative: LAN only.** DNS-01 certificates through Cloudflare, with A
records pointing at the VM's LAN IP. Reachable only at home. This is less
work, but GitHub webhooks and Pipeville ID's OIDC callbacks from outside
won't work.

## 4. Gaps found in Passify

| Gap | Why it matters here | Fix |
|---|---|---|
| Compose stacks are not on the environment network | Apps can't reach `nats`, `rustfs`, `ntfy` by name | Compose services join the env network with alias `<stack>` (single service) or `<stack>-<service>`; shown on the service's Overview as "Reachable at" |
| No check that two services claim the same host + path | Two services silently fighting over `crm.ppvl.top/` | Reject at plan time, naming the other service. Domains page groups by host, so a shared host shows every path and which service owns it |
| Shared hosts aren't shown | Dokploy splits analytics, monitoring, crm and logs by path: SPA on `/`, API on `/api` + `/auth` (+ `/s.js`, `/health`) | Routing already works: no prefix stripping is needed (Dokploy uses `stripPath: false`), and Caddy matches the longest prefix first. Add the grouped-by-host view |
| No shared variables | 10 apps repeat the OIDC issuer, NATS URL and database host | Environment variables at environment level, referenced as `${{env.NAME}}`. Visible on an environment Variables tab; a service's variables show what they resolve from |
| One Postgres, six databases | `pipeville-db` holds `pipeville_id`, `_analytics`, `_monitoring`, `_crm`, `_logs` and `_trail` | A **Databases** list on a Postgres service: each entry gets its own database and user, created on deploy and listed with a copyable connection URL |
| Files mounted into containers | NATS needs its CA and per-app nkey seeds as single files; Dokploy reads them from `/etc/pipeville-nats` on the host | **Files** on a service: content kept by Passify (encrypted if secret) and mounted read-only. Shown and editable on the Volumes tab, never hidden on the host |
| Monitoring reads Dokploy | pipeville-monitoring calls Dokploy's API and `dokploy-monitoring` | Out of scope for this step: in dev it runs without that source. Later Passify can offer the same stats API (it already has per-container stats) |
| MCP coverage | Every step above must be scriptable | The MCP session's tools, plus whatever these fixes add |

These Passify changes are done through the panel and the MCP before Pipeville
is deployed, so the deploy itself uses only finished features.

## 5. Pipeville Suite dev

**Project** `pipeville`, **environment** `dev`, on the VM.

**Routing:** same as Dokploy, on ppvl.top:

| Host | Path | Service |
|---|---|---|
| `id.ppvl.top` | / | pipeville-id |
| `crm.ppvl.top` | / | crm-spa |
| | /api, /auth | pipeville-crm |
| `analytics.ppvl.top` | / | analytics-spa |
| | /api, /s.js, /health | pipeville-analytics |
| `monitoring.ppvl.top` | / | monitoring-spa |
| | /api, /auth | pipeville-monitoring |
| `logs.ppvl.top` | / | logs-spa |
| | /api, /auth | pipeville-logs |
| `trail.ppvl.top` | /api | pipeville-trail |
| `mcp.ppvl.top` | / | pipeville-mcp |
| `docs.ppvl.top` | / | pipeville-docs |
| `notify.ppvl.top` | / | ntfy |

**No collisions:** ppvl.top already has snagg-api, galaxy-api, stitch-api,
crafters, crafters-api and crafters-admin on Dokploy, and none of those names
are reused. Passify only changes DNS records it made, so it leaves them alone.

**Order:**
1. **Infrastructure:** pipeville-db, nats, rustfs, ntfy.
2. **pipeville-id.** Everything signs in through it.
3. **The APIs.**
4. **The SPAs.**
5. **Logs agent.**

**Each service:** created from the same repo and branch as Dokploy, with the
same variable names and new dev values.

**From the inventory** (`docs/pipeville-dokploy-inventory.md`):
- All 12 apps build from `szydlovski/pipeville-suite@main` with a Dockerfile, context `.` and per-app watch paths.
- Ports: id 7400, analytics 3000, monitoring 7500, crm 7600, mcp 7700, logs 7800, trail 7900, docs and SPAs 8080, ntfy 80.
- Variable names come from the repo's READMEs and `.env.example` files: Dokploy's API hides them.

**Changes from Dokploy:**
- NATS isn't published on a host IP: the WireGuard leaf node is production-only.
- The logs agent gets a pinned image tag instead of `:latest`.
- crm's watch paths gain `packages/events/**`.

**Data:** fresh. Dev doesn't copy production data. Seeds run if the repos
have them.

**Secrets:** generated new for dev (DB passwords, OIDC client secrets, S3
keys), never copied from Dokploy. Dokploy is only read.

**Done when:**
- you can sign in at `crm.ppvl.top` through `id.ppvl.top`;
- every service is green in the panel;
- the panel's project page shows all 17 services;
- Activity shows each change as made by "Claude via MCP".

## Order of work

1. You: install Multipass (one command). Tunnel chosen.
2. MCP server lands (running in its own session).
3. Passify gaps from section 4, plus updates and install script (sections 1–2).
4. Create the VM, install Passify, connect Cloudflare (+ tunnel).
5. Deploy Pipeville dev through the MCP, check in the panel.
