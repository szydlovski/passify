# Buckets

**New**

- Shared buckets: a bucket and key of its own on one storage server that
  Passify runs for all of them, instead of a server per bucket. Choose
  **Shared** when you create a bucket, or set `bucket.shared` to `true`. A key
  opens only its own bucket. Size limits and public files work as before.
- **Settings → Servers** shows the shared storage server, who uses it, and how
  much each bucket holds.

**Changed**

- The panel preselects Shared for a new bucket. The API, CLI and MCP still make
  a dedicated one unless asked.

**Decisions**

- Passify names a shared bucket and makes its key. Neither can be chosen or
  changed; for a new key, create a new bucket.
- Shared or dedicated is fixed once a bucket is created, as for databases.
- The shared storage server runs on the main server. Services on other servers
  reach it over the mesh.
- Deleting a shared bucket keeps its files on the server, closed, unless you
  delete the data too. **Settings → Servers** lists such files and can delete
  them.
- Public files of a shared bucket are served to the proxy alone, so a password
  or sign-in on the domain can't be avoided from another service.

**Fixed**

- A failed step while setting up a bucket could write the bucket's secret key
  into the operation's error. Errors no longer show what they were given.
