package catalog

// backupsRoutes: backups, restore drills and storage locations.
var backupsRoutes = []Route{
	{"backups.get", "GET", "/api/v1/backups", "Both backup systems: Passify's own (system: schedule, destination, runs) and client apps (apps: destination, which services have something to back up and their policies, runs). S3 secrets are never shown.", false},
	{"backups.system.set", "PUT", "/api/v1/backups/system", `Backups of Passify itself (its data directory; always kept on this server too). Body {"enabled","hour","keepLocal","keepDays","storage":"<location id>"|""}.`, false},
	{"backups.apps.set", "PUT", "/api/v1/backups/apps", `Where client app backups go. Body {"local","keepLocal","keepDays","storage":"<location id>"|""}; at least one of local or storage.`, false},
	{"backups.policy.set", "PUT", "/api/v1/backups/apps/services/{id}", `What of one service is backed up, and when. Body {"enabled","hour","databases":[...],"volumes":[...],"sqlite":["<volume>/<path>"]}; sqlite copies just a SQLite file of a volume, consistently while the app runs (backups.sqlite.list finds them); naming nothing removes the policy. Nothing of an app is backed up without one.`, false},
	{"backups.sqlite.list", "GET", "/api/v1/backups/apps/services/{id}/sqlite", "SQLite databases found in a service's volumes, as a backup policy names them (<volume>/<path>), with their sizes.", false},
	{"storage.list", "GET", "/api/v1/storage", "Storage locations (S3 buckets) that backups can use, with which backup systems use each. Secrets are never returned.", false},
	{"storage.create", "POST", "/api/v1/storage", `Add a storage location; it is checked by uploading, listing and deleting a small file first. Body {"name","endpoint","region","bucket","prefix","accessKeyId","secretAccessKey"}.`, false},
	{"storage.update", "PUT", "/api/v1/storage/{id}", `Change a storage location (checked first). Same body as storage.create; a blank secretAccessKey keeps the saved one.`, false},
	{"storage.test", "POST", "/api/v1/storage/test", `Check S3 settings without saving them. Body as storage.create, plus "id" to use that location's saved secret when secretAccessKey is blank.`, false},
	{"storage.delete", "DELETE", "/api/v1/storage/{id}", "Remove a storage location that no backup system uses. Files already in the bucket stay.", true},
	{"backups.run", "POST", "/api/v1/backups/run", `Start a backup now. Body {"kind":"system"} or {"kind":"apps","services":[ids]?} (no services: every enabled policy). Poll GET /api/v1/backups for the result.`, false},
	{"backups.key", "GET", "/api/v1/backups/key", "The key backups are encrypted with; needed to restore them on another server. Agents get it redacted.", false},
	{"backups.download", "GET", "/api/v1/backups/{kind}/runs/{run}/files/{file}", "Download one encrypted backup file still on the server.", false},
	{"backups.restore", "POST", "/api/v1/backups/restore", `DESTRUCTIVE unless newDatabase: restore a file from an app backup into a service. Body {"run","file","service"} plus {"database","newDatabase"?} for a pg-… dump or {"volume"} for a vol-… archive (service must be stopped). newDatabase=true creates the database first (a trial restore). Returns an operation.`, true},
	{"backups.drills.get", "GET", "/api/v1/backups/drills", "Restore drills: when they run (weekly by default), the history with each restored file's result (tables and rows, files, secrets opened) and whether automatic updates may go ahead (gate: the last drill passed within 8 days).", false},
	{"backups.drills.set", "PUT", "/api/v1/backups/drills", `When restore drills run. Body {"enabled","weekday":0-6 (0 = Sunday),"hour":0-23}.`, false},
	{"backups.drills.run", "POST", "/api/v1/backups/drills/run", "Start a restore drill now: the newest copy of every backed-up file is read (from S3 when it went offsite), decrypted and restored into throwaway containers with no network, then removed. Poll backups.drills.get for the result.", false},
}
