# Uptime, offline servers and more places to send alerts

**New**
- **Check Uptime Every Minute** on a domain: an alert after three failures with the reason, another when it's back with how long it lasted, and 30 days of history on the service's Observe tab. Also `passify uptime`.
- Alerts when a server goes offline, naming the services on it, and when it's back. Also when it still reports but can't be reached for two minutes.
- A daily look at certificates: missing, or about to run out.
- Discord and Telegram, next to email, push and the webhook, each with its own test button.

**Changed**
- **Settings → Alerts** has a test button for the webhook too.
- `PUT /api/v1/system/alerts` (also through the CLI and MCP) changes only what you send. Before, leaving out email, the webhook, failed operations or disk space reset them. To turn one off, send `null`, an empty address, `false` or 0.

**To do by hand:** the alerts for servers and certificates are off. Tick them in **Settings → Alerts**.

**Decisions**
- A lasting problem is repeated once a day.
- Uptime checks ask this server's own proxy, so DNS and outside networks aren't covered.
- Nothing is raised in the first three minutes after Passify starts.

**Not tested**
- Discord and Telegram were tried against stand-ins, not the real services.
