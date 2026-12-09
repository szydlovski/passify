package dns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// A Cloudflare Tunnel lets the internet reach this server without opening
// ports: cloudflared (run by Passify next to Caddy) keeps an outbound
// connection to Cloudflare, and every domain in the tunnel's account gets a
// proxied CNAME to it instead of A records. Cloudflare serves HTTPS.

type Tunnel struct {
	ConnectionID string    `json:"connectionId"`
	AccountID    string    `json:"accountId"`
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Token        string    `json:"token"` // cloudflared's credential
	Origin       string    `json:"origin"`
	CreatedAt    time.Time `json:"createdAt"`
}

// CNAME is the target every tunnelled name points at.
func (t *Tunnel) CNAME() string { return t.ID + ".cfargotunnel.com" }

type TunnelConn struct {
	Colo     string    `json:"colo"`
	OriginIP string    `json:"originIp,omitempty"`
	OpenedAt time.Time `json:"openedAt"`
}

// TunnelView is the tunnel without its token, for the API.
type TunnelView struct {
	Enabled     bool         `json:"enabled"`
	ID          string       `json:"id,omitempty"`
	Name        string       `json:"name,omitempty"`
	Connection  string       `json:"connection,omitempty"` // DNS connection name
	ConnID      string       `json:"connectionId,omitempty"`
	CNAME       string       `json:"cname,omitempty"`
	Origin      string       `json:"origin,omitempty"`
	Status      string       `json:"status,omitempty"` // healthy, degraded, down, inactive
	Connections []TunnelConn `json:"connections"`
	Hosts       []string     `json:"hosts"`
	CreatedAt   time.Time    `json:"createdAt,omitzero"`
	Error       string       `json:"error,omitempty"`
}

func (m *Manager) tunnel(ctx context.Context) (*Tunnel, error) {
	var t Tunnel
	if err := m.getJSON(ctx, keyTunnel, &t); err != nil {
		return nil, err
	}
	if t.ID == "" {
		return nil, nil
	}
	return &t, nil
}

// TunnelToken is what the cloudflared container needs, or "" when off.
func (m *Manager) TunnelToken(ctx context.Context) (string, error) {
	t, err := m.tunnel(ctx)
	if err != nil || t == nil {
		return "", err
	}
	return t.Token, nil
}

// ThroughTunnel reports whether host is served through the tunnel, so the
// proxy leaves HTTPS to Cloudflare.
func (m *Manager) ThroughTunnel(ctx context.Context, host string) bool {
	t, err := m.tunnel(ctx)
	if err != nil || t == nil {
		return false
	}
	cs, err := m.connections(ctx)
	if err != nil {
		return false
	}
	host = strings.ToLower(host)
	ref, ok := m.zoneFor(cs, host)
	if !ok {
		// Just started: use the zones saved last time, then ask Cloudflare.
		m.loadZones(ctx)
		if ref, ok = m.zoneFor(cs, host); !ok {
			m.refreshZones(ctx, cs, false)
			ref, ok = m.zoneFor(cs, host)
		}
	}
	return ok && ref.conn.ID == t.ConnectionID
}

func (m *Manager) cloudflareConn(ctx context.Context, id string) (Connection, *cloudflare, error) {
	cs, err := m.connections(ctx)
	if err != nil {
		return Connection{}, nil, err
	}
	for _, c := range cs {
		if c.ID == id {
			if c.Provider != "cloudflare" {
				return c, nil, fmt.Errorf("%s is not a Cloudflare connection", c.Name)
			}
			return c, newCloudflare(c.Token, m.cfBase), nil
		}
	}
	return Connection{}, nil, fmt.Errorf("no DNS connection %s", id)
}

// EnableTunnel creates a tunnel in the connection's Cloudflare account and
// points its traffic at origin (Caddy). Domains in that account move to it
// on the next DNS sync.
func (m *Manager) EnableTunnel(ctx context.Context, connectionID, name, origin string) (TunnelView, error) {
	if t, err := m.tunnel(ctx); err != nil {
		return TunnelView{}, err
	} else if t != nil {
		return TunnelView{}, errors.New("a tunnel is already set up; turn it off first")
	}
	c, cf, err := m.cloudflareConn(ctx, connectionID)
	if err != nil {
		return TunnelView{}, err
	}
	zs, err := cf.Zones(ctx)
	if err != nil {
		return TunnelView{}, err
	}
	account := ""
	for _, z := range zs {
		if z.AccountID != "" {
			account = z.AccountID
			break
		}
	}
	if account == "" {
		return TunnelView{}, errors.New("couldn't tell which Cloudflare account the zones belong to")
	}
	env, err := cf.do(ctx, "POST", "/accounts/"+account+"/cfd_tunnel", map[string]any{"name": name, "config_src": "cloudflare"})
	if err != nil {
		return TunnelView{}, tunnelPermHint(err)
	}
	var created struct{ ID, Name string }
	if err := json.Unmarshal(env.Result, &created); err != nil {
		return TunnelView{}, err
	}
	t := &Tunnel{ConnectionID: c.ID, AccountID: account, ID: created.ID, Name: created.Name, Origin: origin, CreatedAt: time.Now().UTC()}
	cleanup := func() {
		_, _ = cf.do(context.WithoutCancel(ctx), "DELETE", "/accounts/"+account+"/cfd_tunnel/"+t.ID, nil)
	}
	env, err = cf.do(ctx, "GET", "/accounts/"+account+"/cfd_tunnel/"+t.ID+"/token", nil)
	if err != nil {
		cleanup()
		return TunnelView{}, err
	}
	if err := json.Unmarshal(env.Result, &t.Token); err != nil || t.Token == "" {
		cleanup()
		return TunnelView{}, errors.New("Cloudflare returned no tunnel token")
	}
	cfg := map[string]any{"config": map[string]any{"ingress": []any{map[string]any{"service": origin}}}}
	if _, err := cf.do(ctx, "PUT", "/accounts/"+account+"/cfd_tunnel/"+t.ID+"/configurations", cfg); err != nil {
		cleanup()
		return TunnelView{}, err
	}
	if err := m.putJSON(ctx, keyTunnel, t); err != nil {
		cleanup()
		return TunnelView{}, err
	}
	m.forget()
	return m.TunnelStatus(ctx), nil
}

