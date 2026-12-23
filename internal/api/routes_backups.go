package api

// backupsRoutes: backups, restore drills and storage locations.
func (s *Server) backupsRoutes(h handle) {
	h("GET /api/v1/backups", s.getBackups)
	h("PUT /api/v1/backups/system", s.putSystemBackups)
	h("PUT /api/v1/backups/apps", s.putAppBackups)
	h("PUT /api/v1/backups/apps/services/{id}", s.putBackupPolicy)
	h("GET /api/v1/storage", s.listStorage)
	h("POST /api/v1/storage", s.saveStorage)
	h("POST /api/v1/storage/test", s.testStorage)
	h("POST /api/v1/storage/hostkey", s.scanHostKey)
	h("PUT /api/v1/storage/{id}", s.saveStorage)
	h("DELETE /api/v1/storage/{id}", s.deleteStorage)
	h("GET /api/v1/backups/apps/services/{id}/sqlite", s.listSQLite)
	h("POST /api/v1/backups/run", s.runBackup)
	h("POST /api/v1/backups/copies/retry", s.retryCopies)
	h("GET /api/v1/backups/{kind}/runs", s.listRuns)
	h("GET /api/v1/backups/key", s.backupKey)
	h("GET /api/v1/backups/{kind}/runs/{run}/files/{file}", s.downloadBackup)
	h("POST /api/v1/backups/restore", s.restoreBackup)
	h("GET /api/v1/backups/drills", s.getDrills)
	h("PUT /api/v1/backups/drills", s.putDrills)
	h("POST /api/v1/backups/drills/run", s.runDrill)
}
