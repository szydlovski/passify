---
title: Move a service with its data
description: Take volumes, databases and buckets along to another server.
---

A service can move to another server and take its data along: the named volumes
of an app, a dedicated database or bucket, and the named volumes of a compose
stack.

1. Open the service, then **Settings → General → Server** and pick the server.
2. Press **Move with data…**. Passify measures the data and shows the size, the
   free space there, and the services that are deployed again afterwards.
3. Press **Move** and follow the operation.

```sh
passify move acme.production.db node2 --with-data         # shows the plan
passify move acme.production.db node2 --with-data --yes
```

To start empty on the other server instead, save and deploy the new server as
an ordinary change.

## What happens

1. **Prepare**: the image is sent to the new server while the service still runs.
2. **Stop**: the service is unavailable from here until the end.
3. **Copy**: each volume is copied over the encrypted link between the servers,
   and every file is compared: its content, owner, permissions and time.
4. **Start**: the service starts on the new server and gets its traffic once it
   is healthy. The other apps and stacks of its environment are deployed again,
   to find it at its new address. Stacks whose file is in Git are not: the plan
   names them, and you deploy them yourself.

If a step fails, the service starts again where it was. The same happens when
Passify restarts in the middle or the link between the servers is lost for
about a minute. If the service wrote anything on the new server before it failed
there, that copy stays for 7 days under **Old data**.

If the link breaks just after the service has started on the new server, it is
started on the old one again, and runs on both until the link is back. Each has
its own data, but jobs from a queue outside could be done twice.

Nothing else can start on the service while it moves, cron jobs included. A job
that already runs is waited for, up to 5 minutes, before the service stops.

Access lists (ACLs) and extended attributes of files aren't copied. Files with
holes (sparse files, as some databases and disk images use) are written out in
full, and the size in the plan counts them that way.

## The old copy

It stays for 7 days under **Settings → Volumes & files → Old data**, where you
can delete it earlier. When you move the service back while a copy is still
there, Passify asks before it replaces that data (`--replace`).

## What can't move

- Folders of the server mounted into a service, and external volumes. Passify
  names them and changes nothing.
- Shared databases and shared buckets. They live on the main server.
- A volume that another service uses too.
- A volume without a name in a compose file stays behind; the plan says so.

## If the old server never comes back

A move that is cut off before everything is copied waits for the old server. If
that server is gone for good, remove it with force
(`passify api DELETE '/servers/<id>?force=1'`), then deploy the service. It runs
on what was copied until then; restore a backup if that isn't all of it.
