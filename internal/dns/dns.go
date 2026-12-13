// Package dns keeps DNS records for routed domains pointing at this server,
// through connected DNS providers (Cloudflare for now; several connections
// allowed, each with its own token).
//
// Passify only ever changes records it created: each one carries a comment
// with this installation's tag. A record someone else made for the same
// name is reported as a conflict and left alone until the owner asks
// Passify to take it over. So a development Passify can share a zone with
// production records without touching them.
package dns

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"passify/internal/secret"
	"passify/internal/store"
)

const (
	keyConnections = "dns.connections"
	keyAddress     = "dns.address"
	keyInstance    = "dns.instance"
	keyTakeover    = "dns.takeover"
	keyZoneCache   = "dns.zoneCache"
	keyTunnel      = "dns.tunnel"
)

type Zone struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	AccountID string `json:"accountId,omitempty"`
}

type Record struct {
	ID      string `json:"id,omitempty"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Proxied bool   `json:"proxied"`
	Comment string `json:"comment,omitempty"`
}

type Connection struct {
	ID        string    `json:"id"`
	Provider  string    `json:"provider"`
	Name      string    `json:"name"`
	Token     string    `json:"token"`
	CreatedAt time.Time `json:"createdAt"`
}

// ConnectionView is a connection without its token, for the API.
type ConnectionView struct {
	ID        string    `json:"id"`
	Provider  string    `json:"provider"`
	Name      string    `json:"name"`
	Zones     []string  `json:"zones"`
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// Address is where records point: this server's public IPs.
type Address struct {
	IPv4 string `json:"ipv4"`
	IPv6 string `json:"ipv6"`
}

// Want is one domain that should resolve to this server.
type Want struct {
	Host      string
	ServiceID string
	Proxied   bool
	// Wildcard marks the platform domain's *.<domain> record. It goes
	// through the tunnel like any host when the tunnel serves the zone.
	Wildcard bool
	// Generated are the hosts the wildcard should answer for; one that
	// already has its own record elsewhere is reported as shadowed.
	Generated []string
}

type HostStatus struct {
	Host       string `json:"host"`
	ServiceID  string `json:"serviceId"`
	Zone       string `json:"zone,omitempty"`
	Connection string `json:"connection,omitempty"`
	// State: ok, created, updated, conflict, no_zone, local, no_address,
	// other_account (the tunnel can't serve the zone), error.
	State   string `json:"state"`
	Message string `json:"message"`
	Proxied bool   `json:"proxied"`
	Tunnel  bool   `json:"tunnel,omitempty"` // reached through the Cloudflare Tunnel
	// Shadowed (wildcard only): generated hosts that a record Passify
	// didn't make already answers, so the wildcard never reaches them.
	Shadowed  []string  `json:"shadowed,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
}

// Change is something Sync did, for deploy logs.
type Change struct {
	Host      string
	ServiceID string
	Message   string
	// Warning marks something that needs the owner (a conflict), not a
	// change Passify made.
	Warning bool
}

type provider interface {
	Zones(ctx context.Context) ([]Zone, error)
	RecordsNamed(ctx context.Context, zoneID, name string) ([]Record, error)
	RecordsTagged(ctx context.Context, zoneID, tag string) ([]Record, error)
	Create(ctx context.Context, zoneID string, r Record) error
	Update(ctx context.Context, zoneID string, r Record) error
	Delete(ctx context.Context, zoneID, recordID string) error
}

type Manager struct {
	st  *store.Store
	log *slog.Logger

	// cfBase overrides the Cloudflare API URL (tests).
	cfBase string

	syncMu sync.Mutex // one Sync at a time

	mu       sync.Mutex
	zones    map[string][]Zone // connection id → zones
	zoneErr  map[string]string
	zonesAt  time.Time
	status   map[string]HostStatus
	lastKey  string
	lastFull time.Time
}

func New(st *store.Store, log *slog.Logger) *Manager {
	return &Manager{st: st, log: log, zones: map[string][]Zone{}, zoneErr: map[string]string{}, status: map[string]HostStatus{}}
}

// ---- settings ----

