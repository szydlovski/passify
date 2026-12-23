---
title: More servers
description: Add machines as agents, place services on them, and connect everything over a WireGuard mesh.
---

Other machines run the same binary as an **agent**. **Settings → Servers & updates → Add server** prints a one-line install:

```sh
curl -fsSL https://passify.example.com/install.sh \
  | sudo bash -s -- --agent https://passify.example.com pfs_…
```

It installs `passifyd` from your Passify (same version) as `passify-agent.service`. The plain command is `passifyd agent -server … -token …`. Agents need root, Docker and `ip` (iproute2), and they update themselves to follow the main server.

An agent reports CPU, memory, disks, network and Docker every 15 seconds and joins a WireGuard mesh with the main server and every other agent.

## Placement

A service's **Settings → Server** (or `"server": "<name>"` in its spec or `passify.json`, or `passify move <service> <server>`) runs any service there: an app, worker, database, bucket, static site or compose stack.

The main server still builds images (they reach the other server through a registry only the mesh can pull from) and still serves every domain: Caddy sends the traffic over the mesh. Logs, the terminal, metrics, cron jobs, pre-deploy commands, backups and restores work the same on every server.

- A **static site** is still built on the main server, which keeps its builds. On another server, a small Caddy container there serves the files with the same headers, caching and SPA rules, and the proxy forwards the site's domains to it. Changing serving settings (SPA, headers) redeploys it.
- A **compose stack** runs on the other server: compose drives that server's Docker from the main server. The stack's compose file, the tracked files of its repository and its `files` are copied there to the same paths, so bind mounts of files from the repository work. Its domains and TCP ports reach the services they target through the stack's mesh address, so on another server two services of a stack can't take traffic on the same port.

## Names work across servers

Every service gets its own address in the mesh (`10.209.<server>.<n>`), and its server relays that address's ports to the live container: the ports Passify knows (domains, TCP ports, the health port, database and bucket ports, what the image exposes) and every TCP port the container listens on, found every few seconds. So `db:5432` or `${{db.url}}` reaches a database on another server unchanged, and so does an internal API on a port nobody declared. When a service moves to another server, redeploy the services that call it by name; the deploy log lists them.

- **Shared Postgres** runs on the main server and has its own mesh address, so `${{db.url}}` (`shared-postgres.internal`) works from apps on every server.
- A **compose stack** answers from other servers as `<stack>-<service>` (and `<stack>` when it has one service, or one named like it) for the services its domains and TCP ports target, on those ports only. Within a stack and on its own server every name and port works as usual.
- **Log history** runs a log shipper (`vector-<server>` in the logs project) on every server, so searches cover services wherever they run. A server that joins later gets one on its first report, and it leaves with the server.
- UDP doesn't cross servers.

## Moving services

Any service moves with a redeploy: it starts on the new server, traffic switches, and the old copy is removed (a compose stack is taken down there).

An ordinary move copies nothing: a database starts empty, and volumes, bucket files and folders a stack wrote stay on the old server. The review dialog, the MCP plan (`warnings`) and `passify move` say what stays behind before anything happens; `passify move` needs `--yes` then. To take the data along, [move the service with its data](/docs/move-with-data/).

## When a server can't be reached

**Settings → Servers & updates** says so, and the rest of the panel keeps working. Services there can be deleted; what is left on the server is cleaned up when it answers again. An [alert](/docs/alerts/) for this is off until you tick it. A server can't be removed while something still runs on it.

If the link drops in the middle of a deploy, the deploy fails. When the server answers again, Passify runs a short **clean up**: the version that served before runs again, and what the failed deploy started is removed. A service with data never has two containers at work: before one starts, Passify asks the server which others run and stops them.

## Renaming servers

**Rename…** on a server's page (or `passify machines rename <old> <new>`, or the `servers.rename` operation) changes its name. It has to wait while a service moves from or to that server with its data. Every revision of every service placed there follows the new name, so nothing moves or redeploys. A `passify.json` that names the server needs the new name too: Passify warns when one does. Renaming the main server only changes how it is shown.

## The mesh

The mesh is `10.209.0.0/16` on interface `passify0`, using the kernel's WireGuard when there is one and WireGuard built into passifyd otherwise.

- Each server's **Mesh** card sets its UDP port (default 51820) and the `host:port` others send to over IPv4 and IPv6. Empty ones are detected.
- **Behind NAT**, enter the public address and the forwarded UDP port. One reachable side is enough: a server behind NAT calls out and keeps the tunnel open. Servers with IPv6 talk over IPv6.
- **Behind the same NAT** (say, two VMs on one PC or servers in one office), servers send to each other's private LAN address instead of the shared public one, which most routers don't loop back inside. Passify spots this when an agent's reports come from the main server's own public address.
- Where iptables is present, Passify adds `INPUT` rules for the WireGuard port and for traffic on `passify0`, so a default-deny firewall such as ufw doesn't cut the mesh. A cloud provider's firewall still needs the UDP port opened by hand.
- The agent's control API listens only on its mesh address and needs a key only the main server has.
- `PASSIFY_MESH=off` turns it all off.

`passify machines` lists servers from the CLI.
