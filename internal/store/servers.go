package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Remote servers: other machines whose passifyd runs as an agent and
// reports to this one. The local server is not stored; it is always "local".

const serversSchema = `
CREATE TABLE IF NOT EXISTS servers (
  id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, token_hash TEXT NOT NULL UNIQUE,
  created_at TEXT NOT NULL, last_seen TEXT NOT NULL DEFAULT '', info TEXT NOT NULL DEFAULT '{}');
`

// RemoteServer is a server that reports as an agent.
type RemoteServer struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	CreatedAt time.Time       `json:"createdAt"`
	LastSeen  time.Time       `json:"lastSeen,omitzero"`
	Info      json.RawMessage `json:"info"`
	// MeshIndex picks the server's /24 in the mesh (10.209.<index>.0/24).
	MeshIndex int `json:"meshIndex"`
	// ControlKey opens the agent's control API (sealed at rest).
	ControlKey string       `json:"-"`
	Mesh       MeshSettings `json:"mesh"`
}

// MeshSettings are how other servers reach this one over WireGuard.
type MeshSettings struct {
	// ListenPort is the UDP port WireGuard listens on (default 51820).
	ListenPort int `json:"listenPort,omitempty"`
	// Endpoint4 is host:port others send to over IPv4, when it differs
	// from the server's own address and port (NAT, port forwarding).
	Endpoint4 string `json:"endpoint4,omitempty"`
	// Endpoint6 is [address]:port over IPv6; empty: the server's first
	// public IPv6 address and ListenPort.
	Endpoint6 string `json:"endpoint6,omitempty"`
	// NoIPv6 keeps WireGuard off IPv6 (a broken IPv6 route).
	NoIPv6 bool `json:"noIPv6,omitempty"`
}

func (s *Store) CreateServer(ctx context.Context, name, tokenHash string) (RemoteServer, error) {
	r := RemoteServer{ID: NewID("srv"), Name: name, CreatedAt: time.Now().UTC(), Info: json.RawMessage("{}")}
	// The lowest free mesh index from 1 (0 is the main server).
	used := map[int]bool{}
	rows, err := s.db.QueryContext(ctx, `SELECT mesh_index FROM servers`)
	if err != nil {
		return r, err
	}
	for rows.Next() {
		var i int
		if rows.Scan(&i) == nil {
			used[i] = true
		}
	}
	rows.Close()
	for r.MeshIndex = 1; used[r.MeshIndex]; r.MeshIndex++ {
	}
	if r.MeshIndex >= 250 {
		return r, errors.New("too many servers")
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO servers(id,name,token_hash,created_at,mesh_index) VALUES(?,?,?,?,?)`,
		r.ID, name, tokenHash, r.CreatedAt.Format(time.RFC3339Nano), r.MeshIndex)
	if isUnique(err) {
		return r, ErrConflict
	}
	return r, err
}

const serverCols = `id, name, created_at, last_seen, info, mesh_index, control_key, mesh`

func (s *Store) scanServer(row interface{ Scan(...any) error }) (RemoteServer, error) {
	var r RemoteServer
	var created, seen, info, key, ms string
	if err := row.Scan(&r.ID, &r.Name, &created, &seen, &info, &r.MeshIndex, &key, &ms); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return r, ErrNotFound
		}
		return r, err
	}
	r.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	r.LastSeen, _ = time.Parse(time.RFC3339Nano, seen)
	r.Info = json.RawMessage(info)
	_ = json.Unmarshal([]byte(ms), &r.Mesh)
	if key != "" {
		if b, err := s.box.Unseal(key); err == nil {
			r.ControlKey = string(b)
		}
	}
	return r, nil
}

// SetServerControlKey stores the key for the agent's control API.
func (s *Store) SetServerControlKey(ctx context.Context, id, key string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE servers SET control_key=? WHERE id=?`, s.box.Seal([]byte(key)), id)
	return err
}