func (m *Manager) getJSON(ctx context.Context, key string, v any) error {
	raw, err := m.st.Setting(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

func (m *Manager) putJSON(ctx context.Context, key string, v any) error {
	raw, _ := json.Marshal(v)
	return m.st.SetSetting(ctx, key, raw)
}

func (m *Manager) connections(ctx context.Context) ([]Connection, error) {
	var cs []Connection
	err := m.getJSON(ctx, keyConnections, &cs)
	return cs, err
}

// Tag marks records made by this Passify installation.
func (m *Manager) Tag(ctx context.Context) (string, error) {
	var id string
	if err := m.getJSON(ctx, keyInstance, &id); err != nil {
		return "", err
	}
	if id == "" {
		id = strings.ToLower(secret.Token(8))
		if err := m.putJSON(ctx, keyInstance, id); err != nil {
			return "", err
		}
	}
	return "passify:" + id, nil
}

func (m *Manager) Address(ctx context.Context) (Address, error) {
	var a Address
	err := m.getJSON(ctx, keyAddress, &a)
	return a, err
}

func (m *Manager) SetAddress(ctx context.Context, a Address) error {
	a.IPv4, a.IPv6 = strings.TrimSpace(a.IPv4), strings.TrimSpace(a.IPv6)
	if a.IPv4 != "" {
		if ip := net.ParseIP(a.IPv4); ip == nil || ip.To4() == nil {
			return fmt.Errorf("%q is not an IPv4 address", a.IPv4)
		}
	}
	if a.IPv6 != "" {
		if ip := net.ParseIP(a.IPv6); ip == nil || ip.To4() != nil {
			return fmt.Errorf("%q is not an IPv6 address", a.IPv6)
		}
	}
	m.forget()
	return m.putJSON(ctx, keyAddress, a)
}

// DetectIPv4 asks Cloudflare's trace endpoint which address this machine
// reaches the internet from.
func DetectIPv4(ctx context.Context) (string, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://1.1.1.1/cdn-cgi/trace", nil)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	for _, line := range strings.Split(string(b), "\n") {
		if ip, ok := strings.CutPrefix(line, "ip="); ok {
			return strings.TrimSpace(ip), nil
		}
	}
	return "", fmt.Errorf("no address in the answer")
}

func (m *Manager) takeovers(ctx context.Context) (map[string]bool, error) {
	var hs []string
	if err := m.getJSON(ctx, keyTakeover, &hs); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, h := range hs {
		out[h] = true
	}
	return out, nil
}

// TakeOver lets Passify replace the existing records for host.
func (m *Manager) TakeOver(ctx context.Context, host string) error {
	t, err := m.takeovers(ctx)
	if err != nil {
		return err
	}
	t[strings.ToLower(host)] = true
	hs := make([]string, 0, len(t))
	for h := range t {
		hs = append(hs, h)
	}
	sort.Strings(hs)
	m.forget()
	return m.putJSON(ctx, keyTakeover, hs)
}

// ---- connections ----

func (m *Manager) client(c Connection) (provider, error) {
	switch c.Provider {
	case "cloudflare":
		return newCloudflare(c.Token, m.cfBase), nil
	}
	return nil, fmt.Errorf("unknown DNS provider %q", c.Provider)
}

// AddConnection checks the token can see at least one zone, then saves it.
func (m *Manager) AddConnection(ctx context.Context, providerName, name, token string) (ConnectionView, error) {
	c := Connection{ID: "dns_" + strings.ToLower(secret.Token(10)), Provider: providerName,
		Name: strings.TrimSpace(name), Token: strings.TrimSpace(token), CreatedAt: time.Now().UTC()}
	if c.Token == "" {
		return ConnectionView{}, fmt.Errorf("paste an API token")
	}
	p, err := m.client(c)
	if err != nil {
		return ConnectionView{}, err
	}
	zs, err := p.Zones(ctx)
	if err != nil {
		return ConnectionView{}, err
	}
	if len(zs) == 0 {
		return ConnectionView{}, fmt.Errorf("the token works but sees no zones: give it Zone · Read and DNS · Edit on the zones Passify should manage")
	}
	if c.Name == "" {
		c.Name = zs[0].Name
		if len(zs) > 1 {
			c.Name = fmt.Sprintf("Cloudflare (%d zones)", len(zs))
		}
	}
	cs, err := m.connections(ctx)
	if err != nil {
		return ConnectionView{}, err
	}
	cs = append(cs, c)
	if err := m.putJSON(ctx, keyConnections, cs); err != nil {
		return ConnectionView{}, err
	}
	m.mu.Lock()
	m.zones[c.ID] = zs
	m.mu.Unlock()
	m.forget()
	return m.view(c), nil
}

// RemoveConnection forgets a connection. Its records stay in the provider.
func (m *Manager) RemoveConnection(ctx context.Context, id string) error {
	cs, err := m.connections(ctx)
	if err != nil {
		return err
	}
	out := cs[:0]
	found := false
	for _, c := range cs {
		if c.ID == id {
			found = true
			continue
		}
		out = append(out, c)
	}
	if !found {
		return store.ErrNotFound
	}
	m.mu.Lock()
	delete(m.zones, id)
	delete(m.zoneErr, id)
	m.mu.Unlock()
	m.forget()
	return m.putJSON(ctx, keyConnections, out)
}

func (m *Manager) view(c Connection) ConnectionView {
	m.mu.Lock()
	defer m.mu.Unlock()
	v := ConnectionView{ID: c.ID, Provider: c.Provider, Name: c.Name, CreatedAt: c.CreatedAt, Zones: []string{}, Error: m.zoneErr[c.ID]}
	for _, z := range m.zones[c.ID] {
		v.Zones = append(v.Zones, z.Name)
	}
	sort.Strings(v.Zones)
	return v
}

// Connections lists connections with their zones (refreshed every 5 min).
func (m *Manager) Connections(ctx context.Context) ([]ConnectionView, error) {
	cs, err := m.connections(ctx)
	if err != nil {
		return nil, err
	}
	m.refreshZones(ctx, cs, false)
	out := make([]ConnectionView, 0, len(cs))
	for _, c := range cs {
		out = append(out, m.view(c))
	}
	return out, nil
}

func (m *Manager) refreshZones(ctx context.Context, cs []Connection, force bool) {
	m.mu.Lock()
	fresh := !force && time.Since(m.zonesAt) < 5*time.Minute
	m.mu.Unlock()
	if fresh {
		// Still fetch connections we have never listed.
		missing := false
		m.mu.Lock()
		for _, c := range cs {
			if _, ok := m.zones[c.ID]; !ok {
				missing = true
			}
		}
		m.mu.Unlock()
		if !missing {
			return
		}
	}
	for _, c := range cs {
		p, err := m.client(c)
		var zs []Zone
		if err == nil {
			zs, err = p.Zones(ctx)
		}
		m.mu.Lock()
		if err != nil {
			m.zoneErr[c.ID] = err.Error()
		} else {
			delete(m.zoneErr, c.ID)
			m.zones[c.ID] = zs
		}
		m.mu.Unlock()
	}
	m.mu.Lock()
	m.zonesAt = time.Now()
	saved := make(map[string][]Zone, len(m.zones))
	for id, zs := range m.zones {
		saved[id] = zs
	}
	m.mu.Unlock()
	// Kept so the next start knows the zones before Cloudflare answers:
	// routing behind the tunnel depends on it.
	_ = m.putJSON(ctx, keyZoneCache, saved)
}

// loadZones fills the zone lists from the last refresh saved to disk, for
// connections not listed since this process started. No network.
func (m *Manager) loadZones(ctx context.Context) {
	var saved map[string][]Zone
	if m.getJSON(ctx, keyZoneCache, &saved) != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, zs := range saved {
		if _, ok := m.zones[id]; !ok {
			m.zones[id] = zs
		}
	}
}

type zoneRef struct {
	conn Connection
	zone Zone
}

// zoneFor finds the most specific zone, across connections, that host is in.
func (m *Manager) zoneFor(cs []Connection, host string) (zoneRef, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var best zoneRef
	found := false
	for _, c := range cs {
		for _, z := range m.zones[c.ID] {
			if (host == z.Name || strings.HasSuffix(host, "."+z.Name)) && (!found || len(z.Name) > len(best.zone.Name)) {
				best, found = zoneRef{c, z}, true
			}
		}
	}
	return best, found
}

// forget makes the next Sync do a full pass.
func (m *Manager) forget() {
	m.mu.Lock()
	m.lastKey = ""
	m.mu.Unlock()
}

// ---- sync ----

// Status returns the last known DNS state of every routed host.
func (m *Manager) Status() []HostStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]HostStatus, 0, len(m.status))
	for _, s := range m.status {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out
}

