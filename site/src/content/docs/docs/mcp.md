---
title: MCP for agents
description: Connect Claude or another assistant to Passify over MCP.
---

passifyd serves MCP over Streamable HTTP at `/mcp`. Give your assistant the address, for example `https://passify.example.com/mcp` (**Settings → Access** shows yours):

- **Claude**: Settings → Connectors → Add custom connector.
- **Claude Code**:
  ```sh
  claude mcp add --transport http passify https://passify.example.com/mcp
  ```

The assistant registers itself and sends you to the panel to approve it (OAuth 2.1 with dynamic client registration and PKCE). It then acts with your access. Its work shows up as "Claude for you@example.com" in deployments and activity, and **Settings → Access** lists connected apps and disconnects them.

App tokens work only at `/mcp`, last an hour, and refresh for 30 days after last use. Rotating the API token ends them all.

## Secrets stay secret

Variables, build secrets, build args and passwords come back as `<hidden>`. Leaving `<hidden>` in a spec keeps the stored value. Copying, moving and promoting variables works without revealing them.

## Tools

| Tool | |
|---|---|
| `overview` | The Passify version (and latest release), what runs and what needs attention |
| `get_service` | A service's spec and state |
| `create_service` | A new service |
| `update_spec` | Always plans first; `apply=true` saves, `deploy=true` rolls out |
| `deploy` | Deploy a service; `upload=true` deploys a local folder instead (see below) |
| `service_action` | Restart, stop, start, rollback |
| `get_operation` | An operation; `wait=true` follows it to the end |
| `service_logs` | Recent logs |
| `variables` | Set, require, copy, move, promote, link (never values) |
| `domains` | Domains and their status |
| `backups` | Backups and restores |
| `delete_service` | Remove a service |
| `find_operations` | Search every API operation by name |
| `call_operation` | Call any API operation |
| `run_script` | A short JavaScript program that calls operations itself (`api.call(name, args, body)`, `api.wait(op)`), sandboxed with a time limit |

Destructive operations need `confirm=true` (or `allowDestructive` for a script).

## Updates need you

An assistant can ask Passify to update itself but can't install the update. The request shows up as **Approve update?** in the panel's sidebar and on the Update page, where you approve or decline it. It expires after an hour. The same applies to anything using the API token. Only a person signed in to the panel can turn on automatic updates or change where releases come from.

## Deploying files from the agent's machine

An agent with a shell (Claude Code, a sandbox) can deploy a folder that isn't in Git, such as a built site, without sending its bytes through the conversation. `deploy` with `upload=true` returns a single-use URL that works for 15 minutes and only for that service, plus the command to use it:

```sh
tar czf - -C dist . | curl -fsS -T - 'https://passify.example.com/api/v1/uploads/up_…'
```

For a new service, `create_service` with `upload=true` needs no Git repository or image. Its answer already includes the upload URL, and the service waits until the folder arrives.

The upload answers with the deploy operation, which the agent follows with `get_operation`. The archive becomes the service's source, so Git pushes stop redeploying it. It is the build context unless `context` names a folder inside it. For a static site whose files are already built, pass `output="."`: the files are published as they are, without a build. The URL carries no API token, so it can't do anything else. The API behind it is `POST /api/v1/services/{id}/upload-url`.

## Local, over stdio

`passify-mcp` is the same server over stdio:

```sh
go build -o passify-mcp ./cmd/passify-mcp
claude mcp add passify --scope user \
  --env PASSIFY_DATA=/path/to/passify/data -- /path/to/passify/passify-mcp
```

It reads `PASSIFY_URL` (default `http://127.0.0.1:7171`) and the token from `PASSIFY_TOKEN`, `PASSIFY_TOKEN_FILE`, or `$PASSIFY_DATA/api-token`. Its actions show up as "Claude via MCP".
