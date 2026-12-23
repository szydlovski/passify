---
title: Databases
description: Postgres, MySQL, MariaDB, MongoDB and Redis as first-class services.
---

A database is a service of kind `database` with an engine and a version (the image tag):

```json
{ "kind": "database", "database": { "engine": "postgres", "version": "17-alpine" } }
```

| Engine | `engine` | Example versions | Admin user |
|---|---|---|---|
| PostgreSQL | `postgres` (default) | `16`, `17`, `18`, `17-alpine` | `postgres` |
| MySQL | `mysql` | `8.4` | `root` |
| MariaDB | `mariadb` | `11` | `root` |
| MongoDB | `mongo` | `8` | `root` |
| Redis | `redis` | `7-alpine` | `default` |

Passify generates the password when you create it, gives the data a named volume, and adds a health check. The first database is named after the service unless you set `database`.

## Shared or dedicated

A Postgres database can be **shared**: instead of a server of its own, it gets a database and a login on the one Postgres server Passify runs for the whole instance. That login reaches only its own database.

```json
{ "kind": "database", "database": { "engine": "postgres", "shared": true } }
```

Shared databases are light: ten small apps don't need ten Postgres servers. The trade-offs:

- They share the server's CPU, memory and disk, so a busy one slows the others. `connections` caps how many connections each login may open (default 20, at most 100 of the server's 400).
- One version for all of them (Postgres 17), and restarts or upgrades of the server touch them all.
- Every login can see the names of the other databases and logins on the server (Postgres shows those to everyone; hiding them breaks `pg_dump`), never their data. Use a dedicated database when even the names are private.
- No extra databases, ports, limits, volumes or other servers: those belong to a dedicated database.
- Shared or dedicated is fixed once created. To move, create the other kind and restore a backup into it.

Passify names a shared database and its login (the service name plus a short id, so names never clash) and generates the password. Apps reach it at `shared-postgres.internal:5432`; `${{db.url}}` gives the whole URL, as for any database. Backups dump it with `pg_dump`, without owners, so a dump restores into a shared or a dedicated database alike. Stopping a shared database closes its login and ends its connections; deleting it keeps the data (login closed) unless you choose to delete the data too.

The panel offers both when you create a Postgres database; shared is preselected there. Through the API, the MCP server or a stack file, a spec without `"shared": true` makes a dedicated one; the MCP tools describe both side by side and favour neither. **Settings → Server** shows the shared server and which services use it (also `GET /api/v1/system/shared-postgres`, or the `system.shared_postgres` operation over MCP).

## Connecting

Other services in the same environment reach the database by its service name. Use a reference rather than copying the password:

```
DATABASE_URL = ${{db.url}}
```

`${{db.url}}` is the admin connection URL (`postgres://`, `mysql://`, `mongodb://` or `redis://`). Also available: `.host`, `.port`, `.user`, `.password`, `.name`, and the upper-case aliases `.DATABASE_URL`, `.REDIS_URL`, `.MYSQL_URL`, `.MONGO_URL`. See [Variables](/docs/variables/#references).

## More databases on one server

```json
"database": {
  "engine": "postgres", "version": "17",
  "databases": [{ "name": "crm" }, { "name": "analytics", "user": "metabase" }]
}
```

Each extra database gets its own owner and generated password. Passify creates missing ones on every deploy and keeps the passwords in step. Reference them as `${{db.crm.url}}`.

## Reaching it from your machine

Databases aren't published to the internet. Open an SSH tunnel, or publish a [TCP port](/docs/services/tcp-ports/) if you really need one. `passify run` and `passify env pull` give you the variables with references resolved.

## Backups

Pick the database on the service's **Backups** tab and it is dumped on schedule with `pg_dump`, `mysqldump` or `mongodump` (Redis as its volume). See [Backups](/docs/backups/).

## Upgrades

An image that behaves like the official one can take its place, with its tag: `"image": "timescale/timescaledb:2.17.2-pg17"` or `"image": "pgvector/pgvector:pg17"`. Set `version` to the engine's version too.

Changing `version` to another minor version redeploys with the new image on the same volume. A new major version of Postgres, MySQL or MariaDB can't read the old files, so it can't be set there: use [Upgrade](/docs/services/database-upgrades/), which copies the data over and keeps the old one for 7 days.
