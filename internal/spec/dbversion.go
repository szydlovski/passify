package spec

import (
	"regexp"
	"strconv"
	"strings"
)

// DataVolume is the name of the volume a database's data is in.
func (d *DB) DataVolume() string {
	if d.Volume != "" {
		return d.Volume
	}
	return "data"
}

// DataVolume is the index of the volume that holds a database's data, or
// -1 when the spec doesn't tell.
func (s *Service) DataVolume() int {
	if s.Database == nil {
		return -1
	}
	for i, v := range s.Volumes {
		if v.Target == s.Database.DataDir() {
			return i
		}
	}
	for i, v := range s.Volumes {
		if v.Name != "" && (v.Name == s.Database.DataVolume() || v.Name == "data") {
			return i
		}
	}
	return -1
}

var imagePG = regexp.MustCompile(`pg(\d+)`)

// Series is the part of the version whose change means another data
// format: "17" for Postgres 17.2, "8.4" for MySQL 8.4.3. Empty when the
// version doesn't say, or for an engine that upgrades its files by itself.
func (d *DB) Series() string {
	n := 0
	switch d.Engine {
	case EnginePostgres, "":
		n = 1
	case EngineMySQL, EngineMariaDB:
		n = 2
	default:
		return ""
	}
	if d.CustomImage != "" && n == 1 {
		// timescale/timescaledb:2.17.2-pg17, pgvector/pgvector:pg17
		if m := imagePG.FindStringSubmatch(d.CustomImage[strings.LastIndex(d.CustomImage, ":")+1:]); m != nil {
			return m[1]
		}
	}
	v, _, _ := strings.Cut(d.Version, "-")
	var out []string
	for _, p := range strings.Split(v, ".") {
		if _, err := strconv.Atoi(p); err != nil {
			break
		}
		if out = append(out, p); len(out) == n {
			break
		}
	}
	return strings.Join(out, ".")
}

// CompareSeries orders two series: -1, 0 or 1. A shorter one ("8") equals
// every longer one it begins ("8.4"); an unknown one equals everything.
func CompareSeries(a, b string) int {
	if a == "" || b == "" {
		return 0
	}
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := range min(len(x), len(y)) {
		m, _ := strconv.Atoi(x[i])
		n, _ := strconv.Atoi(y[i])
		if m != n {
			if m < n {
				return -1
			}
			return 1
		}
	}
	return 0
}

// EngineName is how people write the engine's name.
func (d *DB) EngineName() string {
	switch d.Engine {
	case EngineMySQL:
		return "MySQL"
	case EngineMariaDB:
		return "MariaDB"
	case EngineRedis:
		return "Redis"
	case EngineMongo:
		return "MongoDB"
	}
	return "Postgres"
}
