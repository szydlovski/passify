---
title: Backups and restore
description: Encrypted backups of Passify itself and of your databases and volumes, on the server, in S3, on a NAS or on another server.
---

Passify has two backup systems that work the same way. Both encrypt each file with the key in `data/backup.key`, read it back to check it, and keep it on the server, in one or more storage locations, or both.

:::caution[Copy the backup key off the server]
**Backups → Show key.** Without it the backups can't be read. The key is never inside the backups themselves.
:::

## Storage locations

Add places for copies once in **Settings → Backups → Storage locations**:

| Kind | For | You need |
|---|---|---|
| **S3 bucket** | Cloudflare R2, Backblaze B2, AWS S3 and the like | Endpoint, bucket and a key |
| **SFTP** | A NAS or another server | SFTP turned on, a user, a password or private key |
| **Mounted folder** | A share (SMB, NFS) you mounted on the server | The path, such as `/mnt/nas/passify` |

**Check and save** writes a small file, lists it, reads it back and deletes it.
Give every Passify its own folder or prefix.

**SFTP** shows the server's fingerprint first. Compare it with what your NAS
shows, then confirm. From then on any other server is refused, so nobody can
pose as it. After reinstalling the NAS, confirm the new one.

**Mounted folder:** Passify leaves a file named `.passify-backups` there. When
the file is missing, or the folder is on the server's own disk, the share is
not mounted: Passify writes nothing instead of filling the server's disk.
Mount the share so that the user running Passify (root) may write to it, and
mount it at boot.

New to it? [Try your NAS](/docs/try-your-nas/) takes ten minutes.

## Choosing where backups go

- **Passify's own backup** and **app backups** each have a list of places, under
  **Settings → Backups**. Restores read the first one first.
- A service can have places of its own: on its **Backups** tab, untick
  **Copy to the usual places**.
- **Keep** says how long copies stay in a place: every backup of the last days,
  then the last one of each week, then of each month. The three newest and the
  newest good one always stay.
- When a service goes back from its own places to the usual ones, or isn't
  backed up any more, the copies it already has keep the rule they were made
  under. The three newest stay until you delete them there yourself.

## When a place is down

The backup is made and checked on this server first, then sent to every place at
the same time. One that is off, full or stuck doesn't hold up the others or the
next backup. The run says **Copy missing**, you get one alert (repeated once a
day while it lasts), and Passify tries again after 5 minutes, 15 minutes and
then every hour. **Try now** does it at once. When the place is back, the
missing copies are sent from the files on this server, and you get a second
message.

Files that a place still misses wait on this server for up to 14 days, also with
**Keep copies on this server** off. With less than 10 GB free only the usual
number stays, so a dead NAS can't fill the disk; older ones then never reach it.

## Passify itself (automatic)

Every night (03:00 server time by default) Passify takes a consistent copy of its data directory: `passify.db` through SQLite's `VACUUM INTO`, the master key, the API token and the rest. The last 3 runs stay in `data/backups/system/`; pick a storage location so they survive losing the server. No app data is in it.

## Your apps (opt in)

Nothing of yours is backed up until you choose. On a service's **Backups** section pick:

- **Databases**: dumped with `pg_dump`, `mysqldump` or `mongodump`. Redis is backed up as its volume.
- **Named volumes**: a tar of the volume. Leave large ones you don't need out.
- **Bucket files**: read while the [bucket](/docs/services/buckets/#backups) runs.
- **SQLite databases**: Passify finds them in the service's volumes and copies just that file, through SQLite's own backup, while the app keeps running. Pick this instead of the volume to leave the other files out, or next to it: a plain copy of a SQLite file the app is writing to may be damaged.

and the hour to run. The project's **Settings** shows every service's backups in one place, and the **Backups** page shows everything. App backups go to `data/backups/apps/`, storage locations, or both, with their own retention.

Databases inside Compose stacks can be [adopted](/docs/services/compose/#databases-inside-a-stack) so they're dumped instead of copied as files.

## Restoring

**Restore…** on a run uses the first good copy: this server's, then the places
in order. Pick another under **From**. A copy is downloaded and checked before
anything is overwritten.

Try a database into a new database first. Stop a service before restoring its volume or a SQLite database; restoring a SQLite database leaves the volume's other files alone.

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

## Command line and assistants

```sh
passify op storage.list
passify op storage.hostkey --body '{"host":"nas.example.com","port":22}'
passify op backups.copies.retry --body '{}'
passify drill run
```

Over MCP, the `backups` tool shows where each copy is and takes
`storage: ["NAS", "Cloud"]` for a service. Places are added by a person in the
panel, so no password passes through a chat. Backup settings are not part of
`passify.json`.

Passify proves its backups come back with [restore drills](/docs/restore-drills/).
