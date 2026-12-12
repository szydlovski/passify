---
title: Alerts and notifications
description: Web Push to your phone, email and webhooks for failed deploys, restarts, full disks and more.
---

## What alerts

- Failed deploys, rollbacks, and containers that keep restarting
- Failed backups, failed cron runs and failed [restore drills](/docs/restore-drills/)
- Less than 10% free disk on the data or Docker disk
- The 5-minute CPU or memory average reaching a threshold (90% by default)

Rules and thresholds are in **Settings → Alerts**.

## Where they go

**Web Push.** The panel is a PWA. In each browser where you press **Turn on notifications**, alerts arrive as push notifications, encrypted for that browser and signed with the server's own VAPID key. No account with a notification service is needed. On iPhone, add Passify to the Home Screen first. Push needs the panel on HTTPS (its domain) or `localhost` (the SSH tunnel).

**Email**, through an SMTP server or Resend. With [several instances](/docs/appearance/), the subject starts with the instance's name.

**Webhook**, a JSON `POST` to a URL of yours.

**Send a test notification** sends one to every device, email and webhook and shows how each went, so you can check your phone from your computer.
