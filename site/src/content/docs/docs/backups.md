---
title: Backups and restore
description: Encrypted backups of Passify itself and of your databases and volumes, on the server and in S3.
---

Passify has two backup systems that work the same way. Both encrypt each file with the key in `data/backup.key`, read it back to check it, and keep it on the server, in a storage location, or both.

:::caution[Copy the backup key off the server]
**Backups → Show key.** Without it the backups can't be read. The key is never inside the backups themselves.
:::

## Storage locations

Add an S3-compatible bucket once in **Settings → Backups**: Cloudflare R2, Backblaze B2, AWS S3, RustFS or anything compatible. Each backup system picks a location. Both may share one bucket; files go under `<prefix>system/` and `<prefix>apps/`.

## Passify itself (automatic)

Every night (03:00 server time by default) Passify takes a consistent copy of its data directory: `passify.db` through SQLite's `VACUUM INTO`, the master key, the API token and the rest. The last 3 runs stay in `data/backups/system/`; pick a storage location so they survive losing the server (kept 14 days by default). No app data is in it.

## Your apps (opt in)

Nothing of yours is backed up until you choose. On a service's **Backups** section pick:

- **Databases**: dumped with `pg_dump`, `mysqldump` or `mongodump`. Redis is backed up as its volume.
- **Named volumes**: a tar of the volume. Leave large ones you don't need out.
- **SQLite databases**: Passify finds them in the service's volumes and copies just that file, through SQLite's own backup, while the app keeps running. Pick this instead of the volume to leave the other files out, or next to it: a plain copy of a SQLite file the app is writing to may be damaged.

and the hour to run. The project's **Settings** shows every service's backups in one place, and the **Backups** page shows everything. App backups go to `data/backups/apps/`, a storage location, or both, with their own retention.

Databases inside Compose stacks can be [adopted](/docs/services/compose/#databases-inside-a-stack) so they're dumped instead of copied as files.

## Restoring

From the **Backups** page, restore a database dump or a volume archive. Try a database into a new database first. Stop a service before restoring its volume or a SQLite database; restoring a SQLite database leaves the volume's other files alone.

Moving Passify to a new server:

```sh
# install Passify on the new server, then:
sudo systemctl stop passify
sudo /opt/passify/passifyd backup restore-data -key key.txt -force data.tar.gz.pfyb /opt/passify/data
sudo systemctl start passify
# deploy the services, then restore their databases and volumes from the Backups page
```

Decrypting any single file, for `pg_restore` or `tar` (a SQLite database is gzipped: `gunzip` it):

```sh
passifyd backup decrypt -key key.txt pg-acme.production.db-db.dump.pfyb db.dump
```

Passify proves its backups come back with [restore drills](/docs/restore-drills/).
