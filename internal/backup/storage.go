package backup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Storage locations are S3 buckets defined once (Settings → Integrations)
// and picked by each backup system. Both systems may share one: their files
// live under <prefix>system/ and <prefix>apps/.

const locationsKey = "storage.locations"

// Location is a named S3 destination.
type Location struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	S3Config
}

// ErrNoLocation means a storage location id names nothing.
var ErrNoLocation = errors.New("no such storage location")

// Locations lists the storage locations, oldest first.
func (m *Manager) Locations(ctx context.Context) ([]Location, error) {
	if err := m.migrateStorage(ctx); err != nil {
		return nil, err
	}
	return m.locations(ctx)
}

func (m *Manager) locations(ctx context.Context) ([]Location, error) {
	out := []Location{}
	_, err := m.load(ctx, locationsKey, &out)
	return out, err
}

func (m *Manager) saveLocations(ctx context.Context, ls []Location) error {
	b, _ := json.Marshal(ls)
	return m.st.SetSetting(ctx, locationsKey, b)
}

// Location returns one storage location.
func (m *Manager) Location(ctx context.Context, id string) (Location, error) {
	ls, err := m.Locations(ctx)
	if err != nil {
		return Location{}, err
	}
	for _, l := range ls {
		if l.ID == id {
			return l, nil
		}
	}
	return Location{}, ErrNoLocation
}

// SaveLocation creates (no ID) or changes a location. A blank secret keeps
// the stored one while the access key stays the same.
func (m *Manager) SaveLocation(ctx context.Context, l Location) (Location, error) {
	m.storeMu.Lock()
	defer m.storeMu.Unlock()
	ls, err := m.Locations(ctx)
	if err != nil {
		return l, err
	}
	l.Name = strings.TrimSpace(l.Name)
	if l.Name == "" {
		return l, errors.New("the name is missing")
	}
	at := -1
	for i, x := range ls {
		if x.ID == l.ID && l.ID != "" {
			at = i
		} else if strings.EqualFold(x.Name, l.Name) {
			return l, fmt.Errorf("a storage location is already called %q", x.Name)
		}
	}
	if l.ID != "" && at < 0 {
		return l, ErrNoLocation
	}
	var old *S3Config
	if at >= 0 {
		old = &ls[at].S3Config
	}
	if err := prepareS3(&l.S3Config, old); err != nil {
		return l, err
	}
	if at >= 0 {
		ls[at] = l
	} else {
		l.ID = newLocationID()
		ls = append(ls, l)
	}
	return l, m.saveLocations(ctx, ls)
}

// UsedBy names the backup systems that keep files in a location.
func (m *Manager) UsedBy(ctx context.Context, id string) []Kind {
	var out []Kind
	if c, err := m.SystemConfig(ctx); err == nil && c.Storage == id {
		out = append(out, System)
	}
	if c, err := m.AppConfig(ctx); err == nil && c.Storage == id {
		out = append(out, Apps)
	}
	return out
}

// DeleteLocation removes a location no backup system uses.
func (m *Manager) DeleteLocation(ctx context.Context, id string) error {
	m.storeMu.Lock()
	defer m.storeMu.Unlock()
	if used := m.UsedBy(ctx, id); len(used) > 0 {
		names := map[Kind]string{System: "Passify's backups", Apps: "app backups"}
		var who []string
		for _, k := range used {
			who = append(who, names[k])
		}
		return fmt.Errorf("%s keep files there; pick another location for them first", strings.Join(who, " and "))
	}
	ls, err := m.Locations(ctx)
	if err != nil {
		return err
	}
	for i, l := range ls {
		if l.ID == id {
			return m.saveLocations(ctx, append(ls[:i], ls[i+1:]...))
		}
	}
	return ErrNoLocation
}

func newLocationID() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return "st_" + hex.EncodeToString(b)
}

// resolve fills d.S3 from its storage location.
func (m *Manager) resolve(ctx context.Context, d *Destination) error {
	d.S3 = nil
	if d.Storage == "" {
		return nil
	}
	l, err := m.Location(ctx, d.Storage)
	if err != nil {
		return fmt.Errorf("storage location %s: %w", d.Storage, err)
	}
	c := l.S3Config
	d.S3 = &c
	return nil
}

// migrateStorage moves S3 settings saved inside each backup system (before
// v0.4) into storage locations, once. Identical settings become one location.
func (m *Manager) migrateStorage(ctx context.Context) error {
	m.migrateMu.Lock()
	defer m.migrateMu.Unlock()
	if m.migrated {
		return nil
	}
	ls, err := m.locations(ctx)
	if err != nil {
		return err
	}
	changed := false
	for _, k := range []Kind{System, Apps} {
		var raw map[string]json.RawMessage
		found, err := m.load(ctx, k.configKey(), &raw)
		if err != nil {
			return err
		}
		if !found || len(raw["s3"]) == 0 || string(raw["s3"]) == "null" {
			continue
		}
		var c S3Config
		if err := json.Unmarshal(raw["s3"], &c); err != nil {
			return err
		}
		id := ""
		for _, l := range ls {
			if l.S3Config == c {
				id = l.ID
			}
		}
		if id == "" {
			l := Location{ID: newLocationID(), Name: locationName(c, ls), S3Config: c}
			ls, id = append(ls, l), l.ID
			changed = true
		}
		delete(raw, "s3")
		raw["storage"], _ = json.Marshal(id)
		b, _ := json.Marshal(raw)
		if changed {
			if err := m.saveLocations(ctx, ls); err != nil {
				return err
			}
		}
		if err := m.st.SetSetting(ctx, k.configKey(), b); err != nil {
			return err
		}
		m.log.Info("backup S3 settings moved to a storage location", "kind", k, "location", id)
	}
	m.migrated = true
	return nil
}

// locationName names a migrated location after its bucket and host.
func locationName(c S3Config, ls []Location) string {
	name := c.Bucket
	if u, err := url.Parse(c.Endpoint); err == nil && u.Hostname() != "" {
		host := u.Hostname()
		switch {
		case strings.HasSuffix(host, ".r2.cloudflarestorage.com"):
			host = "R2"
		case strings.HasSuffix(host, ".amazonaws.com"):
			host = "AWS"
		case strings.HasSuffix(host, ".backblazeb2.com"):
			host = "B2"
		}
		name = host + " " + c.Bucket
	}
	base := name
	for n := 2; ; n++ {
		taken := false
		for _, l := range ls {
			taken = taken || strings.EqualFold(l.Name, name)
		}
		if !taken {
			return name
		}
		name = fmt.Sprintf("%s %d", base, n)
	}
}
