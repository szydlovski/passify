// Package alert tells people when something needs them: a deploy failed,
// a backup failed, the disk is filling up. Alerts go to the devices that
// turned on notifications in the panel (Web Push), to email (SMTP or
// Resend), Discord, Telegram and/or a webhook that takes JSON.
package alert

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"passify/internal/store"
)

const keyConfig = "alerts"

// Config says where alerts go (besides subscribed devices) and what
// raises one.
type Config struct {
	// Email sends alerts by email; nil is off.
	Email *EmailConfig `json:"email,omitempty"`
	// WebhookURL receives {"title","message","severity","kind","at",...}
	// as JSON, and also as "text" for Slack-compatible receivers.
	WebhookURL string `json:"webhookUrl,omitempty"`
	// FailedOperations alerts on failed deploys, rollbacks and restarts.
	FailedOperations bool `json:"failedOperations"`
	// DiskFreePercent alerts when free space on the data or Docker disk
	// drops below this; 0 turns it off.
	DiskFreePercent int `json:"diskFreePercent"`
	// CPUPercent and MemoryPercent alert when the server's 5-minute average
	// reaches them; 0 turns them off.
	CPUPercent    int `json:"cpuPercent"`
	MemoryPercent int `json:"memoryPercent"`
	// Restarts alerts when a service's container keeps restarting.
	Restarts bool `json:"restarts"`
	Channels
}

// DefaultConfig: failed operations, under 10 % free disk, 90 % CPU or
// memory, and restarting containers.
func DefaultConfig() Config {
	return Config{FailedOperations: true, DiskFreePercent: 10, CPUPercent: 90, MemoryPercent: 90, Restarts: true}
}

// Alert is one message.
type Alert struct {
	Kind     string `json:"kind"`     // operation_failed, backup_failed, disk_low, test
	Severity string `json:"severity"` // warning, critical, info
	Title    string `json:"title"`
	Message  string `json:"message"`
	Link     string `json:"link,omitempty"`
	// Instance is the Passify instance's name, so alerts from several
	// instances can be told apart; filled in when sent.
	Instance string `json:"instance,omitempty"`
}

// Result is how one destination took an alert.
type Result struct {
	Channel string `json:"channel"` // push, email, webhook, discord, telegram
	Target  string `json:"target"`  // device label, recipients, URL host
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
}

// Notifier sends alerts.
type Notifier struct {
	st   *store.Store
	log  *slog.Logger
	http *http.Client
	// PanelURL is the panel's public URL ("" if none): the link in
	// alerts and the contact in push requests.
	PanelURL func() string
	// Instance is the instance's name ("Passify" until it is renamed).
	Instance func() string
	// resendURL is Resend's API, swapped in tests.
	resendURL string
	// telegramURL is Telegram's bot API, and now the clock, for tests.
	telegramURL string
	now         func() time.Time

	mu   sync.Mutex
	last map[string]time.Time // dedup key → last sent
	// recent keeps the latest alerts for the panel.
	recent []Sent
	pushMu sync.Mutex // device list read-modify-write

	probMu   sync.Mutex
	problems map[string]Problem // see problem.go
}

// Sent is an alert as it went out.
type Sent struct {
	Alert
	At      time.Time `json:"at"`
	Results []Result  `json:"results"`
	Error   string    `json:"error,omitempty"`
}

