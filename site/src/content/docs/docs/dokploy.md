---
title: Move from Dokploy
description: Take over the services Dokploy runs on a server, one at a time, without a rebuild or a data copy.
---

Passify can take over what Dokploy runs on the same server. A service keeps its image, variables, data, domains and the name other services reach it by, so you can move one at a time and stop in between. Nothing is deleted in Dokploy: it only scales a service to zero, and **Give back** scales it up again.

Back up your databases first.

## 1. Install Passify next to Dokploy

Run the [installer](/docs/install/) on the server. It sees Dokploy's Traefik on ports 80 and 443 and puts Passify's own proxy on 7180 and 7143 for now. Traefik keeps serving your domains the whole time.

If your images are private, add the [registry login](/docs/integrations/) too. The takeover doesn't need it, the next deploy does.

## 2. Import

**Settings → Servers & updates → Move from Dokploy** lists every app, Postgres database and compose stack, with what to know before moving it. On the command line:

```sh
passify dokploy                                     # the list
passify dokploy show acme-api-x1y2z3                # one, with its notes
passify dokploy import acme-api-x1y2z3 acme.production.api
```

Importing copies the settings and changes nothing that runs. Look the service over and adjust it before the next step.

For Postgres, Passify also takes over the extra databases whose owner's login it finds in another service's connection string. Others stay in the volume and keep working, but Passify doesn't back them up.

## 3. Take over

```sh
passify dokploy takeover acme-api-x1y2z3
passify dokploy giveback acme-api-x1y2z3            # back to Dokploy
```

| | While it moves |
|---|---|
| App without a volume | The new container starts first, then the old one stops. A request during the switch can still reach an app that is starting |
| App that writes to a volume, database | Down for a few seconds: two programs must not write to the same data |
| Compose stack | Its containers are replaced in place, with the same volumes |

The container runs the image that runs now, not a newer one under the same tag. If it doesn't become healthy, Dokploy runs the old one again and the operation says why.

Take the databases over before or after their apps, in any order. Once a service has moved, change CI to [deploy to Passify](/docs/security/): a deploy in Dokploy would start its copy again, and the list warns when that happens.

## 4. Hand over ports 80 and 443

When everything with a domain has moved:

1. Get the certificates ahead of time: `passify domains cert app.example.com` for each domain (needs the [DNS zone connected](/docs/domains/)). Without this, Caddy gets them right after the switch, and HTTPS fails for that minute.
2. On the server, stop Traefik: `docker stop dokploy-traefik` (or `docker service scale dokploy-traefik=0` if it is a service).
3. Set `PASSIFY_HTTP_PORT=80` and `PASSIFY_HTTPS_PORT=443` in `/etc/passify/passify.env`, then `systemctl restart passify`.

The domains don't answer between steps 2 and 3. To go back, put the ports back, restart Passify and start Traefik.

A stack that comes from a Git repository loses its Traefik routes when you take it over, because Dokploy adds them to its own copy of the file. Take it over right before this step.

## What isn't imported

- Databases other than Postgres come over as apps with their volume; Passify doesn't back those up as databases.
- Traefik middlewares (basic auth, redirects), published ports and Dokploy's schedules: the notes of each service name the first two.
- Stacks that mount files Dokploy keeps next to them, and services with a changed entrypoint or Swarm secrets. The list says so.

Keep Dokploy installed until you are sure you won't give anything back. Don't remove `dokploy-network` or a service's volumes: the moved services use them.
