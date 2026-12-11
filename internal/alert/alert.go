// Package alert tells people when something needs them: a deploy failed,
// a backup failed, the disk is filling up. Alerts go to an ntfy topic
// and/or a webhook that takes JSON.
package alert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"passify/internal/store"
)

const keyConfig = "alerts"

// Config says where alerts go and what raises one.
type Config struct {
	// NtfyURL is a topic URL, e.g. https://ntfy.example.com/passify.
	NtfyURL   string `json:"ntfyUrl,omitempty"`
	NtfyToken string `json:"ntfyToken,omitempty"` // access token for a protected topic
	// WebhookURL receives {"title","message","severity","kind","at",...}
	// as JSON, and also as "text" for Slack-compatible receivers.
	WebhookURL string `json:"webhookUrl,omitempty"`
	// FailedOperations alerts on failed deploys, rollbacks and restarts.
	FailedOperations bool `json:"failedOperations"`
	// DiskFreePercent alerts when free space on the data or Docker disk
	// drops below this; 0 turns it off.
	DiskFreePercent int `json:"diskFreePercent"`
}

// DefaultConfig: failed operations and under 10 % free disk.
func DefaultConfig() Config { return Config{FailedOperations: true, DiskFreePercent: 10} }

// Configured reports whether any destination is set.
func (c Config) Configured() bool { return c.NtfyURL != "" || c.WebhookURL != "" }

// Alert is one message.
type Alert struct {
	Kind     string `json:"kind"`     // operation_failed, backup_failed, disk_low, test
	Severity string `json:"severity"` // warning, critical, info
	Title    string `json:"title"`
	Message  string `json:"message"`
	Link     string `json:"link,omitempty"`
}

// Notifier sends alerts.
type Notifier struct {
	st   *store.Store
	log  *slog.Logger
	http *http.Client

	mu   sync.Mutex
	last map[string]time.Time // dedup key → last sent
	// recent keeps the latest alerts for the panel.
	recent []Sent
}

// Sent is an alert as it went out.
type Sent struct {
	Alert
	At    time.Time `json:"at"`
	Error string    `json:"error,omitempty"`
}

func New(st *store.Store, log *slog.Logger) *Notifier {
	return &Notifier{st: st, log: log, http: &http.Client{Timeout: 15 * time.Second}, last: map[string]time.Time{}}
}

func (n *Notifier) Config(ctx context.Context) (Config, error) {
	b, err := n.st.Setting(ctx, keyConfig)
	if errors.Is(err, store.ErrNotFound) {
		return DefaultConfig(), nil
	}
	if err != nil {
		return Config{}, err
	}
	c := DefaultConfig()
	return c, json.Unmarshal(b, &c)
}

// SetConfig saves c. A blank ntfy token keeps the stored one when the
// topic stays the same.
func (n *Notifier) SetConfig(ctx context.Context, c Config) (Config, error) {
	c.NtfyURL = strings.TrimSpace(c.NtfyURL)
	c.WebhookURL = strings.TrimSpace(c.WebhookURL)
	c.NtfyToken = strings.TrimSpace(c.NtfyToken)
	for _, u := range []string{c.NtfyURL, c.WebhookURL} {
		if u == "" {
			continue
		}
		p, err := url.Parse(u)
		if err != nil || p.Host == "" || (p.Scheme != "https" && p.Scheme != "http") {
			return c, fmt.Errorf("%q is not an http(s) URL", u)
		}
	}
	if c.DiskFreePercent < 0 || c.DiskFreePercent > 90 {
		return c, errors.New("disk threshold must be between 0 and 90 %")
	}
	if c.NtfyToken == "" && c.NtfyURL != "" {
		if old, err := n.Config(ctx); err == nil && old.NtfyURL == c.NtfyURL {
			c.NtfyToken = old.NtfyToken
		}
	}
	b, _ := json.Marshal(c)
	return c, n.st.SetSetting(ctx, keyConfig, b)
}

