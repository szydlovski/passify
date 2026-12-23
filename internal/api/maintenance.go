package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"passify/internal/alert"
	"passify/internal/mcp"
)

type smtpView struct {
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Username    string `json:"username"`
	Security    string `json:"security"`
	HasPassword bool   `json:"hasPassword"`
}

type emailView struct {
	Provider        string    `json:"provider"`
	From            string    `json:"from"`
	To              []string  `json:"to"`
	SMTP            *smtpView `json:"smtp,omitempty"`
	HasResendAPIKey bool      `json:"hasResendApiKey"`
}

type deviceView struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Service string `json:"service"` // the push service's host
	// EndpointHash lets a browser find itself in the list without the
	// endpoint being shown: hex SHA-256 of the endpoint, first 16 chars.
	EndpointHash string    `json:"endpointHash"`
	CreatedAt    time.Time `json:"createdAt"`
	LastSentAt   time.Time `json:"lastSentAt,omitzero"`
	LastError    string    `json:"lastError,omitempty"`
}

type alertsView struct {
	PushPublicKey    string       `json:"pushPublicKey"`
	Devices          []deviceView `json:"devices"`
	Email            *emailView   `json:"email,omitempty"`
	WebhookURL       string       `json:"webhookUrl"`
	FailedOperations bool         `json:"failedOperations"`
	DiskFreePercent  int          `json:"diskFreePercent"`
	CPUPercent       int          `json:"cpuPercent"`
	MemoryPercent    int          `json:"memoryPercent"`
	Restarts         bool         `json:"restarts"`
	channelsView
	Recent []alert.Sent `json:"recent"`
}

func (s *Server) alertsOff() error {
	if s.alerts == nil {
		return errf(503, "alerts_unavailable", "", "notifications are not available on this server")
	}
	return nil
}

func (s *Server) alertsView(ctx context.Context, c alert.Config) (alertsView, error) {
	recent := s.alerts.Recent()
	if recent == nil {
		recent = []alert.Sent{}
	}
	key, err := s.alerts.PublicKey(ctx)
	if err != nil {
		return alertsView{}, err
	}
	ds, err := s.alerts.Devices(ctx)
	if err != nil {
		return alertsView{}, err
	}
	v := alertsView{PushPublicKey: key, Devices: []deviceView{}, WebhookURL: c.WebhookURL,
		FailedOperations: c.FailedOperations, DiskFreePercent: c.DiskFreePercent, CPUPercent: c.CPUPercent,
		MemoryPercent: c.MemoryPercent, Restarts: c.Restarts, channelsView: viewChannels(c.Channels), Recent: recent}
	for _, d := range ds {
		host := d.Endpoint
		if u, err := url.Parse(d.Endpoint); err == nil {
			host = u.Host
		}
		sum := sha256.Sum256([]byte(d.Endpoint))
		v.Devices = append(v.Devices, deviceView{ID: d.ID, Label: d.Label, Service: host, EndpointHash: hex.EncodeToString(sum[:])[:16], CreatedAt: d.CreatedAt, LastSentAt: d.LastSentAt, LastError: d.LastError})
	}
	if e := c.Email; e != nil {
		v.Email = &emailView{Provider: e.Provider, From: e.From, To: e.To, HasResendAPIKey: e.ResendAPIKey != ""}
		if e.SMTP != nil {
			v.Email.SMTP = &smtpView{Host: e.SMTP.Host, Port: e.SMTP.Port, Username: e.SMTP.Username, Security: e.SMTP.Security, HasPassword: e.SMTP.Password != ""}
		}
	}
	return v, nil
}

func (s *Server) writeAlerts(w http.ResponseWriter, r *http.Request, c alert.Config) error {
	v, err := s.alertsView(r.Context(), c)
	if err != nil {
		return err
	}
	writeJSON(w, 200, v)
	return nil
}

// getAlerts: GET /api/v1/system/alerts
func (s *Server) getAlerts(w http.ResponseWriter, r *http.Request) error {
	if err := s.alertsOff(); err != nil {
		return err
	}
	c, err := s.alerts.Config(r.Context())
	if err != nil {
		return err
	}
	return s.writeAlerts(w, r, c)
}