// SetServerMesh saves how other servers reach this one.
func (s *Store) SetServerMesh(ctx context.Context, id string, m MeshSettings) error {
	b, _ := json.Marshal(m)
	res, err := s.db.ExecContext(ctx, `UPDATE servers SET mesh=? WHERE id=?`, string(b), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// RenameServer changes a server's name, and the name in every saved
// spec revision that places a service there, so services stay where they
// run and rollbacks to earlier revisions too. It returns how many
// services named it.
func (s *Store) RenameServer(ctx context.Context, id, name string) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var old string
	if err := tx.QueryRowContext(ctx, `SELECT name FROM servers WHERE id=?`, id).Scan(&old); errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	} else if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE servers SET name=? WHERE id=?`, name, id); isUnique(err) {
		return 0, ErrConflict
	} else if err != nil {
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT service_id, revision, sealed FROM service_specs`)
	if err != nil {
		return 0, err
	}
	type upd struct {
		id     string
		rev    int
		sealed string
	}
	var updates []upd
	services := map[string]bool{}
	oldJSON, _ := json.Marshal(old)
	newJSON, _ := json.Marshal(name)
	for rows.Next() {
		var u upd
		if err := rows.Scan(&u.id, &u.rev, &u.sealed); err != nil {
			rows.Close()
			return 0, err
		}
		raw, err := s.box.Unseal(u.sealed)
		if err != nil {
			continue // unreadable: leave it as it is
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil || string(m["server"]) != string(oldJSON) {
			continue
		}
		m["server"] = newJSON
		b, err := json.Marshal(m)
		if err != nil {
			rows.Close()
			return 0, err
		}
		u.sealed = s.box.Seal(b)
		updates = append(updates, u)
		services[u.id] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, u := range updates {
		if _, err := tx.ExecContext(ctx, `UPDATE service_specs SET sealed=? WHERE service_id=? AND revision=?`, u.sealed, u.id, u.rev); err != nil {
			return 0, err
		}
	}
	return len(services), tx.Commit()
}

// ServerByName finds a remote server by its name.
func (s *Store) ServerByName(ctx context.Context, name string) (RemoteServer, error) {
	return s.scanServer(s.db.QueryRowContext(ctx, `SELECT `+serverCols+` FROM servers WHERE name=?`, name))
}

// ---- service addresses in the mesh ----

const meshAddrsSchema = `
CREATE TABLE IF NOT EXISTS mesh_addrs (
  service_id TEXT PRIMARY KEY, server TEXT NOT NULL, addr TEXT NOT NULL UNIQUE, ports TEXT NOT NULL DEFAULT '[]');
`

// MeshAddr is a service's address in the mesh, on the server it runs on.
type MeshAddr struct {
	ServiceID string `json:"serviceId"`
	Server    string `json:"server"` // server id; "" is the main server
	Addr      string `json:"addr"`
	// Ports the address relays to the service's container.
	Ports []int `json:"ports"`
}

// MeshAddrs lists every service address.
func (s *Store) MeshAddrs(ctx context.Context) ([]MeshAddr, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT service_id, server, addr, ports FROM mesh_addrs ORDER BY addr`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MeshAddr
	for rows.Next() {
		var m MeshAddr
		var ports string
		if err := rows.Scan(&m.ServiceID, &m.Server, &m.Addr, &ports); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(ports), &m.Ports)
		out = append(out, m)
	}
	return out, rows.Err()
}

// SetMeshAddr records a service's address (replacing an older one).
func (s *Store) SetMeshAddr(ctx context.Context, m MeshAddr) error {
	ports, _ := json.Marshal(m.Ports)
	if m.Ports == nil {
		ports = []byte("[]")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO mesh_addrs(service_id, server, addr, ports) VALUES(?,?,?,?)
		ON CONFLICT(service_id) DO UPDATE SET server=excluded.server, addr=excluded.addr, ports=excluded.ports`,
		m.ServiceID, m.Server, m.Addr, string(ports))
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

// DeleteMeshAddr forgets a service's address.
func (s *Store) DeleteMeshAddr(ctx context.Context, serviceID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM mesh_addrs WHERE service_id=?`, serviceID)
	return err
}

func (s *Store) RemoteServers(ctx context.Context) ([]RemoteServer, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+serverCols+` FROM servers ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RemoteServer{}
	for rows.Next() {
		r, err := s.scanServer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) RemoteServer(ctx context.Context, id string) (RemoteServer, error) {
	return s.scanServer(s.db.QueryRowContext(ctx, `SELECT `+serverCols+` FROM servers WHERE id=?`, id))
}

// ServerByToken finds the server an agent token belongs to.
func (s *Store) ServerByToken(ctx context.Context, tokenHash string) (RemoteServer, error) {
	return s.scanServer(s.db.QueryRowContext(ctx, `SELECT `+serverCols+` FROM servers WHERE token_hash=?`, tokenHash))
}

// TouchServer records a report: when, and what the agent said about itself.
func (s *Store) TouchServer(ctx context.Context, id string, info json.RawMessage) error {
	if len(info) == 0 {
		info = json.RawMessage("{}")
	}
	_, err := s.db.ExecContext(ctx, `UPDATE servers SET last_seen=?, info=? WHERE id=?`, now(), string(info), id)
	return err
}

// DeleteServer forgets a server and its metrics.
func (s *Store) DeleteServer(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM servers WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err = s.db.ExecContext(ctx, `DELETE FROM metrics WHERE server=?`, id); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM mesh_addrs WHERE server=?`, id)
	return err
}