// Recent is the latest alerts, newest first.
func (n *Notifier) Recent() []Sent {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]Sent(nil), n.recent...)
}

// Send delivers a to every destination. dedup, when set, keeps the same
// alert from going out more than once per window.
func (n *Notifier) Send(ctx context.Context, a Alert, dedup string, window time.Duration) error {
	if dedup != "" {
		n.mu.Lock()
		if t, ok := n.last[dedup]; ok && time.Since(t) < window {
			n.mu.Unlock()
			return nil
		}
		n.last[dedup] = time.Now()
		n.mu.Unlock()
	}
	cfg, err := n.Config(ctx)
	if err != nil {
		return err
	}
	return n.deliver(ctx, cfg, a)
}

func (n *Notifier) deliver(ctx context.Context, cfg Config, a Alert) error {
	var errs []error
	if !cfg.Configured() {
		errs = append(errs, errors.New("no alert destination is set"))
	}
	if cfg.NtfyURL != "" {
		if err := n.ntfy(ctx, cfg, a); err != nil {
			errs = append(errs, fmt.Errorf("ntfy: %w", err))
		}
	}
	if cfg.WebhookURL != "" {
		if err := n.webhook(ctx, cfg, a); err != nil {
			errs = append(errs, fmt.Errorf("webhook: %w", err))
		}
	}
	err := errors.Join(errs...)
	s := Sent{Alert: a, At: time.Now().UTC()}
	if err != nil {
		s.Error = err.Error()
		if cfg.Configured() {
			n.log.Warn("alert not delivered", "title", a.Title, "err", err)
		}
	}
	n.log.Info("alert", "kind", a.Kind, "title", a.Title)
	n.mu.Lock()
	n.recent = append([]Sent{s}, n.recent...)
	if len(n.recent) > 30 {
		n.recent = n.recent[:30]
	}
	n.mu.Unlock()
	return err
}

// Test sends a test alert to cfg's destinations.
func (n *Notifier) Test(ctx context.Context, cfg Config) error {
	if !cfg.Configured() {
		return errors.New("set an ntfy topic or a webhook first")
	}
	return n.deliver(ctx, cfg, Alert{Kind: "test", Severity: "info", Title: "Passify test alert", Message: "Alerts from this server reach you."})
}

func (n *Notifier) ntfy(ctx context.Context, cfg Config, a Alert) error {
	req, err := http.NewRequestWithContext(ctx, "POST", cfg.NtfyURL, strings.NewReader(a.Message))
	if err != nil {
		return err
	}
	// ntfy headers must be ASCII-safe; it decodes RFC 2047 for UTF-8.
	req.Header.Set("Title", encodeHeader(a.Title))
	prio, tag := "default", "information_source"
	switch a.Severity {
	case "critical":
		prio, tag = "urgent", "rotating_light"
	case "warning":
		prio, tag = "high", "warning"
	}
	req.Header.Set("Priority", prio)
	req.Header.Set("Tags", tag+",passify")
	if a.Link != "" {
		req.Header.Set("Click", a.Link)
	}
	if cfg.NtfyToken != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.NtfyToken)
	}
	return n.do(req)
}

func (n *Notifier) webhook(ctx context.Context, cfg Config, a Alert) error {
	body := map[string]any{
		"kind": a.Kind, "severity": a.Severity, "title": a.Title, "message": a.Message,
		"link": a.Link, "at": time.Now().UTC(), "text": a.Title + "\n" + a.Message,
	}
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, "POST", cfg.WebhookURL, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return n.do(req)
}

func (n *Notifier) do(req *http.Request) error {
	res, err := n.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 300))
		return fmt.Errorf("HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

func encodeHeader(s string) string {
	for _, r := range s {
		if r > 126 || r < 32 {
			return "=?UTF-8?B?" + b64(s) + "?="
		}
	}
	return s
}