func isLocal(host string) bool {
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || net.ParseIP(host) != nil
}

// Sync makes the provider records match wants. Unchanged wants are only
// re-checked every 10 minutes unless force is set, to stay well inside
// provider rate limits.
func (m *Manager) Sync(ctx context.Context, wants []Want, force bool) ([]Change, error) {
	m.syncMu.Lock()
	defer m.syncMu.Unlock()

	cs, err := m.connections(ctx)
	if err != nil {
		return nil, err
	}
	addr, err := m.Address(ctx)
	if err != nil {
		return nil, err
	}
	take, err := m.takeovers(ctx)
	if err != nil {
		return nil, err
	}
	tag, err := m.Tag(ctx)
	if err != nil {
		return nil, err
	}
	tun, err := m.tunnel(ctx)
	if err != nil {
		return nil, err
	}

	// Dedupe: a host with several path routes is one name.
	byHost := map[string]Want{}
	for _, w := range wants {
		w.Host = strings.ToLower(strings.TrimSuffix(w.Host, "."))
		if prev, ok := byHost[w.Host]; ok {
			w.Proxied = w.Proxied || prev.Proxied
			w.Wildcard = w.Wildcard || prev.Wildcard
			w.Generated = append(prev.Generated, w.Generated...)
			if prev.ServiceID < w.ServiceID {
				w.ServiceID = prev.ServiceID
			}
		}
		byHost[w.Host] = w
	}
	hosts := make([]string, 0, len(byHost))
	for h := range byHost {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)

	keyRaw, _ := json.Marshal([]any{byHost, addr, take, len(cs), tun})
	sum := sha256.Sum256(keyRaw)
	key := hex.EncodeToString(sum[:])
	m.mu.Lock()
	skip := !force && key == m.lastKey && time.Since(m.lastFull) < 10*time.Minute
	m.mu.Unlock()
	if skip {
		return nil, nil
	}

	m.refreshZones(ctx, cs, force)
	now := time.Now().UTC()
	status := map[string]HostStatus{}
	var changes []Change
	touched := map[string]zoneRef{} // zone id → ref, for cleanup

	for _, h := range hosts {
		w := byHost[h]
		st := HostStatus{Host: h, ServiceID: w.ServiceID, Proxied: w.Proxied, CheckedAt: now}
		switch {
		case isLocal(h):
			st.State, st.Message = "local", "resolves to this computer; no DNS needed"
		default:
			ref, ok := m.zoneFor(cs, h)
			if !ok {
				st.State = "no_zone"
				if len(cs) == 0 {
					st.Message = "no DNS provider connected; point it at this server yourself"
				} else {
					st.Message = "no connected DNS zone covers this domain"
				}
				if tun != nil && addr.IPv4 == "" && addr.IPv6 == "" {
					st.Message += "; this server is reached only through its Cloudflare Tunnel, which serves zones in its own Cloudflare account (" + tun.AccountID +
						"): move the domain's zone into that account and connect it here. A CNAME to " + tun.CNAME() +
						" made in another account gives Cloudflare error 1033"
				}
				break
			}
			st.Zone, st.Connection = ref.zone.Name, ref.conn.Name
			touched[ref.zone.ID] = ref
			viaTunnel := tun.serves(ref)
			p, _ := m.client(ref.conn)
			if !viaTunnel && addr.IPv4 == "" && addr.IPv6 == "" {
				if tun != nil {
					// The tunnel can't serve this zone: Cloudflare routes a
					// tunnel only to zones in its own account (error 1033).
					if p != nil {
						if msgs := dropTunnelCNAME(ctx, p, ref.zone.ID, h, tun.CNAME(), tag); len(msgs) > 0 {
							for _, msg := range msgs {
								changes = append(changes, Change{Host: h, ServiceID: w.ServiceID, Message: msg + connNote(ref.zone.Name, ref.conn.Name), Warning: true})
							}
						}
					}
					st.State, st.Message = "other_account", tun.elsewhere(ref)
					break
				}
				st.State, st.Message = "no_address", "set this server's public IP in Settings, or turn on the Cloudflare Tunnel"
				break
			}
			var msgs []string
			var state string
			if viaTunnel {
				st.Tunnel, st.Proxied = true, true
				msgs, state, err = reconcileTunnelHost(ctx, p, ref.zone.ID, h, w, tun.CNAME(), tag, take[h])
			} else {
				msgs, state, err = reconcileHost(ctx, p, ref.zone.ID, h, w, addr, tag, take[h])
			}
			if err != nil {
				st.State, st.Message = "error", err.Error()
				break
			}
			st.State = state
			st.Message = strings.Join(msgs, "; ")
			for _, msg := range msgs {
				if state != "ok" {
					changes = append(changes, Change{Host: h, ServiceID: w.ServiceID, Message: msg + connNote(ref.zone.Name, ref.conn.Name), Warning: state == "conflict"})
				}
			}
			if state == "ok" {
				st.Message = "points at this server"
				if viaTunnel {
					st.Message = "points at this server's Cloudflare Tunnel"
				}
			}
			if w.Wildcard && state != "conflict" {
				if viaTunnel && strings.TrimPrefix(h, "*.") != ref.zone.Name {
					st.Message += "; proxied through Cloudflare, whose free certificate covers only *." + ref.zone.Name +
						": HTTPS on these hosts needs an Advanced Certificate for " + h + ", or use " + ref.zone.Name + " as the platform domain"
				}
				st.Shadowed = m.shadowed(ctx, p, ref.zone.ID, w.Generated, byHost, tag)
				if len(st.Shadowed) > 0 {
					st.Message += "; other records already answer " + strings.Join(st.Shadowed, ", ") + ", so those generated hosts don't reach Passify"
				}
			}
		}
		status[h] = st
	}

	// Remove records we made for names nothing routes any more, in every
	// zone we can see.
	for _, c := range cs {
		m.mu.Lock()
		zs := append([]Zone(nil), m.zones[c.ID]...)
		m.mu.Unlock()
		p, err := m.client(c)
		if err != nil {
			continue
		}
		for _, z := range zs {
			recs, err := p.RecordsTagged(ctx, z.ID, tag)
			if err != nil {
				m.log.Warn("dns: list own records", "zone", z.Name, "err", err)
				continue
			}
			for _, r := range recs {
				name := strings.ToLower(r.Name)
				if _, wanted := byHost[name]; wanted || !strings.Contains(r.Comment, tag) {
					continue
				}
				if err := p.Delete(ctx, z.ID, r.ID); err != nil {
					m.log.Warn("dns: delete", "name", name, "err", err)
					continue
				}
				changes = append(changes, Change{Host: name, Message: fmt.Sprintf("removed %s %s in %s", r.Type, name, c.Name)})
			}
		}
	}

	m.mu.Lock()
	m.status = status
	m.lastKey, m.lastFull = key, time.Now()
	m.mu.Unlock()
	return changes, nil
}

