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
