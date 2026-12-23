# Buckets

**New**

- Shared buckets: a bucket and key of its own on one storage server that
  Passify runs for all of them, instead of a server per bucket. Choose
  **Shared** when you create a bucket, or set `bucket.shared` to `true`. A key
  opens only its own bucket. Size limits and public files work as before.
- **Settings → Servers** shows the shared storage server, who uses it, and how
  much each bucket holds.
- Backups of a bucket's files, for shared and dedicated buckets on any server.
  They are read while the bucket runs, with their content type and other
  headers. A restore writes them into the same bucket or another one, over files
  with the same name, and deletes nothing.

**Changed**

- The panel preselects Shared for a new bucket. The API, CLI and MCP still make
  a dedicated one unless asked.

- Stopping or deleting a shared bucket or database starts its server when that
  is down, because only the server can close the key or login. Before, they
  opened it again as soon as the server was back.

**Decisions**

- A dedicated bucket whose backup policy copies its volume keeps doing that. New
  policies copy the files instead: a copy of the volume of a running bucket may
  not be whole.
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