func New(st *store.Store, log *slog.Logger) *Notifier {
	return &Notifier{st: st, log: log, http: &http.Client{Timeout: 20 * time.Second}, last: map[string]time.Time{},
		PanelURL: func() string { return "" }, Instance: func() string { return "Passify" }, resendURL: "https://api.resend.com/emails",
		telegramURL: "https://api.telegram.org", now: time.Now}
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

// SetConfig saves c. Blank email secrets (SMTP password, Resend API key)
// keep the stored ones.
func (n *Notifier) SetConfig(ctx context.Context, c Config) (Config, error) {
	c.WebhookURL = strings.TrimSpace(c.WebhookURL)
	if c.WebhookURL != "" {
		p, err := url.Parse(c.WebhookURL)
		if err != nil || p.Host == "" || (p.Scheme != "https" && p.Scheme != "http") {
			return c, fmt.Errorf("%q is not an http(s) URL", c.WebhookURL)
		}
	}
	if c.DiskFreePercent < 0 || c.DiskFreePercent > 90 {
		return c, errors.New("disk threshold must be between 0 and 90 %")
	}
	for _, v := range []int{c.CPUPercent, c.MemoryPercent} {
		if v != 0 && (v < 20 || v > 100) {
			return c, errors.New("CPU and memory thresholds must be between 20 and 100 %, or 0 for off")
		}
	}
	old, _ := n.Config(ctx)
	if c.Email != nil {
		if err := c.Email.prepare(old.Email); err != nil {
			return c, err
		}
	}
	if err := c.Channels.prepare(old.Channels); err != nil {
		return c, err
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
	_, err := n.deliver(ctx, a, Only{})
	return err
}

// Only narrows a delivery: one channel, or one device.
type Only struct {
	Channel string `json:"channel,omitempty"` // push, email, webhook, discord, telegram; "" is all
	Device  string `json:"device,omitempty"`  // a push device id
}

func (o Only) wants(ch string) bool { return o.Channel == "" || o.Channel == ch }

func (n *Notifier) deliver(ctx context.Context, a Alert, only Only) ([]Result, error) {
	if a.Link == "" {
		a.Link = n.PanelURL()
	}
	if a.Instance == "" {
		a.Instance = n.Instance()
	}
	cfg, err := n.Config(ctx)
	if err != nil {
		return nil, err
	}
	var results []Result
	if only.wants("push") {
		results = append(results, n.pushAll(ctx, a, only.Device)...)
	}
	if only.wants("email") && cfg.Email != nil && only.Device == "" {
		r := Result{Channel: "email", Target: strings.Join(cfg.Email.To, ", ")}
		if err := n.email(ctx, *cfg.Email, a); err != nil {
			r.Error = err.Error()
		} else {
			r.OK = true
		}
		results = append(results, r)
	}
	if only.wants("webhook") && cfg.WebhookURL != "" && only.Device == "" {
		r := Result{Channel: "webhook", Target: hostOf(cfg.WebhookURL)}
		if err := n.webhook(ctx, cfg.WebhookURL, a); err != nil {
			r.Error = err.Error()
		} else {
			r.OK = true
		}
		results = append(results, r)
	}
	results = append(results, n.chats(ctx, cfg, a, only)...)
	var errs []error
	if len(results) == 0 {
		errs = append(errs, errors.New("nowhere to send it: turn on notifications on a device, or set up email, Discord, Telegram or a webhook"))
	}
	for _, r := range results {
		if !r.OK {
			errs = append(errs, fmt.Errorf("%s %s: %s", r.Channel, r.Target, r.Error))
		}
	}
	err = errors.Join(errs...)
	s := Sent{Alert: a, At: time.Now().UTC(), Results: results}
	if s.Results == nil {
		s.Results = []Result{}
	}
	if err != nil {
		s.Error = err.Error()
		if len(results) > 0 {
			n.log.Warn("alert not delivered everywhere", "title", a.Title, "err", err)
		}
	}
	n.log.Info("alert", "kind", a.Kind, "title", a.Title, "destinations", len(results))
	n.mu.Lock()
	if len(results) == 0 { // tried again until there is somewhere to send it
		n.recent = slices.DeleteFunc(n.recent, func(x Sent) bool { return len(x.Results) == 0 && x.Kind == a.Kind && x.Title == a.Title })
	}
	n.recent = append([]Sent{s}, n.recent...)
	if len(n.recent) > 30 {
		n.recent = n.recent[:30]
	}
	n.mu.Unlock()
	return results, err
}

// Test sends a test alert, to every destination or only one. Every
// destination's result comes back, also when some fail.
func (n *Notifier) Test(ctx context.Context, only Only, by string) ([]Result, error) {
	msg := "Notifications from this server reach you."
	if by != "" {
		msg = "Sent by " + by + " from the panel. Notifications from this server reach you."
	}
	return n.deliver(ctx, Alert{Kind: "test", Severity: "info", Title: "Passify test notification", Message: msg}, only)
}

func (n *Notifier) webhook(ctx context.Context, u string, a Alert) error {
	body := map[string]any{
		"kind": a.Kind, "severity": a.Severity, "title": a.Title, "message": a.Message,
		"link": a.Link, "instance": a.Instance, "at": time.Now().UTC(), "text": a.Title + "\n" + a.Message,
	}
	return n.postJSON(ctx, u, body)
}

// do sends req; a non-2xx answer is an error carrying the status.
func (n *Notifier) do(req *http.Request) (int, error) {
	res, err := n.http.Do(req)
	if err != nil {
		return 0, withoutURL(err)
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 300))
		return res.StatusCode, fmt.Errorf("HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(msg)))
	}
	return res.StatusCode, nil
}

func hostOf(u string) string {
	if p, err := url.Parse(u); err == nil && p.Host != "" {
		return p.Host
	}
	return u
}

func validAddress(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address != ""
}