// shadowed lists the generated hosts that have their own record which
// Passify didn't make: a wildcard never overrides an existing name.
func (m *Manager) shadowed(ctx context.Context, p provider, zoneID string, hosts []string, wanted map[string]Want, tag string) []string {
	var out []string
	seen := map[string]bool{}
	for _, h := range hosts {
		h = strings.ToLower(h)
		if seen[h] {
			continue
		}
		seen[h] = true
		if _, ok := wanted[h]; ok {
			continue // a custom domain routes it; the routes drop the generated one
		}
		recs, err := p.RecordsNamed(ctx, zoneID, h)
		if err != nil {
			m.log.Warn("dns: check generated host", "host", h, "err", err)
			continue
		}
		for _, r := range recs {
			if !strings.Contains(r.Comment, tag) {
				out = append(out, h)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// reconcileHost makes one name's A/AAAA records point at addr. It returns
// what it did and the resulting state.
func reconcileHost(ctx context.Context, p provider, zoneID, host string, w Want, addr Address, tag string, takeover bool) ([]string, string, error) {
	recs, err := p.RecordsNamed(ctx, zoneID, host)
	if err != nil {
		return nil, "", err
	}
	comment := tag + " " + w.ServiceID + " · managed by Passify"
	mine := func(r Record) bool { return strings.Contains(r.Comment, tag) }

	var msgs []string
	state := "ok"
	bump := func(s string) {
		if state == "ok" || (state == "updated" && s == "created") {
			state = s
		}
	}

	// A CNAME can't sit next to A records.
	for _, r := range recs {
		if r.Type == "CNAME" && mine(r) { // left from the tunnel
			if err := p.Delete(ctx, zoneID, r.ID); err != nil {
				return nil, "", err
			}
			msgs = append(msgs, fmt.Sprintf("removed tunnel CNAME %s", host))
			bump("updated")
			continue
		}
		if r.Type == "CNAME" && !mine(r) {
			if !takeover {
				return []string{fmt.Sprintf("a CNAME to %s already exists and wasn't made by Passify", r.Content)}, "conflict", nil
			}
			if err := p.Delete(ctx, zoneID, r.ID); err != nil {
				return nil, "", err
			}
			msgs = append(msgs, fmt.Sprintf("replaced CNAME %s → %s", host, r.Content))
			bump("updated")
		}
	}

	want := map[string]string{}
	if addr.IPv4 != "" {
		want["A"] = addr.IPv4
	}
	if addr.IPv6 != "" {
		want["AAAA"] = addr.IPv6
	}
	for _, typ := range []string{"A", "AAAA"} {
		var own, foreign []Record
		for _, r := range recs {
			if r.Type != typ {
				continue
			}
			if mine(r) {
				own = append(own, r)
			} else {
				foreign = append(foreign, r)
			}
		}
		content, wanted := want[typ]
		if !wanted {
			for _, r := range own {
				if err := p.Delete(ctx, zoneID, r.ID); err != nil {
					return nil, "", err
				}
				msgs = append(msgs, fmt.Sprintf("removed %s %s", typ, host))
				bump("updated")
			}
			continue
		}
		if len(foreign) > 0 && len(own) == 0 {
			if !takeover {
				return []string{fmt.Sprintf("an %s record → %s already exists and wasn't made by Passify", typ, foreign[0].Content)}, "conflict", nil
			}
			own, foreign = foreign[:1], foreign[1:]
			own[0].Comment = "" // forces the update below to tag it
		}
		if len(own) == 0 {
			if err := p.Create(ctx, zoneID, Record{Type: typ, Name: host, Content: content, Proxied: w.Proxied, Comment: comment}); err != nil {
				return nil, "", err
			}
			msgs = append(msgs, fmt.Sprintf("created %s %s → %s%s", typ, host, content, proxiedNote(w.Proxied)))
			bump("created")
			continue
		}
		r := own[0]
		if r.Content != content || r.Proxied != w.Proxied || !mine(r) {
			r.Content, r.Proxied, r.Comment = content, w.Proxied, comment
			if err := p.Update(ctx, zoneID, r); err != nil {
				return nil, "", err
			}
			msgs = append(msgs, fmt.Sprintf("updated %s %s → %s%s", typ, host, content, proxiedNote(w.Proxied)))
			bump("updated")
		}
		for _, extra := range own[1:] {
			if err := p.Delete(ctx, zoneID, extra.ID); err != nil {
				return nil, "", err
			}
		}
		_ = foreign // more foreign records of this type stay: Passify never deletes what it didn't make
	}
	return msgs, state, nil
}

func proxiedNote(p bool) string {
	if p {
		return " (proxied)"
	}
	return ""
}

// autoName matches names Passify gave connections before 1.3.1
// ("example.com +9"), which say nothing useful in a log.
var autoName = regexp.MustCompile(`^\S+ \+\d+$`)

// connNote says where a DNS change happened, for deploy logs: the zone,
// and the DNS connection when its name says more than the zone does.
func connNote(zone, conn string) string {
	if conn == "" || conn == zone || autoName.MatchString(conn) {
		return " (zone " + zone + ")"
	}
	return " (zone " + zone + ", DNS connection \"" + conn + "\")"
}
