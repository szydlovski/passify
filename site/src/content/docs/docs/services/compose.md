---
title: Compose stacks
description: Run a docker-compose file from Git or pasted into the panel.
---

When something ships as a `docker-compose.yml`, run it as a Compose stack:

```json
{ "kind": "compose", "git": { "repo": "acme/tools" }, "compose": { "path": "deploy/compose.yml" } }
```

or paste the file in:

```json
{ "kind": "compose", "compose": { "inline": "services:\n  ntfy:\n    image: binwiederhier/ntfy\n    command: serve\n" } }
```

The checkout from Git is kept between deploys. The service's variables are written to a `.env` next to the compose file, so `${VAR}` in the file works as usual.

## Domains

A domain on a compose stack names which service inside the stack gets the traffic:

```json
"domains": [{ "host": "ntfy.acme.com", "port": 80, "target": "ntfy" }]
```

## Host access

A deploy is refused when the file reaches past its own containers, and the error names what it found: `privileged`, `cap_add`, devices, a GPU, a `runtime`, any `security_opt` except `no-new-privileges`, the host's network or processes, files outside the checkout, or another stack's volumes and networks. A writable mount of the folder the compose file is in (`./:/app`) is refused too, because the stack could change its own file: add `:ro`, or mount a folder inside it. For the same reason, nothing else the deploy reads can be inside a folder the stack can write to. If you trust everyone who can change the file, turn on **Allow host access** on the service's **Compose** tab. A stack file can't turn it on.

## Files

`files` entries can go to one service of the stack (`"service": "ntfy"`) or to all of them.

## Databases inside a stack

A stack that runs an official `postgres`, `mysql`, `mariadb` or `mongo` image shows it on its **Backups** tab. **Adopt** it, and its databases are dumped with the credentials from the stack's environment instead of a tar of the volume. The stack itself isn't changed.

A Postgres, MySQL or MariaDB can also [move out of the stack](/docs/services/compose-databases/) and become a database service of its own, with its data.

:::note
Stacks can run on another server too: see [More servers](/docs/multi-server/).
:::

## Taking over a running stack

`compose.project` sets the compose project name. Give it the name of a stack that already runs on the server (`docker compose ls` lists them) and the first deploy replaces its containers in place and keeps its volumes. The name can't change after the first deploy, and a [stack file](/docs/stack-file/) can't set it.
