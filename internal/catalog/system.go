package catalog

// accessRoutes: sign-in and access tokens.
var accessRoutes = []Route{
	{"health", "GET", "/api/v1/health", "Liveness check; needs no token.", false},
	{"auth.session", "GET", "/api/v1/auth/session", "Panel sign-in state (cookie sessions; agents use the bearer token).", false},
	{"auth.provider.get", "GET", "/api/v1/auth/oidc", "Panel sign-in with an OpenID Connect provider: issuer, client ID, allowed groups, redirect URI. Never returns the secret.", false},
	{"auth.provider.set", "PUT", "/api/v1/auth/oidc", "Set up panel sign-in with an OpenID Connect provider. Body {name, issuer, clientId, clientSecret, groups, readOnlyGroups, allowAnyone}; groups get full access, readOnlyGroups read-only (someone in both: full); some group is required unless allowAnyone is true. A blank clientSecret keeps the saved one. Checks the issuer's discovery document.", true},
	{"auth.provider.remove", "DELETE", "/api/v1/auth/oidc", "Turn off panel sign-in with the OpenID Connect provider; password and token keep working.", true},
	{"auth.readonly_token.get", "GET", "/api/v1/auth/viewer-token", "Whether a read-only token exists (it signs in to the panel, CLI or MCP with role viewer: reads with secrets hidden, no changes).", false},
	{"auth.readonly_token.create", "POST", "/api/v1/auth/viewer-token", "Make or replace the read-only token; the answer shows it once. Replacing signs out whoever used the old one.", true},
	{"auth.readonly_token.remove", "DELETE", "/api/v1/auth/viewer-token", "Turn the read-only token off and sign out whoever used it.", true},
	{"deploy_tokens.list", "GET", "/api/v1/deploy-tokens", "Deploy tokens for CI: name, the services each may deploy, when it was last used. Never returns a token.", false},
	{"deploy_tokens.create", "POST", "/api/v1/deploy-tokens", `Make a token that can only deploy the named services and follow those deploys (pass it to CI as PASSIFY_TOKEN). Body {"name","services":["project.environment.name"]}. The answer shows it once.`, false},
	{"deploy_tokens.remove", "DELETE", "/api/v1/deploy-tokens/{id}", "Remove a deploy token; it stops working at once.", true},
	{"auth.sessions.list", "GET", "/api/v1/auth/sessions", "Signed-in panel browsers: who, how, from where, last seen.", false},
	{"auth.sessions.revoke", "DELETE", "/api/v1/auth/sessions/{id}", "Sign one panel browser out.", true},
	{"auth.apps.list", "GET", "/api/v1/auth/apps", "Connected apps (assistants approved over OAuth): name, who approved it, last used; and the MCP address to connect new ones.", false},
	{"auth.apps.disconnect", "DELETE", "/api/v1/auth/apps/{id}", "Disconnect an app: its tokens stop working at once.", true},
	{"auth.sessions.revoke_all", "POST", "/api/v1/auth/sessions/revoke", `Sign out every panel browser. Body {"keepCurrent"?}. Bearer-token agents are not affected.`, true},
}

// systemRoutes: appearance, log history and Passify itself.
var systemRoutes = []Route{
	{"appearance.get", "GET", "/api/v1/appearance", "How this instance looks: its name (shown in the panel, tab, installed app and alert emails), theme (graphite = dark default, paper = light, neon = cyberpunk, ivory = minimal retro light, lagoon = deep teal), accent color, spacing and corner percentages, and its icon. Needs no sign-in.", false},
	{"appearance.set", "PUT", "/api/v1/appearance", `Rename or restyle this instance. Body {"name","theme":"graphite"|"paper"|"neon"|"ivory"|"lagoon","accent":"#rrggbb"|"" (theme default),"density":80-125,"radius":0-150}; the icon is kept.`, false},
	{"appearance.icon.set", "PUT", "/api/v1/appearance/icon", `Set the instance icon. Body {"png": base64 square PNG >= 192 px (512 is best), "kind":"letter"|"image","letter","color":"#rrggbb"} (letter and color for kind letter, so the panel can edit it).`, false},
	{"appearance.icon.clear", "DELETE", "/api/v1/appearance/icon", "Go back to the Passify icon.", false},
	{"system.get", "GET", "/api/v1/system", "Passify itself: version, platform, whether it can update itself, the last update.", false},
	{"logs.get", "GET", "/api/v1/logs", "The log history integration: whether it is set up, which store (victorialogs or loki, run here or elsewhere), and the logs project's services.", false},
	{"logs.setup", "POST", "/api/v1/logs", `Set up (or change) log history: Vector ships every Passify container's output to a store. Body {"store":"victorialogs"|"loki","url":"<your store, empty = Passify runs VictoriaLogs>","retention":"30d","user","password"}. Creates and deploys services in the "logs" project.`, false},
	{"logs.remove", "DELETE", "/api/v1/logs", "Forget the log history integration. The logs project's services keep running until that project is deleted.", true},
	{"system.release", "GET", "/api/v1/system/release", "Whether a newer Passify release is on GitHub, and versions: what every release since the running one changed. Query: fresh=1.", false},
	{"system.changelog", "GET", "/api/v1/system/changelog", "What each version up to the running one changed, newest first. Query: from=1.6.4 keeps the versions after it, to=2.0.0 those up to it.", false},
	{"system.release_repo.set", "PUT", "/api/v1/system/release-repo", `The GitHub repository releases come from. Body {"repo": "owner/name"}; "" = default.`, false},
	{"system.update", "POST", "/api/v1/system/update", `Install a new passifyd and restart. Body {"release":"v1.2.3"} (no body or {} = the latest release; the answer's "to" says which version), {"url","sha256"?} or the binary (application/octet-stream). Running operations block it. A version older than the running one is refused with what stops working, such as protected domains; args {"older":"1"} installs it anyway. Assistants: sum up what changes (system.release, versions), get the person's explicit yes in the conversation for this exact version first, then call with confirm=true; for older=1, tell them first what the refusal named.`, true},
	{"system.autoupdate.get", "GET", "/api/v1/system/auto-update", "Automatic updates: whether they're on, the hour, the last daily check (current, waiting and why, installing, failed) and whether the restore-drill gate would let an update through now.", false},
	{"system.autoupdate.set", "PUT", "/api/v1/system/auto-update", `Turn automatic updates on or off. Body {"enabled","hour":0-23}. Once a day in that hour Passify installs a newer release itself, only if nothing is running, the last restore drill passed and a fresh backup of Passify succeeds first; a version that doesn't start is rolled back.`, true},
}
