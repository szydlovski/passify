---
title: Buckets
description: S3-compatible storage with a generated key.
---

```json
{ "kind": "bucket", "bucket": { "quota": 10 } }
```

A bucket service is S3-compatible storage with one bucket and a generated key. `quota` is in GiB (0 for none).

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

## Domains

- A domain on port **3900** exposes the S3 API.
- A domain on port **3902** serves the bucket's files read-only to anyone (`index.html` for directories), like a CDN.

The data volume is backed up like any other volume.
