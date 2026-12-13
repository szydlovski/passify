---
title: Variables
description: Service variables, shared variables per environment, references, required inputs, and moving values without revealing them.
---

## Service variables

Each service has its own variables (`env` in its spec). They're sealed at rest with AES-GCM and passed to the container at deploy time. Changing a variable needs a redeploy; the panel tells you which services are waiting for one.

## Shared variables

A project has **shared variables per environment**: one grid with a row per name and a column per environment, showing whether each is set (and a short fingerprint so you can compare values) without showing the value. Use them for what several services need, such as an OIDC issuer or a Stripe key.

Services use shared variables through references:

```
STRIPE_KEY = ${{env.STRIPE_KEY}}
```

## References

References point at a value instead of copying it. They're resolved when a deploy starts, so a change reaches every service on its next deploy.

| Reference | Value |
|---|---|
| `${{env.NAME}}` | A shared variable of this environment |
| `${{db.host}}` | Another service's name on the private network |
| `${{db.url}}` | A database's admin connection URL. Also `.DATABASE_URL`, `.REDIS_URL`, `.MYSQL_URL`, `.MONGO_URL` |
| `${{db.user}}` `.password` `.name` `.port` | Its parts |
| `${{db.crm.url}}` | One of its [extra databases](/docs/services/databases/#more-databases-on-one-server), with the same fields |
| `${{web.url}}` | A web service's public address: its first domain and path, or its platform address |
| `${{files.endpoint}}` | A [bucket](/docs/services/buckets/)'s S3 endpoint; also `.bucket`, `.accessKeyId`, `.secretAccessKey`, `.region`, `.publicEndpoint`, `.publicUrl` |

Previews add `${{preview.url}}`, `${{preview.host}}`, `${{preview.number}}` and `${{preview.branch}}`.

A reference that doesn't resolve is shown on the service with the reason, and the deploy stops before anything changes.

## Required inputs

Mark a shared variable as a **required input** with a description ("Stripe dashboard → Developers → API keys"). Until it has a value in an environment, services that reference it **won't deploy** there, and the panel says what's missing. Stack files and templates declare inputs the same way, and `.env.example` files in a repository are offered as inputs too.

## Generated secrets

Secrets nobody has to know, such as session keys and signing salts, can be made by Passify, so no one copies them around. In a variable's sheet, pick a format and length and press **Generate**; from the CLI, `passify vars generate acme production SESSION_KEY IMGPROXY_KEY=hex:64`; through MCP, the `variables` tool's `generate`, or `generate` on `create_service` and `update_spec`, which also points the service's variables at them. Formats: `token` (default: letters, digits, `-` and `_`), `hex` (for tools such as imgproxy that want hex keys), `base64` and `alphanumeric`. Key pairs too: `ed25519` (PEM, or `ed25519:base64` for the raw seed and public key), `p256` and `rsa` (`rsa:3072`, `rsa:4096`) fill `NAME` with the private key and `NAME_PUBLIC` with the public key. A name that already has a value keeps it.

## Copy, move, promote, link

Values move around without leaving the server:

- **Copy** or **move** variables between services or environments.
- **Promote** a service variable into the environment's shared variables, leaving a reference behind.
- **Link** a shared variable into a service as a reference.
- Copy names only, as required inputs, to fill in a new environment yourself.

The panel, the CLI (`passify vars`) and assistants through MCP can all do this without ever seeing a value.
