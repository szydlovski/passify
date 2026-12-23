# Buckets

**New**

- Shared buckets: a bucket and key of its own on one storage server that
  Passify runs for all of them, instead of a server per bucket. Choose
  **Shared** when you create a bucket, or set `bucket.shared` to `true`. A key
  opens only its own bucket. Size limits and public files work as before.
- **Settings → Servers** shows the shared storage server, who uses it, and how
  much each bucket holds.

**Changed**

- A domain taken off a bucket stops serving its public files on the storage
  server as well. Before, only the proxy stopped sending visitors there.
- The panel preselects Shared for a new bucket. The API, CLI and MCP still make
  a dedicated one unless asked.

**Decisions**

- Passify names a shared bucket and makes its key. Neither can be chosen or
  changed; for a new key, create a new bucket.
- Shared or dedicated is fixed once a bucket is created, as for databases.
- The shared storage server runs on the main server. Services on other servers
  reach it over the mesh.
- Deleting a shared bucket keeps its files on the server, closed, unless you
  delete the data too.