// putAlerts: PUT /api/v1/system/alerts {"email","webhookUrl",
// "failedOperations","diskFreePercent","cpuPercent","memoryPercent","restarts",
// "discordUrl","telegram","serverOffline","certificates"}. Blank secrets keep
// the stored ones; "email": null and "telegram": null turn them off.
func (s *Server) putAlerts(w http.ResponseWriter, r *http.Request) error {
	if err := s.alertsOff(); err != nil {
		return err
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return err
	}
	var req alert.Config
	if err := readJSON(&http.Request{Body: io.NopCloser(bytes.NewReader(body))}, &req); err != nil {
		return err
	}
	// Rules a client doesn't send (an older panel or agent) keep their values.
	var sent map[string]json.RawMessage
	_ = json.Unmarshal(body, &sent)
	if cur, err := s.alerts.Config(r.Context()); err == nil {
		if _, ok := sent["cpuPercent"]; !ok {
			req.CPUPercent = cur.CPUPercent
		}
		if _, ok := sent["memoryPercent"]; !ok {
			req.MemoryPercent = cur.MemoryPercent
		}
		if _, ok := sent["restarts"]; !ok {
			req.Restarts = cur.Restarts
		}
		if req.WebhookURL == mcp.Hidden {
			req.WebhookURL = cur.WebhookURL
		}
		if req.DiscordURL == mcp.Hidden {
			req.DiscordURL = cur.DiscordURL
		}
		keepChannels(sent, cur.Channels, &req.Channels)
	}
	c, err := s.alerts.SetConfig(r.Context(), req)
	if err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	s.log.Info("notification settings saved", "by", actor(r), "email", c.Email != nil, "webhook", c.WebhookURL != "")
	return s.writeAlerts(w, r, c)
}

// testAlert sends a test notification with the saved settings:
// POST /api/v1/system/alerts/test {"channel"?: push|email|webhook|
// discord|telegram, "device"?: id}. Every destination's result comes back.
func (s *Server) testAlert(w http.ResponseWriter, r *http.Request) error {
	if err := s.alertsOff(); err != nil {
		return err
	}
	var only alert.Only
	if r.ContentLength != 0 {
		if err := readJSON(r, &only); err != nil {
			return err
		}
	}
	res, err := s.alerts.Test(r.Context(), only, actor(r))
	if res == nil {
		res = []alert.Result{}
	}
	if err != nil && len(res) == 0 {
		return errf(400, "nowhere", "turn on notifications on this device, or set up email, Discord, Telegram or a webhook", "%s", err)
	}
	ok := 0
	for _, x := range res {
		if x.OK {
			ok++
		}
	}
	writeJSON(w, 200, map[string]any{"results": res, "delivered": ok, "failed": len(res) - ok})
	return nil
}

// subscribePush adds this browser to the devices that get notifications:
// POST /api/v1/system/alerts/devices {"endpoint","keys":{"p256dh","auth"},"label"}
// (a PushSubscription's JSON plus a label).
func (s *Server) subscribePush(w http.ResponseWriter, r *http.Request) error {
	if err := s.alertsOff(); err != nil {
		return err
	}
	var req struct {
		Endpoint string `json:"endpoint"`
		Keys     struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
		// Browsers send their PushSubscription as is; it may expire.
		ExpirationTime *float64 `json:"expirationTime"`
		Label          string   `json:"label"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	label := req.Label
	if label == "" {
		label = deviceLabel(r.UserAgent())
	}
	d, err := s.alerts.Subscribe(r.Context(), alert.Device{Endpoint: req.Endpoint, P256dh: req.Keys.P256dh, Auth: req.Keys.Auth, Label: label})
	if err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	s.log.Info("device subscribed to notifications", "device", d.Label, "by", actor(r))
	writeJSON(w, 201, deviceView{ID: d.ID, Label: d.Label, CreatedAt: d.CreatedAt})
	return nil
}

// unsubscribePush: DELETE /api/v1/system/alerts/devices/{id}
func (s *Server) unsubscribePush(w http.ResponseWriter, r *http.Request) error {
	if err := s.alertsOff(); err != nil {
		return err
	}
	if err := s.alerts.Unsubscribe(r.Context(), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(204)
	return nil
}

// deviceLabel names a browser from its user agent: "Chrome on Android".
func deviceLabel(ua string) string {
	osName := "a computer"
	for _, o := range [][2]string{{"iPhone", "iPhone"}, {"iPad", "iPad"}, {"Android", "Android"}, {"Windows", "Windows"}, {"Mac OS X", "Mac"}, {"Macintosh", "Mac"}, {"CrOS", "ChromeOS"}, {"Linux", "Linux"}} {
		if strings.Contains(ua, o[0]) {
			osName = o[1]
			break
		}
	}
	b := "Browser"
	switch {
	case strings.Contains(ua, "Edg/"):
		b = "Edge"
	case strings.Contains(ua, "Firefox/"), strings.Contains(ua, "FxiOS/"):
		b = "Firefox"
	case strings.Contains(ua, "Chrome/"), strings.Contains(ua, "CriOS/"):
		b = "Chrome"
	case strings.Contains(ua, "Safari/"):
		b = "Safari"
	}
	return b + " on " + osName
}

// pruneImages removes old built images and stale build cache:
// POST /api/v1/system/prune
func (s *Server) pruneImages(w http.ResponseWriter, r *http.Request) error {
	rep, err := s.eng.PruneImages(r.Context(), KeepImages)
	if err != nil {
		return err
	}
	s.log.Info("image cleanup", "by", actor(r), "removed", len(rep.ImagesRemoved))
	writeJSON(w, 200, rep)
	return nil
}

// KeepImages is how many recent built images per service cleanup keeps
// besides the one running.
const KeepImages = 2
