---
title: Alerts and notifications
description: Web Push to your phone, email, Discord, Telegram and webhooks for failed deploys, restarts, full disks and more.
---

## What alerts

- Failed deploys, rollbacks, and containers that keep restarting
- Failed backups, failed cron runs and failed [restore drills](/docs/restore-drills/)
- Less than 10% free disk on the data or Docker disk
- The 5-minute CPU or memory average reaching a threshold (90% by default)

Rules and thresholds are in **Settings → Alerts**. These have a switch of their own:

| Alert | When | On |
|---|---|---|
| Site down, site up | A domain's [uptime check](/docs/domain-options/#uptime) fails three times in a row; and when it answers again | With the check |
| Server offline, server online | A server hasn't reported, or couldn't be reached, for two minutes, with the services that run there; and when it's back | When you tick it |
| Certificates | Once a day: a certificate that runs out within 14 days (or in the last quarter of a short-lived one), or was never issued, with the reason when it's known | When you tick it |

A problem that lasts is repeated once a day, also across a restart of Passify. Nothing is raised in the first three minutes after a start, when everything looks late.

Passify can't tell you that its own main server is down: use a check from outside for that.

## Where they go

**Web Push.** The panel is a PWA. In each browser where you press **Turn on notifications**, alerts arrive as push notifications, encrypted for that browser and signed with the server's own VAPID key. No account with a notification service is needed. On iPhone, add Passify to the Home Screen first. Push needs the panel on HTTPS (its domain) or `localhost` (the SSH tunnel).

**Email**, through an SMTP server or Resend. With [several instances](/docs/appearance/), the subject starts with the instance's name.

**Discord.** In the channel's settings, **Integrations → Webhooks → New Webhook**, copy its URL into **Discord Webhook URL**.

**Telegram.** Create a bot with @BotFather and paste its token. Send the bot a message, or add it to a group, and enter that chat's number (a group's starts with `-`), or `@name` for a public channel.

**Webhook**, a JSON `POST` to a URL of yours.

**Send a test notification** sends one to every device, email and webhook and shows how each went, so you can check your phone from your computer.

Each channel has a **Test** button. Every channel gets every alert. Read-only users see neither the Discord URL nor the bot's token.

Agents: `PUT /api/v1/system/alerts` takes `discordUrl`, `telegram: {botToken, chat}`, `serverOffline` and `certificates`. Fields you leave out keep their value; `null` turns off `email` or `telegram`, and an empty address turns off the webhook or Discord.
