package catalog

// alertsRoutes: notifications.
var alertsRoutes = []Route{
	{"alerts.get", "GET", "/api/v1/system/alerts", "Where notifications go (devices subscribed in the panel with Web Push, email via SMTP or Resend, a webhook; secrets never shown), what raises one (failed operations, low disk), and the latest sent with per-destination results.", false},
	{"alerts.set", "PUT", "/api/v1/system/alerts", `Set notification settings. Body {"email":{"provider":"smtp"|"resend","from","to":[...],"smtp":{host,port,username,password,security:"starttls"|"tls"|"none"},"resendApiKey"}|null,"webhookUrl","failedOperations","diskFreePercent","cpuPercent","memoryPercent","restarts"}; blank secrets keep the saved ones; rules left out keep their values.`, false},
	{"alerts.test", "POST", "/api/v1/system/alerts/test", `Send a test notification to every destination, or only {"channel":"push"|"email"|"webhook"} or {"device":id}. Returns each destination's result.`, false},
	{"alerts.devices.add", "POST", "/api/v1/system/alerts/devices", `Subscribe a browser to push notifications. Body: its PushSubscription JSON {"endpoint","keys":{"p256dh","auth"}} plus "label"?. The panel does this; agents rarely need to.`, false},
	{"alerts.devices.remove", "DELETE", "/api/v1/system/alerts/devices/{id}", "Stop sending notifications to a device.", false},
}
