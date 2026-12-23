---
title: Domain options
description: Redirects, passwords and sign-in, response headers, strict HTTPS and uptime checks for a domain.
---

Everything here belongs to one entry of a service's `domains`, is off until you set it, and works the same in the panel (**Settings → Domains & ports → Options**), `passify domains`, the MCP tools and `passify.json`.

```json
"domains": [
  { "host": "acme.com", "port": 3000,
    "access": "password", "open": ["/api/webhooks"],
    "headers": { "X-Robots-Tag": "noindex" }, "strictHttps": true,
    "uptime": { "path": "/health" } },
  { "host": "www.acme.com", "redirect": { "to": "acme.com" } }
]
```

| Field | |
|---|---|
| `redirect` | `{ "to": "acme.com", "permanent": true }` sends visitors on, with the same path and query. Such an entry has no port. Write `http://acme.com` for a target without HTTPS |
| `access` | `password`, `signin` (a Passify sign-in) or `public` |
| `allow` | Addresses or ranges, such as `203.0.113.0/24`. Nobody else gets in, on top of `access` |
| `open` | Path prefixes everyone may use on a protected domain |
| `headers` | Set on every response of the service, not on Passify's own sign-in pages |
| `strictHttps` | Browsers use only HTTPS there for a year (HSTS, without subdomains) |
| `uptime` | `{ "path": "/health", "status": 200 }`: ask for the page every minute. Without `status`, any answer below 400 is fine |

## Redirects

**Add www and redirect it** on a domain adds the other spelling. A redirect is temporary (307) until you make it permanent (308): browsers remember a permanent one, so turn that on once you're sure. Passify refuses redirects that point at themselves or in a circle, across services too. The host still needs its DNS record; it gets a certificate like any other.

```sh
passify domains add acme.production.web www.acme.com --redirect acme.com
```

## Protecting a domain

- **Password:** one per service, for all of its domains that ask for one. Set it under **Visitor Password** on the same page or with `passify domains password <service>` (it is read from the terminal, never an argument). It is stored as a hash, on its own: a spec or a `passify.json` can't hold it. Until you set one, nobody gets in. A new password signs everyone out.
- **Passify sign-in:** anyone who can sign in to the panel, read-only users too. It ends when they sign out of the panel or lose access to it, and after 7 days.
- **Addresses:** with another proxy in front of Passify, name it in `PASSIFY_TRUSTED_PROXIES`. Without that every visitor has that proxy's address, and a range that covers it lets everyone in. The same can happen to visitors over IPv6, which Docker may pass on from its own address (such as `172.18.0.1`): don't allow Docker's ranges, and protect with a password as well if the server has IPv6. Behind Cloudflare's proxy without its tunnel, Passify sees Cloudflare's address instead of the visitor's, and says so when you save.

The service's generated address gets the strictest protection of its domains, so it isn't a way around. To leave it open on purpose, add an entry without a host and with `"access": "public"`. A rollback never changes who gets in. TCP ports you publish are not covered.

A sign-in counts for one host. Under a protected wildcard domain, visitors sign in on each host once. A host that another service lists by name, on any path, is not part of the wildcard: list it by name too if it needs protection.

Every entry with the same host in a service needs the same protection; use `open` for the parts that are public. A path that could be read in two ways (`..`, encoded slashes, `;`) never counts as open.

Passify decides each request. While it is restarting or can't be reached, a protected domain answers 503 instead of opening up. Previews work the same way.

Passify's proxy keeps its own cookies from your services. A websocket that is open when you change the protection stays open for up to an hour.

## Uptime

Passify asks for the page through its own proxy, on this server. That covers the app, the proxy and the certificate, not DNS or the network outside. The check gets past the domain's protection by itself, and isn't counted in the traffic figures.

Three failures in a row raise an alert (**acme.com is down**, with the reason), the first success after that another with how long it lasted. A service that is stopped, being deployed or asleep isn't checked. **Observe** shows the last 30 days; `passify uptime <service>` and the `domains` tool show the same.
