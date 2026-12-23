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

// Storage locations are places off this server, defined once (Settings →
// Backups) and picked by each backup system: an S3 bucket, a folder where a
// network share is mounted, or a folder reached over SFTP. Both systems may
// share one: their files live under system/ and apps/ in it.

const locationsKey = "storage.locations"

// The types of storage location.
const (
	TypeS3     = "s3"
	TypeFolder = "folder"
	TypeSFTP   = "sftp"
)

// Location is a named place for copies. The S3 settings sit next to the
// name, where versions before 2.0 put them.
type Location struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type,omitempty"` // blank: s3
	S3Config
	Folder *FolderConfig `json:"folder,omitempty"`
	SFTP   *SFTPConfig   `json:"sftp,omitempty"`
}

// Kind is the location's type; blank means s3.
func (l Location) Kind() string {
	if l.Type == "" {
		return TypeS3
	}
	return l.Type
}

// prepare cleans up a location's settings; blank secrets keep old's, as
// long as they would go to the same place.
func (l *Location) prepare(old *Location) error {
	l.Name = strings.TrimSpace(l.Name)
	l.Type = l.Kind()
	if old != nil && old.Kind() != l.Type {
		return errors.New("a location can't change its type; add a new one instead")
	}
	switch l.Type {
	case TypeS3:
		l.Folder, l.SFTP = nil, nil
		var o *S3Config
		if old != nil {
			o = &old.S3Config
		}
		return prepareS3(&l.S3Config, o)
	case TypeFolder:
		l.S3Config, l.SFTP = S3Config{}, nil
		if l.Folder == nil {
			return errors.New("the folder is missing")
		}
		f := *l.Folder
		f.Path = strings.TrimSpace(f.Path)
		if len(f.Path) > 1 {
			f.Path = strings.TrimRight(f.Path, "/")
		}
		l.Folder = &f
		return f.Validate()
	case TypeSFTP:
		l.S3Config, l.Folder = S3Config{}, nil
		if l.SFTP == nil {
			return errors.New("the server is missing")
		}
		c := *l.SFTP
		c.Host, c.User, c.HostKey = strings.TrimSpace(c.Host), strings.TrimSpace(c.User), strings.TrimSpace(c.HostKey)
		c.Path = strings.TrimSpace(c.Path)
		if len(c.Path) > 1 {
			c.Path = strings.TrimRight(c.Path, "/")
		}
		if c.Port == 0 {
			c.Port = 22
		}
		// The password never follows to another server.
		if old != nil && old.SFTP != nil && old.SFTP.addr() == c.addr() {
			if c.Password == "" && c.PrivateKey == "" && old.SFTP.User == c.User {
				c.Password, c.PrivateKey = old.SFTP.Password, old.SFTP.PrivateKey
			}
			if c.HostKey == "" {
				c.HostKey = old.SFTP.HostKey
			}
		}
		l.SFTP = &c
		return c.Validate()
	}
	return fmt.Errorf("%q is not a type of storage location; use s3, folder or sftp", l.Type)
}

// Prepare fills in and checks a location's settings the way saving it does.
func (m *Manager) Prepare(ctx context.Context, l Location) (Location, error) {
	var old *Location
	if l.ID != "" {
		o, err := m.Location(ctx, l.ID)
		if err != nil {
			return l, err
		}
		old = &o
	}
	return l, l.prepare(old)
}

// ErrHostKey means that nobody confirmed the SFTP server's key yet.
var ErrHostKey = errors.New("confirm the server's host key first")

// TestLocation proves that a location takes, lists, returns and deletes a
// file. The folder is made ready for backups on the way.
func (m *Manager) TestLocation(ctx context.Context, l Location) error {
	if l.Kind() == TypeSFTP && l.SFTP.HostKey == "" {
		return ErrHostKey
	}
	t, err := m.open(l)
	if err != nil {
		return err
	}
	defer t.Close()
	if p, ok := t.(interface{ prepare(context.Context) error }); ok {
		if err := p.prepare(ctx); err != nil {
			return err
		}
	}
	return t.Check(ctx)
}

func (m *Manager) locationNames(ctx context.Context) map[string]string {
	out := map[string]string{}
	ls, err := m.Locations(ctx)
	if err != nil {
		return out
	}
	for _, l := range ls {
		out[l.ID] = l.Name
	}
	return out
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

// SaveLocation creates (no ID) or changes a location. Blank secrets keep the
// stored ones (see prepare).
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
	var old *Location
	if at >= 0 {
		old = &ls[at]
	}
	if err := l.prepare(old); err != nil {
		return l, err
	}
	was := ""
	if old != nil {
		was = old.where()
	}
	if at >= 0 {
		ls[at] = l
	} else {
		l.ID = newLocationID()
		ls = append(ls, l)
	}
	if err := m.saveLocations(ctx, ls); err != nil {
		return l, err
	}
	if was != "" && was != l.where() {
		m.moved(context.WithoutCancel(ctx), l)
	}
	return l, nil
}

// where names the place itself, without how to get in.
func (l Location) where() string {
	switch l.Kind() {
	case TypeFolder:
		return "folder " + l.Folder.Path
	case TypeSFTP:
		return fmt.Sprintf("sftp %s %s", l.SFTP.addr(), l.SFTP.Path)
	}
	return fmt.Sprintf("s3 %s %s %s", l.Endpoint, l.Bucket, l.Prefix)
}

// UsedBy names the backup systems that keep files in a location.
func (m *Manager) UsedBy(ctx context.Context, id string) []Kind {
	var out []Kind
	r, err := m.rulesFor(ctx, id)
	if err != nil {
		return nil
	}
	if r.system != nil {
		out = append(out, System)
	}
	if r.widest(Apps) != nil {
		out = append(out, Apps)
	}
	return out
}

// DeleteLocation removes a location no backup system uses.
func (m *Manager) DeleteLocation(ctx context.Context, id string) error {
	m.storeMu.Lock()
	defer m.storeMu.Unlock()
	if _, err := m.DropGone(ctx); err != nil {
		return err
	}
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
			if err := m.saveLocations(ctx, append(ls[:i], ls[i+1:]...)); err != nil {
				return err
			}
			m.forgetTarget(ctx, id)
			return m.forgetCopies(ctx, id)
		}
	}
	return ErrNoLocation
}

// forgetCopies drops a removed location from the history, so that nothing
// counts on copies nobody can read.
func (m *Manager) forgetCopies(ctx context.Context, id string) error {
	for _, k := range []Kind{System, Apps} {
		runs, err := m.loadRuns(ctx, k, "", 0)
		if err != nil {
			return err
		}
		for _, r := range runs {
			for _, it := range r.Items {
				if it.copyIn(id) == nil {
					continue
				}
				if _, err := m.updateRun(ctx, k, r.ID, func(r *Run) {
					for i := range r.Items {
						r.Items[i].dropCopy(id)
						r.Items[i].Uploaded = r.Items[i].stored()
					}
					if r.State == "partial" {
						r.settle()
					}
				}); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}

func newLocationID() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return "st_" + hex.EncodeToString(b)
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
			if l.Kind() == TypeS3 && l.S3Config == c {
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
