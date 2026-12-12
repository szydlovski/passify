---
title: Workers and cron jobs
description: Background processes, scheduled commands, pre-deploy steps and limits.
---

## Workers

A worker is an app without a domain: a queue consumer, a bot, a scheduler. **New service → Worker**, from a repository (with its own start command) or an image. Workers deploy, restart, log and report metrics like any app.

## Cron jobs

```json
"cron": [
  { "name": "nightly-report", "schedule": "0 3 * * *", "command": "node scripts/report.js" },
  { "name": "cleanup", "schedule": "@every 10m", "command": "./bin/cleanup", "timeout": 300, "paused": false }
]
```

Each run is a one-off container of the deployed image, with the service's variables, volumes and network. Schedules are cron expressions in the server's time zone (start one with `CRON_TZ=Europe/Warsaw` to pick another) or `@hourly`, `@daily`, `@every 10m`. A run that is still going makes the next one skip.

The **Cron jobs** section shows the last runs with their logs and has **Run now**. From the CLI:

```sh
passify jobs acme.production.api
passify jobs run acme.production.api nightly-report
```

A failed run sends the "operation failed" alert.

## Pre-deploy

```json
"preDeploy": "npx prisma migrate deploy"
```

Runs once per deploy in a one-off container of the new image, before it gets traffic. If it fails, the deploy stops and the running version keeps serving.

## Limits

```json
"limits": { "cpus": 0.5, "memory": 512 }
```

Caps an app, database or bucket (memory in MiB), including its pre-deploy and cron runs.
