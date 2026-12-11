// Package logs is the log history integration. Passify stores no logs: the
// panel reads recent output straight from Docker. For history across
// restarts and deploys, Vector reads the same Docker logs and ships them to
// VictoriaLogs (run by Passify, or one you already have) or to Loki, and the
// panel searches them there.
package logs

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Stores.
const (
	VictoriaLogs = "victorialogs"
	Loki         = "loki"
)

// Images Passify runs for the integration.
const (
	VectorImage       = "timberio/vector:0.63.0-alpine"
	VictoriaLogsImage = "victoriametrics/victoria-logs:v1.56.0"
	// Project holds the integration's services, like any other project.
	Project = "logs"
)

// Config is the saved integration.
type Config struct {
	Store string `json:"store"` // victorialogs or loki
	// URL of a store you run elsewhere; empty means Passify runs
	// VictoriaLogs itself in the logs project.
	URL       string `json:"url,omitempty"`
	Retention string `json:"retention,omitempty"` // managed VictoriaLogs, e.g. "30d"
	// Optional credentials for an external store.
	User     string `json:"user,omitempty"`
	Password string `json:"password,omitempty"`
}

var retentionRe = regexp.MustCompile(`^[1-9][0-9]{0,3}[dw]$`)

// Normalize fills defaults and checks the config.
func (c *Config) Normalize() error {
	if c.Store == "" {
		c.Store = VictoriaLogs
	}
	c.URL = strings.TrimSuffix(strings.TrimSpace(c.URL), "/")
	switch {
	case c.Store != VictoriaLogs && c.Store != Loki:
		return errors.New(`store must be "victorialogs" or "loki"`)
	case c.Store == Loki && c.URL == "":
		return errors.New("Loki needs the URL of your Loki server; Passify only runs VictoriaLogs itself")
	}
	if c.URL != "" {
		u, err := url.Parse(c.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("the URL must look like https://logs.example.com")
		}
		c.Retention = ""
	} else {
		if c.Retention == "" {
			c.Retention = "30d"
		}
		if !retentionRe.MatchString(c.Retention) {
			return errors.New(`retention is days or weeks, like "30d" or "8w"`)
		}
		c.User, c.Password = "", ""
	}
	return nil
}

// Managed reports whether Passify runs the store itself.
func (c Config) Managed() bool { return c.URL == "" }

// VectorConfig is Vector's configuration: every Passify container's
// output, with its service, project and environment, shipped to the store.
// storeURL is where Vector reaches the store.
func VectorConfig(c Config, storeURL string) string {
	var b strings.Builder
	b.WriteString(`# Written by Passify. Edits are replaced when log history is set up again.
data_dir: /var/lib/vector
api:
  enabled: false
sources:
  docker:
    type: docker_logs
    include_labels: ["dev.passify.managed=true"]
transforms:
  passify:
    type: remap
    inputs: [docker]
    source: |
      .service = .label."dev.passify.service"
      .project = .label."dev.passify.project"
      .environment = .label."dev.passify.environment"
      .part = .label."com.docker.compose.service"
      del(.label)
      del(.source_type)
sinks:
`)
	q := func(s string) string { j, _ := json.Marshal(s); return string(j) }
	auth := ""
	if c.User != "" {
		auth = "    auth:\n      strategy: basic\n      user: " + q(c.User) + "\n      password: " + q(c.Password) + "\n"
	}
	switch c.Store {
	case Loki:
		b.WriteString("  store:\n    type: loki\n    inputs: [passify]\n    endpoint: " + q(storeURL) + "\n" + auth +
			"    encoding:\n      codec: json\n    out_of_order_action: accept\n    labels:\n" +
			"      service: \"{{ service }}\"\n      project: \"{{ project }}\"\n      environment: \"{{ environment }}\"\n")
	default:
		b.WriteString("  store:\n    type: elasticsearch\n    inputs: [passify]\n    endpoints: [" + q(storeURL+"/insert/elasticsearch/") + "]\n" + auth +
			"    mode: bulk\n    api_version: v8\n    compression: gzip\n    healthcheck:\n      enabled: false\n" +
			"    request:\n      headers:\n        VL-Msg-Field: message\n        VL-Time-Field: timestamp\n        VL-Stream-Fields: service,container_name\n")
	}
	return b.String()
}

