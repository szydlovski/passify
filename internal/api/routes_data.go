package api

// dataRoutes: databases, volumes, servers and image registries.
func (s *Server) dataRoutes(h handle) {
	h("GET /api/v1/services/{id}/volumes", s.serviceVolumes)
	h("GET /api/v1/registries", s.listRegistries)
	h("PUT /api/v1/registries/{host}", s.putRegistry)
	h("DELETE /api/v1/registries/{host}", s.deleteRegistry)
	h("GET /api/v1/servers", s.servers)
	h("GET /api/v1/servers/{id}/metrics", s.serverMetrics)
	h("POST /api/v1/servers", s.addServer)
	h("DELETE /api/v1/servers/{id}", s.removeServer)
	h("PATCH /api/v1/servers/{id}", s.renameServer)
	h("PUT /api/v1/servers/{id}/mesh", s.setServerMesh)
	h("GET /api/v1/system/shared-postgres", s.getSharedPostgres)
	h("POST /api/v1/system/prune", s.pruneImages)
	h("GET /api/v1/services/{id}/databases", s.listComposeDatabases)
	h("PUT /api/v1/services/{id}/databases/{name}", s.adoptComposeDatabase)
}
