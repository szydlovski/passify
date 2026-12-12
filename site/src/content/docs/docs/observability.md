---
title: Metrics, traffic and logs
description: Server and service metrics, privacy-friendly traffic analytics, and optional log history.
---

## Metrics

passifyd samples the server every 15 seconds: CPU, load, memory, disk use of the data and Docker directories, disk and network throughput, and CPU and memory per service. Samples are kept a day, then as 5-minute averages for 30 days, in Passify's own database (so they're in its backup).

The **Server** page charts them over 1 hour to 30 days and lists the services using the most. Each service's **Overview** and **Observe** tabs chart its own.

```
GET /api/v1/servers/local/metrics?range=24h
```

Host numbers come from `/proc`, so metrics are collected on Linux.

## Traffic analytics

Every request the proxy serves is counted per service from Caddy's access log:

- Requests by status class and server-error rate
- Bandwidth
- Latency p50, p95 and p99
- Unique visitors
- Top paths (ids grouped as `:id`) and referring sites

The service's and the project's **Observe** tabs chart it over 1 hour to 30 days, and `passify traffic acme.production.web` prints it.

**Nothing leaves the server and no addresses are stored.** Visitors are a HyperLogLog sketch per day over a hash salted with a random value that's thrown away after two days. Bots and scripts are counted but kept out of visitors. Caddy's own HTTP → HTTPS redirects aren't counted.

Minutes are kept 48 hours; hours (with paths) and days 90 days. **Settings → Network** turns it off.

## Logs

The **Logs** tab streams recent output from Docker (`json-file`, 10 MB × 3 per container).

### Log history

For history across restarts and deploys, **Settings → Integrations → Log history** deploys [Vector](https://vector.dev) and [VictoriaLogs](https://docs.victoriametrics.com/victorialogs/) with one click, as services of a `logs` project. Or deploy Vector alone and ship to your own VictoriaLogs or Loki. Vector reads the Docker logs of every Passify container, and each service's Logs tab gets a **History** view that searches them. Passify itself stores no logs.
