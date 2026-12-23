---
title: Move a database out of a stack
description: Turn a Postgres, MySQL or MariaDB inside a compose stack into a database service, with its data.
---

A database that runs inside a compose stack can become a database service of its
own, with all its data. If the stack had backups, the
new service gets daily dumps at the same hour. It can be upgraded, and has
references such as `${{shop-db.url}}` that other services can use.

1. Open the stack, then **Settings → Compose file → Databases → Move out…**
2. Read what changes in the compose file, and check the places Passify points
   out and what the new service doesn't get, such as published ports. User names
   and passwords stay the same; only the host is new. The container's variables,
   such as its time zone (`TZ`), come along. If you give the database a name
   other than `<stack>-<service>`, Passify names the services outside the stack
   that use the old one.
3. Press **Move**. The stack is stopped while its data is copied.

If the compose file is kept in Passify, the changed file is deployed as part of
the move. If it is in Git, the stack stays stopped until you deploy a file
without the database. Copy the new file from the dialog, have the commit ready,
and push it when the operation is done. **Cancel move…** starts the stack on its
old database again.

```sh
passify db move acme.production.shop db --file docker-compose.new.yml   # shows the plan
passify db move acme.production.shop db --yes
```

Nothing is written to the old volume and it is never deleted. If a step fails,
the stack starts as it was.

If you cancel after the copy, the new database is stopped and stays until you
delete it. What the stack writes from then on is only in the old one.

Postgres, MySQL and MariaDB can be moved. The database needs a named volume or a
directory of the server for its data. Postgres must have its real password in
the environment (`POSTGRES_PASSWORD` or `POSTGRES_PASSWORD_FILE`), and MySQL and MariaDB need the root password in the container's environment.
