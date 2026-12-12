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

Changing `version` redeploys with the new image on the same volume. Minor versions are safe; a major Postgres upgrade needs a dump and restore: back up, create a new database service with the new version, restore into it, and point your apps at it.