// DisableTunnel deletes the tunnel in Cloudflare. Call it after the
// cloudflared container is gone; domains go back to A records on the next
// sync (which needs this server's public IP).
func (m *Manager) DisableTunnel(ctx context.Context) error {
	t, err := m.tunnel(ctx)
	if err != nil || t == nil {
		return err
	}
	if _, cf, err := m.cloudflareConn(ctx, t.ConnectionID); err == nil {
		base := "/accounts/" + t.AccountID + "/cfd_tunnel/" + t.ID
		_, _ = cf.do(ctx, "DELETE", base+"/connections", nil)
		if _, err := cf.do(ctx, "DELETE", base, nil); err != nil && !strings.Contains(err.Error(), "not found") {
			return err
		}
	}
	if err := m.putJSON(ctx, keyTunnel, Tunnel{}); err != nil {
		return err
	}
	m.forget()
	return nil
}

// TunnelStatus asks Cloudflare how the tunnel is doing.
func (m *Manager) TunnelStatus(ctx context.Context) TunnelView {
	v := TunnelView{Connections: []TunnelConn{}, Hosts: []string{}}
	t, err := m.tunnel(ctx)
	if err != nil {
		v.Error = err.Error()
		return v
	}
	if t == nil {
		return v
	}
	v.Enabled, v.ID, v.Name, v.ConnID, v.CNAME, v.Origin, v.CreatedAt = true, t.ID, t.Name, t.ConnectionID, t.CNAME(), t.Origin, t.CreatedAt
	c, cf, err := m.cloudflareConn(ctx, t.ConnectionID)
	if err != nil {
		v.Error = err.Error()
		return v
	}
	v.Connection = c.Name
	for _, h := range m.Status() {
		if h.Tunnel {
			v.Hosts = append(v.Hosts, h.Host)
		}
	}
	env, err := cf.do(ctx, "GET", "/accounts/"+t.AccountID+"/cfd_tunnel/"+t.ID, nil)
	if err != nil {
		v.Error = err.Error()
		return v
	}
	var info struct {
		Status      string `json:"status"`
		Connections []struct {
			ColoName string    `json:"colo_name"`
			OriginIP string    `json:"origin_ip"`
			OpenedAt time.Time `json:"opened_at"`
		} `json:"connections"`
	}
	if err := json.Unmarshal(env.Result, &info); err == nil {
		v.Status = info.Status
		for _, c := range info.Connections {
			v.Connections = append(v.Connections, TunnelConn{Colo: c.ColoName, OriginIP: c.OriginIP, OpenedAt: c.OpenedAt})
		}
	}
	return v
}

func tunnelPermHint(err error) error {
	s := err.Error()
	if strings.Contains(s, "Authentication") || strings.Contains(s, "permission") || strings.Contains(s, "(10000)") || strings.Contains(s, "Unauthorized") {
		return fmt.Errorf("%w. The token needs Account · Cloudflare Tunnel · Edit: create a new token with it and add the connection again", err)
	}
	return err
}

// reconcileTunnelHost makes host a proxied CNAME to the tunnel and removes
// A/AAAA records Passify made for it.
func reconcileTunnelHost(ctx context.Context, p provider, zoneID, host string, w Want, target, tag string, takeover bool) ([]string, string, error) {
	recs, err := p.RecordsNamed(ctx, zoneID, host)
	if err != nil {
		return nil, "", err
	}
	comment := tag + " " + w.ServiceID + " · managed by Passify (tunnel)"
	mine := func(r Record) bool { return strings.Contains(r.Comment, tag) }
	var msgs []string
	state := "ok"
	var own *Record
	for _, r := range recs {
		switch {
		case mine(r) && r.Type == "CNAME" && own == nil:
			rr := r
			own = &rr
		case mine(r):
			if err := p.Delete(ctx, zoneID, r.ID); err != nil {
				return nil, "", err
			}
			msgs = append(msgs, fmt.Sprintf("removed %s %s", r.Type, host))
			state = "updated"
		case r.Type == "A" || r.Type == "AAAA" || r.Type == "CNAME":
			if !takeover {
				return []string{fmt.Sprintf("a %s record → %s already exists and wasn't made by Passify", r.Type, r.Content)}, "conflict", nil
			}
			if err := p.Delete(ctx, zoneID, r.ID); err != nil {
				return nil, "", err
			}
			msgs = append(msgs, fmt.Sprintf("replaced %s %s → %s", r.Type, host, r.Content))
			state = "updated"
		}
	}
	if own == nil {
		if err := p.Create(ctx, zoneID, Record{Type: "CNAME", Name: host, Content: target, Proxied: true, Comment: comment}); err != nil {
			return nil, "", err
		}
		return append(msgs, fmt.Sprintf("created CNAME %s → tunnel", host)), "created", nil
	}
	if own.Content != target || !own.Proxied {
		own.Content, own.Proxied, own.Comment = target, true, comment
		if err := p.Update(ctx, zoneID, *own); err != nil {
			return nil, "", err
		}
		msgs = append(msgs, fmt.Sprintf("updated CNAME %s → tunnel", host))
		if state == "ok" {
			state = "updated"
		}
	}
	return msgs, state, nil
}
