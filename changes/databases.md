# Database upgrades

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

**Changed**

- Changing a database's version to another major version in the settings is
  refused and points to the upgrade. Before, the new version could not start
  on the old data.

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

**Not tested**

- A disk that fills up during the copy. The unfinished copy is deleted before
  the old version starts again, but this was only checked by reading the code.

- Databases of many gigabytes. The copy is one stream per database, about as
  fast as a dump and a restore.
