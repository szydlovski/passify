---
title: HTTP API
description: The API every Passify client uses.
---

Everything the panel, the CLI and the MCP server do goes through this API.

## Authentication

```sh
curl -H "Authorization: Bearer $(cat data/api-token)" https://passify.example.com/api/v1/system
```

Automated clients should also send `X-Passify-Actor: <who>` so the activity feed says who did what. Services can be addressed by id or as `project.environment.name`.

## Examples

```sh
# a project (gets a "production" environment)
POST /api/v1/projects {"name":"acme"}

# an app built from GitHub, deployed right away
POST /api/v1/services
{"project":"acme","name":"api","deploy":true,"spec":{
  "kind":"app",
  "git":{"repo":"owner/repo","branch":"main","watchPaths":["apps/api/**"]},
  "build":{"dockerfile":"apps/api/Dockerfile","target":"api"},
  "env":{"DATABASE_URL":"${{db.url}}"},
  "domains":[{"host":"crm.example.dev","paths":["/api","/auth"],"port":7600}],
  "autoDeploy":true}}

# a database: the password is generated; GET the service for its connection string
POST /api/v1/services
{"project":"acme","name":"db","deploy":true,"spec":{"kind":"database","database":{"engine":"postgres","version":"17-alpine"}}}

# preview a change, then apply and deploy it
POST /api/v1/services/acme.production.api/plan {"spec":{…}}
PUT  /api/v1/services/acme.production.api/spec?deploy=1 {"revision":3,"spec":{…}}
```

## Common endpoints

```
POST /api/v1/services/{id}/deploy | stop | start | restart
GET  /api/v1/services/{id}/deployments
POST /api/v1/services/{id}/rollback   {"deployment":"op_…"} | {"revision":2} | {}
GET  /api/v1/services/{id}/logs?tail=200&follow=1
GET  /api/v1/operations/{op}
GET  /api/v1/operations/{op}/logs
GET  /api/v1/events                     SSE: operation updates and log lines
GET  /api/v1/servers/local/metrics?range=24h
GET  /api/v1/appearance
```

`PUT …/spec` takes the revision you edited; if someone saved in between you get a conflict instead of overwriting their change. Send an `Idempotency-Key` header to make retries safe.

The full list, with every operation by name, is the catalog the CLI and MCP use:

```sh
passify op --list
```

## Errors

Errors always look like this:

```json
{"error":{"code":"busy","message":"…","hint":"…","operationId":"op_…"}}
```

`busy` (409) means another operation is running on that service; `operationId` is the one to wait for.
