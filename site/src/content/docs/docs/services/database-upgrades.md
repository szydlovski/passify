---
title: Upgrade a database
description: Take Postgres, MySQL or MariaDB to a new major version, with a way back.
---

A new major version of Postgres, MySQL or MariaDB can't read the files of the
old one. Passify copies the data over for you.

1. Open the database, then **Settings → Databases → Upgrade…**
2. Pick the version. If the database runs an image of its own, such as
   pgvector, give the same image for the new version.
3. Follow the operation. The database is unavailable from "Stop the old
   version" until the end: seconds for a small database, longer for a big one.

Or from the command line:

```sh
passify db upgrade acme.production.db 18 --yes
```

In an environment that follows a `passify.json`, unlink the file first, upgrade
the database, set the new version in the file, and link it again.

## What happens

1. **Check**, while the database still runs: the new version starts on an
   empty volume, has every extension you use, and there is room for a second
   copy of the data.
2. **Copy**: the old version stops, and its users, databases and server
   settings are copied into the new volume.
3. **Compare**: databases, tables, row counts, sequences and users must match.
4. **Switch**: the new version starts under the same name and password, so
   your apps need no change.

If a step fails, or the server restarts in the middle, the old version starts
again on its own data. Nothing is ever written to the old copy.

## Go back

The old data stays for 7 days under **Old data** on the same page. **Go back**
runs the old version on it again. What was written since the upgrade is not in
it; that data is kept for 7 days in turn.

```sh
passify db old acme.production.db
passify db back acme.production.db --yes
```

## Not copied

- Postgres: replication slots, certificates inside the data folder, an edited
  `pg_hba.conf`, and what was put into `template1`. Subscriptions are copied but
  switched off: turn them on again with `ALTER SUBSCRIPTION … ENABLE`, or drop
  them, because their publisher keeps its log until they read it.
- MySQL and MariaDB: remote servers (`CREATE SERVER`), plugins, components and
  loadable functions.

The operation's log names the ones you have. Databases that use
tablespaces outside the data folder, or whose data is in a folder of the
server instead of a volume, are refused.
