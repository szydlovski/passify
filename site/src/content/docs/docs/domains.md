---
title: Domains and HTTPS
description: Hosts, path routing, automatic certificates, Cloudflare DNS and the platform domain.
---

## Adding a domain

```json
"domains": [
  { "host": "acme.com", "port": 3000 },
  { "host": "acme.com", "paths": ["/api", "/auth"], "port": 8080 }
]
```

| Field | |
|---|---|
| `host` | The host name. Empty: the service's [platform address](#platform-domain) |
| `paths` | Path prefixes. Several services can share a host; the longest matching path wins |
| `port` | The port the container listens on |
| `target` | Compose only: which service of the stack gets the traffic |
| `https` | `true` by default. Set `false` for `*.localhost` and LAN names |
| `redirect`, `access`, `allow`, `open`, `headers`, `strictHttps`, `uptime` | See [Domain options](/docs/domain-options/) |
| `proxied` | Put the record behind Cloudflare's proxy when Passify manages its DNS. Off by default |

A domain works once its DNS points at the server. Caddy gets a Let's Encrypt certificate on its own and renews it.

### Moving a live domain here

Caddy can only get a certificate once the domain points at the server, so a domain that is live elsewhere would have a short HTTPS gap when it moves. When the domain's zone is [connected](#cloudflare-dns), get the certificate first: **Get certificate now** on the service's Domains tab, or

```sh
passify domains cert shop.example.com
```

Passify proves the domain is yours with a DNS record, so nothing changes for visitors. It renews the certificate 30 days before it expires for as long as a service routes the domain.

## The Domains page

**Settings → Domains** lists every host the proxy answers for, each with one status: **Working**, **Local** (`*.localhost`), **DNS not managed**, **Stopped**, or a DNS problem. Open a domain for its routes, HTTPS and DNS records.

## Cloudflare DNS

Connect Cloudflare in **Settings → Network** with an API token, and Passify writes and removes `A`/`AAAA` records for your domains. See [GitHub and Cloudflare](/docs/integrations/#cloudflare).

With the **Cloudflare Tunnel** on, domains get a proxied CNAME to the tunnel instead. Cloudflare routes a tunnel only to zones in the Cloudflare account it was made in. One API token can see zones from several accounts, but a domain from another account can't use the tunnel: a CNAME to it gives Cloudflare **error 1033**. Passify doesn't write that CNAME. It marks the domain **other account** and says so when you add it. Move the zone into the tunnel's account, use a domain from that account, or set the server's public IP so Passify can write `A` records instead.

## Platform domain

Set one in **Settings → Domains**, say `apps.example.com`, and every routed service also answers at

```
<service>-<environment>-<project>.apps.example.com
```

with no DNS work per service. Which services get this automatic address:

| Service | Automatic address |
|---|---|
| Any service with a domain | Yes, next to its own host |
| A domain entry with no `host` (`{"port": 8080}`, compose also `"target"`) | Yes, and only that address |
| Static site with no domains at all | Yes, on its own |
| App, worker, database, bucket or compose stack with no domains | No (add a domain with no host to give it one) |
| Anything, when no platform domain is set | No |

The service page, `passify` CLI and the MCP `overview`/`get_service` list the addresses a service answers at. Passify keeps one `*.apps.example.com` record in the connected Cloudflare zone and gets one wildcard certificate from Let's Encrypt through a DNS challenge, renewed 30 days before it expires.

- Without the Cloudflare Tunnel the record is DNS only and points at this server; Passify serves HTTPS with its wildcard certificate.
- With the tunnel on for that zone the record is a proxied CNAME to the tunnel and Cloudflare serves HTTPS. Cloudflare's free certificate covers only one level (`*.example.com`), so either use the zone itself as the platform domain or add an Advanced Certificate for `*.apps.example.com`.
- Custom domains under the platform domain keep their own records. If a record Passify didn't make already uses a generated name, the wildcard never reaches it; **Settings → Domains** lists those as shadowed.

A service can use only its platform address: **Domains → Add platform address**, or a domain with an empty `host`. [Environment copies and previews](/docs/previews/) get their addresses here.

## The panel's own domain

**Settings → Domains → Panel domain** serves the panel on HTTPS through the same proxy. See [Install](/docs/install/#reach-the-panel).
