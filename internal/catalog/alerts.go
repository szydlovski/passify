package catalog

// alertsRoutes: notifications.
var alertsRoutes = []Route{
	{"alerts.get", "GET", "/api/v1/system/alerts", "Where notifications go (devices subscribed in the panel with Web Push, email via SMTP or Resend, Discord, Telegram, a webhook; secrets never shown), what raises one (failed operations, low disk, a server offline, certificates), and the latest sent with per-destination results.", false},
	{"alerts.set", "PUT", "/api/v1/system/alerts", `Set notification settings. Body {"email":{"provider":"smtp"|"resend","from","to":[...],"smtp":{host,port,username,password,security:"starttls"|"tls"|"none"},"resendApiKey"}|null,"webhookUrl","failedOperations","diskFreePercent","cpuPercent","memoryPercent","restarts","discordUrl","telegram":{"botToken","chat"}|null,"serverOffline","certificates"}; blank secrets keep the saved ones; anything left out keeps its value; email or telegram null, or an empty address, turns that one off. serverOffline and certificates are off by default. A domain's uptime check (spec domains[].uptime) alerts whenever it is on.`, false},
	{"alerts.test", "POST", "/api/v1/system/alerts/test", `Send a test notification to every destination, or only {"channel":"push"|"email"|"webhook"|"discord"|"telegram"} or {"device":id}. Returns each destination's result.`, false},
	{"alerts.devices.add", "POST", "/api/v1/system/alerts/devices", `Subscribe a browser to push notifications. Body: its PushSubscription JSON {"endpoint","keys":{"p256dh","auth"}} plus "label"?. The panel does this; agents rarely need to.`, false},
	{"services.uptime", "GET", "/api/v1/services/{id}/uptime", "Uptime of a service's checked domains (domains[].uptime in its spec: asked every minute through the proxy). Query range=24h|7d|30d. Per domain: state (up, down, unknown), percent of good checks, average answer time, a bar per interval, and the times it was down with why.", false},
	{"alerts.devices.remove", "DELETE", "/api/v1/system/alerts/devices/{id}", "Stop sending notifications to a device.", false},
}