// Line is one log line from the store.
type Line struct {
	Time      time.Time `json:"time"`
	Stream    string    `json:"stream,omitempty"` // stdout or stderr
	Container string    `json:"container,omitempty"`
	Part      string    `json:"part,omitempty"` // compose service
	Message   string    `json:"message"`
}

// Query asks for lines of one service.
type Query struct {
	Service string
	Text    string        // plain text the line must contain; empty = all
	Since   time.Duration // how far back
	Limit   int
}

// Search reads matching lines, newest first, from the store at base.
func Search(ctx context.Context, c Config, base string, q Query) ([]Line, error) {
	if q.Limit <= 0 || q.Limit > 2000 {
		q.Limit = 500
	}
	if q.Since <= 0 {
		q.Since = 24 * time.Hour
	}
	if c.Store == Loki {
		return searchLoki(ctx, c, base, q)
	}
	return searchVL(ctx, c, base, q)
}

func get(ctx context.Context, c Config, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	if c.User != "" {
		req.SetBasicAuth(c.User, c.Password)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
		res.Body.Close()
		return nil, fmt.Errorf("the log store answered %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	return res, nil
}

// logsqlString quotes s as a LogsQL string.
func logsqlString(s string) string {
	j, _ := json.Marshal(s)
	return string(j)
}

func searchVL(ctx context.Context, c Config, base string, q Query) ([]Line, error) {
	query := "_time:" + strconv.Itoa(int(q.Since.Seconds())) + "s service:=" + logsqlString(q.Service)
	if t := strings.TrimSpace(q.Text); t != "" {
		query += " _msg:" + logsqlString(t)
	}
	query += " | sort by (_time) desc | limit " + strconv.Itoa(q.Limit)
	res, err := get(ctx, c, base+"/select/logsql/query?"+url.Values{"query": {query}}.Encode())
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	out := []Line{}
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		var row map[string]string
		if json.Unmarshal(sc.Bytes(), &row) != nil {
			continue
		}
		t, _ := time.Parse(time.RFC3339Nano, row["_time"])
		out = append(out, Line{Time: t, Stream: row["stream"], Container: row["container_name"], Part: row["part"], Message: row["_msg"]})
	}
	return out, sc.Err()
}

// lokiString quotes s for LogQL.
func lokiString(s string) string { return logsqlString(s) }

func searchLoki(ctx context.Context, c Config, base string, q Query) ([]Line, error) {
	query := "{service=" + lokiString(q.Service) + "}"
	if t := strings.TrimSpace(q.Text); t != "" {
		query += " |= " + lokiString(t)
	}
	now := time.Now()
	v := url.Values{"query": {query}, "limit": {strconv.Itoa(q.Limit)}, "direction": {"backward"},
		"start": {strconv.FormatInt(now.Add(-q.Since).UnixNano(), 10)}, "end": {strconv.FormatInt(now.UnixNano(), 10)}}
	res, err := get(ctx, c, base+"/loki/api/v1/query_range?"+v.Encode())
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var body struct {
		Data struct {
			Result []struct {
				Values [][2]string `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("the log store's answer: %w", err)
	}
	out := []Line{}
	for _, r := range body.Data.Result {
		for _, v := range r.Values {
			ns, _ := strconv.ParseInt(v[0], 10, 64)
			l := Line{Time: time.Unix(0, ns).UTC(), Message: v[1]}
			var ev struct {
				Message   string `json:"message"`
				Stream    string `json:"stream"`
				Container string `json:"container_name"`
				Part      string `json:"part"`
			}
			if json.Unmarshal([]byte(v[1]), &ev) == nil && ev.Message != "" {
				l.Message, l.Stream, l.Container, l.Part = ev.Message, ev.Stream, ev.Container, ev.Part
			}
			out = append(out, l)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	if len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}
