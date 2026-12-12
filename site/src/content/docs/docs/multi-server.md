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

A service's **Settings → Server** (or `"server": "<name>"` in its spec or `passify.json`, or `passify move <service> <server>`) runs an app, worker, database or bucket there. Compose stacks and static sites stay on the main server.

The main server still builds images (they reach the other server through a registry only the mesh can pull from) and still serves every domain: Caddy sends the traffic over the mesh. Logs, the terminal, metrics, cron jobs, pre-deploy commands, backups and restores work the same on every server.

## Names work across servers

Every service gets its own address in the mesh (`10.209.<server>.<n>`), and its server relays that address's ports to the live container. So `db:5432` or `${{db.url}}` reaches a database on another server unchanged. When a service moves to another server, redeploy the services that call it by name; the deploy log lists them.

## Moving services

Stateless services move with a redeploy: the new container starts on the new server, traffic switches, the old one is removed. A database, bucket, or anything with volumes doesn't move by a spec edit: back it up, create a new service on the other server and restore there.

## The mesh

The mesh is `10.209.0.0/16` on interface `passify0`, using the kernel's WireGuard when there is one and WireGuard built into passifyd otherwise.

- Each server's **Mesh** card sets its UDP port (default 51820) and the `host:port` others send to over IPv4 and IPv6. Empty ones are detected.
- **Behind NAT**, enter the public address and the forwarded UDP port. One reachable side is enough: a server behind NAT calls out and keeps the tunnel open. Servers with IPv6 talk over IPv6.
- **Behind the same NAT** (say, two VMs on one PC or servers in one office), servers send to each other's private LAN address instead of the shared public one, which most routers don't loop back inside. Passify spots this when an agent's reports come from the main server's own public address.
- Where iptables is present, Passify adds `INPUT` rules for the WireGuard port and for traffic on `passify0`, so a default-deny firewall such as ufw doesn't cut the mesh. A cloud provider's firewall still needs the UDP port opened by hand.
- The agent's control API listens only on its mesh address and needs a key only the main server has.
- `PASSIFY_MESH=off` turns it all off.

`passify machines` lists servers from the CLI.
