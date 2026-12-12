package api

import (
	"net/http"
	"sort"
	"strconv"
	"strings"

	"passify/internal/engine"
	"passify/internal/store"
)

// PublishedPort is one published TCP port, for Settings → Server.
type PublishedPort struct {
	Service   string `json:"service"` // project.environment.name
	ServiceID string `json:"serviceId"`
	Port      int    `json:"port"`
	Target    string `json:"target,omitempty"`
	Public    int    `json:"public"`
	Public6   int    `json:"public6"`
	// External is the IPv4 port as seen from outside (NAT mapping).
	External  int    `json:"external"`
	Deployed  bool   `json:"deployed"`
	Listening bool   `json:"listening"`
	Error     string `json:"error,omitempty"`
	// IPv6, which can fail on its own (a server without IPv6).
	Listening6 bool   `json:"listening6"`
	Error6     string `json:"error6,omitempty"`
	Active     int64  `json:"active"`
}

func (s *Server) getPorts(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	ps := s.eng.PortSettings(ctx)
	addr, _ := s.dns.Address(ctx)
	status := map[string]bool{}
	errs := map[string]string{}
	active := map[string]int64{}
	for _, st := range s.eng.PortStatuses() {
		k := st.Network + "/" + strconv.Itoa(st.Port)
		status[k], errs[k], active[k] = st.Listening, st.Error, st.Active
	}
	all, err := s.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return err
	}
	out := []PublishedPort{}
	for _, o := range all {
		full, err := s.st.Service(ctx, o.ID)
		if err != nil || full.Spec == nil {
			continue
		}
		for _, p := range full.Spec.Ports {
			k4, k6 := "tcp4/"+strconv.Itoa(p.Public), "tcp6/"+strconv.Itoa(p.V6())
			pp := PublishedPort{Service: target(o), ServiceID: o.ID, Port: p.Port, Target: p.Target, Public: p.Public, Public6: p.V6(),
				External: ps.External(p.Public), Deployed: o.DeployedRevision > 0, Listening: status[k4], Listening6: status[k6],
				Error: errs[k4], Error6: errs[k6], Active: active[k4] + active[k6]}
			if strings.Contains(pp.Error6, "address family not supported") {
				pp.Error6 = "this server has no IPv6"
			}
			out = append(out, pp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Public < out[j].Public })
	writeJSON(w, 200, map[string]any{"settings": ps, "address": addr, "ports": out})
	return nil
}

func (s *Server) putPorts(w http.ResponseWriter, r *http.Request) error {
	var ps engine.PortSettings
	if err := readJSON(r, &ps); err != nil {
		return err
	}
	if err := s.eng.SetPortSettings(r.Context(), ps); err != nil {
		return errf(422, "invalid_settings", "", "%v", err)
	}
	return s.getPorts(w, r)
}
