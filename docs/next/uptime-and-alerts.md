# Alerts

New in **Settings → Alerts**:

| Alert | When | On |
|---|---|---|
| Site down, site up | A domain's [uptime check](domains.md#uptime) fails three times in a row; and when it answers again | With the check |
| Server offline, server online | A server hasn't reported, or couldn't be reached, for two minutes, with the services that run there; and when it's back | When you tick it |
| Certificates | Once a day: a certificate that runs out within 14 days (or in the last quarter of a short-lived one), or was never issued, with the reason when it's known | When you tick it |

A problem that lasts is repeated once a day, also across a restart of Passify. Nothing is raised in the first three minutes after a start, when everything looks late.

Passify can't tell you that its own main server is down: use a check from outside for that.

## Discord

In the channel's settings, **Integrations → Webhooks → New Webhook**, copy its URL into **Discord Webhook URL**.

## Telegram

Create a bot with @BotFather and paste its token. Send the bot a message, or add it to a group, and enter that chat's number (a group's starts with `-`), or `@name` for a public channel.

Each channel has a **Test** button. Every channel gets every alert. Read-only users see neither the Discord URL nor the bot's token.

Agents: `PUT /api/v1/system/alerts` takes `discordUrl`, `telegram: {botToken, chat}`, `serverOffline` and `certificates`. Fields you leave out keep their value.
