# Shared buckets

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
closes its key. Deleting it keeps the files, closed, unless you delete the data
too. **Settings → Servers** lists files kept this way, and can delete them.
