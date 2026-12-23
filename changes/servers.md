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

- Delete a whole project with its services under Project → Settings.
- Copies of images kept for sending to other servers are now cleaned up too,
  by the daily image cleanup and by **Clean up images**. The running image and
  the two newest per service stay, so a rollback still works.

**Fixed**

- A service on one server can call a service on another by name on port 80 or
  443. Before, the call ended at the other server's own proxy.
- Apps no longer answer 404 for a moment after Passify restarts, when another
  server connected before Passify had found the running containers.
- Live CPU and memory of a service on a server that was just cut off answer
  within 4 seconds.

- A stopped service can be started again after Passify restarts or updates.
  Before, it showed as missing and had to be deployed.

**Decisions**

- The registry that holds those copies is stopped for the few seconds of its
  cleanup. A deploy to another server that starts meanwhile waits for it.
- A server with something still to clean up can only be removed with `force`.

**Not tested**

- A server whose Docker hangs while its mesh link works: calls to it end after
  a time limit, but the server isn't shown as unreachable.
