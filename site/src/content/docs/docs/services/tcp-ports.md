---
title: TCP ports
description: Publish a raw TCP port for databases, game servers or anything not HTTP.
---

```json
"ports": [{ "port": 5432, "public": 21001, "public6": 5432 }]
```

passifyd listens on the public port and forwards each connection to the running container, so deploys switch over without closing the port.

| Field | |
|---|---|
| `port` | The container's port |
| `public` | IPv4 port on the server. Leave it out and Passify picks one |
| `public6` | IPv6 port, when it should differ |

Without `public`, Passify takes a free port from the IPv4 ranges in **Settings → Network → TCP ports** when you set them, else the container's own port when it's free.

## Servers behind NAT

On a NAT VPS that forwards only some IPv4 ports, list those in **Settings → Network → TCP ports**, with the outside number when the provider maps them differently (for example 40000–40019 → 20000–20019). IPv6 usually has every port, so `public6` can keep the usual one.

Changing ports restarts nothing. Environment copies and previews don't copy ports.
