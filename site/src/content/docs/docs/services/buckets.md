---
title: Buckets
description: S3-compatible storage with a generated key.
---

```json
{ "kind": "bucket", "bucket": { "quota": 10 } }
```

A bucket service is S3-compatible storage with one bucket and a generated key, on a storage server of its own or [a shared one](#shared-or-dedicated). The panel preselects shared; the API, CLI and MCP make a dedicated one unless asked. `quota` is in GiB (0 for none).

`region` is the region the S3 API answers as. New buckets use `us-east-1`, which is what most S3 libraries assume when a tool gives no way to set one, so they work without extra settings. Buckets made before 1.2.1 answer as an older default region name: set `"region": "us-east-1"` and redeploy the bucket and the services that use it to switch. A request signed for another region fails with a bare `400` on `HeadBucket`.

Other services connect with references (path-style addressing):

```
S3_ENDPOINT          = ${{files.endpoint}}
S3_BUCKET            = ${{files.bucket}}
AWS_ACCESS_KEY_ID    = ${{files.accessKeyId}}
AWS_SECRET_ACCESS_KEY= ${{files.secretAccessKey}}
AWS_REGION           = ${{files.region}}
```

`files` is the bucket service's name. `.publicEndpoint` and `.publicUrl` give the addresses from outside when it has domains.

## Shared or dedicated

A bucket can be **shared**: instead of a storage server of its own, it gets a
bucket and a key on the one storage server Passify runs for all shared buckets.
The key opens only that bucket.

```json
{ "kind": "bucket", "bucket": { "shared": true, "quota": 10 } }
```

| | Shared | Dedicated |
| --- | --- | --- |
| Containers | one for all | one each |
| Runs on | the main server | any server |
| CPU, memory, restarts | shared | its own, with limits |
| Bucket name and key | made by Passify | yours to choose |
| Size limit, public files | yes | yes |

Services use the same references for both, such as `${{files.endpoint}}` and
`${{files.bucket}}`. Services on other servers reach a shared bucket over the
mesh.

Shared or dedicated is fixed once a bucket is created. Stopping a shared bucket
closes its key (Passify starts the storage server for that if it is down). Deleting it keeps the files, closed, unless you delete the data
too. **Settings → Servers & updates** lists files kept this way, and can delete them.

## Domains

- A domain on port **3900** exposes the S3 API.
- A domain on port **3902** serves the bucket's files read-only to anyone (`index.html` for directories), like a CDN.

## Backups

Turn on backups for a bucket on its Backups tab, as for a database. Passify reads
the files while the bucket runs and keeps their content type and other headers.
This works for shared and dedicated buckets, on any server.

A restore writes the files into the same bucket or another one. A file with the
same name is replaced; nothing else in the bucket is deleted. The bucket must be
running. If it has a size limit, leave room for the backup.

A dedicated bucket whose backups copied its volume before 2.0 keeps doing that until you change it.
