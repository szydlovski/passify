# Databases

**New**

- Upgrade a dedicated Postgres, MySQL or MariaDB to a new major version, with
  its data: **Upgrade…** under Databases, `passify db upgrade`, or
  `services.database.upgrade` over MCP. Passify first checks that the new
  version starts and has the extensions the data needs, and that there is
  disk space. Then it copies everything, compares both copies (every table's
  row count), and switches.
- If anything fails, or Passify is stopped halfway, the old version starts
  again on its own data.
- The old data stays for 7 days. Go back to it or delete it under Databases.
- Move a Postgres, MySQL or MariaDB out of a compose stack into a database
  service of its own, with its data: **Move out…** on the stack's Compose
  page, `passify db move`, or `services.databases.move` over MCP. Passify
  shows the changed compose file first. A file kept in Passify is changed and
  deployed for you; a file in Git is yours to change, and the stack stays
  stopped until you deploy it or cancel.

**Changed**

- Changing a database's version to another major version in the settings is
  refused and points to the upgrade. Before, the new version could not start
  on the old data.

- A database that moves out of a stack keeps its container's variables, such as
  its time zone. What it can't keep (shared memory size, ulimits, variables
  that name a file) is listed before you confirm, and so are the services
  outside the stack that call it by a name it loses.
- An upgrade's log names everything it doesn't copy, at the start and again at
  the end: subscriptions, which come back switched off, what was put into
  `template1`, and MySQL's remote servers, plugins and components.
- A MySQL or MariaDB whose root login was limited to some machines stays that
  way after an upgrade or a move out of a stack.
- The disk space check counts a compose database that is kept in a folder.
- An upgrade that can't record its end, on a full disk for example, goes back to
  the old version. A move out of a stack that was cut off at any point finishes.

**Changed**

- A database whose environment follows a `passify.json` can't be upgraded, or go
  back to old data, until the file is unlinked. Before, the unchanged file was
  refused from then on.

**Decisions**

- The database is unavailable while its data is copied, so nothing written
  meanwhile can get lost.
- Settings changed inside the server (`ALTER SYSTEM`, `SET PERSIST`) are
  copied. Certificates and edited access rules (`pg_hba.conf`) are not; the
  upgrade's log names them.
- Going back doesn't bring along what was written after the upgrade. That
  newer data is kept for 7 days in turn.
- Redis and MongoDB upgrade their files themselves, so their version is still
  changed in the settings.
- Once the new version has been started on the network, its data is never
  deleted by a failure: the old version comes back and the new copy is listed
  under Old data as an unfinished upgrade.
- Refused before anything stops: template databases and those that take no
  connections, extra tablespaces, extensions or login methods the new
  version lacks, an image whose version differs from the one given, and
  MariaDB tables with row history when the old release can't export it.
- Materialized views are refreshed by the copy.
- Moving a compose database keeps its user names and passwords, so only the
  host changes. The old volume is never deleted.
- A compose database without a named volume, a MySQL without its root password
  in the environment, and MongoDB can't be moved this way. Restore a backup
  into a new database instead.

**Fixed**

- Backups, restores and restore drills of a MongoDB failed when its password
  starts with a dash, as about one in 64 generated ones did. They work now, and
  new passwords never start with one.
- Deleting an old copy of a service's data right after an upgrade was cancelled
  could fail with "volume is in use". Passify tries again for a few seconds.

**Not tested**

- Moving a database out of a stack that runs on another server.
- A disk that fills up during the copy. The unfinished copy is deleted before
  the old version starts again, but this was only checked by reading the code.
- Databases of many gigabytes. The copy is one stream per database, about as
  fast as a dump and a restore.
