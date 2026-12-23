# Backups in several places

A backup can be copied to several places. Each has its own rules for how long
copies stay, and Passify shows for each whether the copy is there and intact.
Losing one place, or one place being off for a week, costs you nothing.

## Kinds of places

Add them under **Settings → Backups → Storage**:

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

## Choosing where backups go

- **Passify's own backup** and **app backups** each have a list of places, under
  **Settings → Backups**. Restores read the first one first.
- A service can have places of its own: on its **Backups** tab, untick
  **Copy to the usual places**.
- **Keep** says how long copies stay in a place: every backup of the last days,
  then the last one of each week, then of each month. The three newest and the
  newest good one always stay.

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

## Restoring

**Restore…** on a run uses the first good copy: this server's, then the places
in order. Pick another under **From**. A copy is downloaded and checked before
anything is overwritten.

## Checking

The weekly restore drill also looks into every place: are all copies there, with
the right size? One is downloaded in full and compared, a different one each
week. Missing and damaged copies are sent again if this server still has them.
A damaged or missing copy fails the drill, and automatic updates wait. A place
that is merely off doesn't fail it; that has its own alert.

## Command line and assistants

```sh
passify op storage.list
passify op storage.hostkey --body '{"host":"nas.example.com","port":22}'
passify op backups.copies.retry --body '{}'
passify drill
```

Over MCP, the `backups` tool shows where each copy is and takes
`storage: ["NAS", "Cloud"]` for a service. Places are added by a person in the
panel, so no password passes through a chat. Backup settings are not part of
`passify.json`.
