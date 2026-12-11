package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Config is what "passify login" saves: one entry per server, and which one
// commands use by default. It holds tokens, so it is written 0600.
type Config struct {
	Current string             `json:"current"`
	Servers map[string]*Server `json:"servers"`
}

// Server is one Passify a person signed in to.
type Server struct {
	URL      string    `json:"url"`
	ClientID string    `json:"clientId,omitempty"` // OAuth app registration
	Access   string    `json:"accessToken,omitempty"`
	Refresh  string    `json:"refreshToken,omitempty"`
	Expires  time.Time `json:"expires,omitzero"`
	Token    string    `json:"apiToken,omitempty"` // instead of OAuth: the server's API token
	TokenURL string    `json:"tokenEndpoint,omitempty"`
}

func configPath() (string, error) {
	if p := os.Getenv("PASSIFY_CONFIG"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "passify", "config.json"), nil
}

func loadConfig() (*Config, error) {
	c := &Config{Servers: map[string]*Server{}}
	p, err := configPath()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, err
	}
	if c.Servers == nil {
		c.Servers = map[string]*Server{}
	}
	return c, nil
}

func (c *Config) save() error {
	p, err := configPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// normalizeURL turns "passify.example.com" into "https://passify.example.com".
func normalizeURL(u string) string {
	u = strings.TrimRight(strings.TrimSpace(u), "/")
	if u != "" && !strings.Contains(u, "://") {
		if strings.HasPrefix(u, "localhost") || strings.HasPrefix(u, "127.0.0.1") {
			u = "http://" + u
		} else {
			u = "https://" + u
		}
	}
	return u
}
