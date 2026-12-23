# Servers that stop answering

**Changed**

- Project pages no longer wait for a server that doesn't answer. Before, every
  page took 4 seconds or more while one server was out of reach.
- A server that still reports but can't be reached over the mesh now shows as
  **Unreachable**, with the reason, instead of Online.
- Deleting a service, environment or project on a server that can't be reached
  works. It goes at once, and what it left on the server is removed when the
  server answers again. The same happens when a service moves away from such a
  server. In the CLI and MCP, add `force`.
- A server can't be removed while a live deployment is still on it, or while
  something deleted there still waits to be cleaned up (`force=1` skips that).

**New**

- Move a service to another server with its data: an app's volumes, a dedicated
  database or bucket, or a compose stack's named volumes. Passify shows the
  size first, copies and compares everything, and starts the service there. If
  anything fails, it starts again where it was. The old copy stays for 7 days.
  In the CLI: `passify move <service> <server> --with-data`. Access lists and
  extended attributes of files aren't copied, which the plan says, and sparse
  files count with their full size.
- Delete a whole project with its services under Project → Settings.
- Copies of images kept for sending to other servers are now cleaned up too,
  by the daily image cleanup and by **Clean up images**. The running image and
  the two newest per service stay, so a rollback still works.

**Fixed**

- Restoring a backup from the panel works when the panel is opened over plain
  http, by the server's address. Before, it stopped with "crypto.randomUUID is
  not a function".
- Two services deployed to other servers for the first time at the same moment
  no longer get the same address there.
- A shared bucket or database whose stop was cut off by a restart is closed
  when Passify is back. Before, its key kept working while it showed as stopped.
- A service on one server can call a service on another by name on port 80 or
  443. Before, the call ended at the other server's own proxy.
- Apps no longer answer 404 for a moment after Passify restarts, when another
  server connected before Passify had found the running containers.
- Live CPU and memory of a service on a server that was just cut off answer
  within 4 seconds.

- A stopped service can be started again after Passify restarts or updates.
  Before, it showed as missing and had to be deployed.
- When the link to a server drops during a deploy, the service there is put in
  order as soon as the server answers again. Only one container of a service
  with data runs at a time: before one starts, any other is stopped.
- A deploy to another server that fails leaves nothing running there, also when
  the link drops before Passify can clean up. This includes compose stacks.
- After a failed first move, other services still find the service by name.
- A new service stays reachable when the agent on its server restarts right
  after the deploy.
- Rolling back a service that has moved since keeps it on its server, with its
  data.
- `passify stack plan`, `stack apply` and `up`, and the panel's plan for a
  `passify.json`, say when a changed server leaves data behind.
- A rename that is refused because the service is busy no longer changes the
  name.
- Deleting a service ends its running cron jobs, so its volumes go too.
- The link between servers no longer reopens its port every minute on machines
  without IPv6.

**Decisions**

- While a service moves, nothing else can start on it: no deploy, stop, restore
  or cron job.
- After a move, the other apps and stacks of the environment are deployed again,
  because they reach the service at its old address. Stacks from Git are only
  named, since a deploy could bring newer code.
- A server can't be renamed while a service moves from or to it with its data.
- A move with data needs a running service without undeployed changes, so it is
  known to work before it moves.
- A move is given up when the other server can't be reached for 45 seconds, so
  the service isn't away for longer than that.
- When the old server is lost for good in the middle of a move, remove it with
  `force=1`. The service can then be deployed on what was copied.
- An old copy left by a move has no "Go back": move the service back instead.
- The registry that holds those copies is stopped for the few seconds of its
  cleanup. A deploy to another server that starts meanwhile waits for it.
- A server with something still to clean up can only be removed with `force`.

**Not tested**

- Moves of many gigabytes; the biggest was 200 MB.
- File attributes beyond owner, mode and time (ACLs, extended attributes) may
  not come along.
- A server whose Docker hangs while its mesh link works: calls to it end after
  a time limit, but the server isn't shown as unreachable.
