package dns

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// ZoneRecord is one record of a connected zone as the panel lists it.
type ZoneRecord struct {
	Record
	Managed bool   `json:"managed"`           // made by this Passify
	Service string `json:"service,omitempty"` // the service id it was made for
}

func (m *Manager) findZone(ctx context.Context, name string) (zoneRef, error) {
	cs, err := m.connections(ctx)
	if err != nil {
		return zoneRef{}, err
	}
	m.refreshZones(ctx, cs, false)
	name = strings.ToLower(name)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range cs {
		for _, z := range m.zones[c.ID] {
			if z.Name == name || z.ID == name {
				return zoneRef{c, z}, nil
			}
		}
	}
	return zoneRef{}, fmt.Errorf("no connected zone %s", name)
}

// ZoneRecords lists every record in a connected zone, saying which ones
// Passify made.
func (m *Manager) ZoneRecords(ctx context.Context, zone string) ([]ZoneRecord, error) {
	ref, err := m.findZone(ctx, zone)
	if err != nil {
		return nil, err
	}
	tag, err := m.Tag(ctx)
	if err != nil {
		return nil, err
	}
	p, err := m.client(ref.conn)
	if err != nil {
		return nil, err
	}
	cf, ok := p.(*cloudflare)
	if !ok {
		return nil, fmt.Errorf("listing records isn't supported for %s", ref.conn.Provider)
	}
	recs, err := cf.records(ctx, ref.zone.ID, url.Values{})
	if err != nil {
		return nil, err
	}
	out := make([]ZoneRecord, 0, len(recs))
	for _, r := range recs {
		zr := ZoneRecord{Record: r}
		r.Name = strings.ToLower(r.Name)
		if strings.Contains(r.Comment, tag) {
			zr.Managed = true
			if f := strings.Fields(strings.TrimPrefix(r.Comment, tag)); len(f) > 0 {
				zr.Service = f[0]
			}
		}
		out = append(out, zr)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Type < out[j].Type
	})
	return out, nil
}

// DeleteRecord removes one record from a connected zone. Records Passify
// manages come back on the next sync while a service still routes them.
func (m *Manager) DeleteRecord(ctx context.Context, zone, id string) (Record, error) {
	ref, err := m.findZone(ctx, zone)
	if err != nil {
		return Record{}, err
	}
	p, err := m.client(ref.conn)
	if err != nil {
		return Record{}, err
	}
	cf, ok := p.(*cloudflare)
	if !ok {
		return Record{}, fmt.Errorf("deleting records isn't supported for %s", ref.conn.Provider)
	}
	recs, err := cf.records(ctx, ref.zone.ID, url.Values{})
	if err != nil {
		return Record{}, err
	}
	for _, r := range recs {
		if r.ID == id {
			if err := p.Delete(ctx, ref.zone.ID, id); err != nil {
				return r, err
			}
			m.forget()
			return r, nil
		}
	}
	return Record{}, fmt.Errorf("no record %s in %s", id, ref.zone.Name)
}
