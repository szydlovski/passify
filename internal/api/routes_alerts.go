package api

// alertsRoutes: notifications.
func (s *Server) alertsRoutes(h handle) {
	h("GET /api/v1/system/alerts", s.getAlerts)
	h("PUT /api/v1/system/alerts", s.putAlerts)
	h("POST /api/v1/system/alerts/test", s.testAlert)
	h("POST /api/v1/system/alerts/devices", s.subscribePush)
	h("DELETE /api/v1/system/alerts/devices/{id}", s.unsubscribePush)
	h("GET /api/v1/services/{id}/uptime", s.serviceUptime)
}
