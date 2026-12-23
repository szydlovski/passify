# Move a database out of a compose stack

A database that runs inside a compose stack can become a database service of its
own, with all its data. It then gets daily dumps, version upgrades, and
references such as `${{shop-db.url}}` that other services can use.

1. Open the stack, then **Settings → Compose file → Databases → Move out…**
2. Read what changes in the compose file, and check the places Passify points
   out. User names and passwords stay the same; only the host is new.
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

Postgres, MySQL and MariaDB can be moved. The database needs a named volume, and
MySQL and MariaDB need the root password in the container's environment.
