package alert

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"passify/internal/store"
)

// Web Push: browsers that turned on notifications in the panel hand us a
// push service endpoint (Google's, Mozilla's, Apple's) and keys. Alerts
// are encrypted for that browser (RFC 8291) and posted to its endpoint
// with a VAPID signature (RFC 8292), so no third-party account is needed.

const (
	keyVAPID   = "alerts.vapid"
	keyDevices = "alerts.devices"
	maxDevices = 50
)

// Device is a browser that receives notifications.
type Device struct {
	ID         string    `json:"id"`
	Label      string    `json:"label"` // from its user agent, or a name
	Endpoint   string    `json:"endpoint"`
	P256dh     string    `json:"p256dh"` // base64url
	Auth       string    `json:"auth"`   // base64url
	CreatedAt  time.Time `json:"createdAt"`
	LastSentAt time.Time `json:"lastSentAt,omitzero"`
	LastError  string    `json:"lastError,omitempty"`
}

var b64u = base64.RawURLEncoding

func decodeB64u(s string) ([]byte, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "=")
	s = strings.NewReplacer("+", "-", "/", "_").Replace(s)
	return b64u.DecodeString(s)
}

// vapidKey loads, or makes once, the server's push signing key.
func (n *Notifier) vapidKey(ctx context.Context) (*ecdsa.PrivateKey, error) {
	b, err := n.st.Setting(ctx, keyVAPID)
	if err == nil {
		var v struct {
			D string `json:"d"`
		}
		if err := json.Unmarshal(b, &v); err != nil {
			return nil, err
		}
		d, err := decodeB64u(v.D)
		if err != nil {
			return nil, err
		}
		return ecdsa.ParseRawPrivateKey(elliptic.P256(), d)
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	raw, err := k.Bytes()
	if err != nil {
		return nil, err
	}
	b, _ = json.Marshal(map[string]string{"d": b64u.EncodeToString(raw)})
	return k, n.st.SetSetting(ctx, keyVAPID, b)
}

// PublicKey is the key browsers subscribe with (applicationServerKey),
// base64url.
func (n *Notifier) PublicKey(ctx context.Context) (string, error) {
	k, err := n.vapidKey(ctx)
	if err != nil {
		return "", err
	}
	pub, err := k.PublicKey.Bytes()
	if err != nil {
		return "", err
	}
	return b64u.EncodeToString(pub), nil
}

func (n *Notifier) devices(ctx context.Context) ([]Device, error) {
	out := []Device{}
	b, err := n.st.Setting(ctx, keyDevices)
	if errors.Is(err, store.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	return out, json.Unmarshal(b, &out)
}

func (n *Notifier) saveDevices(ctx context.Context, ds []Device) error {
	b, _ := json.Marshal(ds)
	return n.st.SetSetting(ctx, keyDevices, b)
}

// Devices lists the browsers that receive notifications.
func (n *Notifier) Devices(ctx context.Context) ([]Device, error) {
	n.pushMu.Lock()
	defer n.pushMu.Unlock()
	return n.devices(ctx)
}

// Subscribe adds (or refreshes) a browser's push subscription.
func (n *Notifier) Subscribe(ctx context.Context, d Device) (Device, error) {
	u, err := url.Parse(d.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return d, errors.New("the endpoint must be an https URL")
	}
	pub, err := decodeB64u(d.P256dh)
	if err != nil {
		return d, errors.New("p256dh is not base64url")
	}
	if _, err := ecdh.P256().NewPublicKey(pub); err != nil {
		return d, errors.New("p256dh is not a P-256 public key")
	}
	if auth, err := decodeB64u(d.Auth); err != nil || len(auth) != 16 {
		return d, errors.New("auth must be 16 bytes, base64url")
	}
	d.P256dh, d.Auth = b64u.EncodeToString(pub), strings.TrimRight(d.Auth, "=")
	d.Label = strings.TrimSpace(d.Label)
	if len(d.Label) > 80 {
		d.Label = d.Label[:80]
	}
	if d.Label == "" {
		d.Label = "A browser"
	}
	n.pushMu.Lock()
	defer n.pushMu.Unlock()
	ds, err := n.devices(ctx)
	if err != nil {
		return d, err
	}
	out := ds[:0]
	d.ID, d.CreatedAt = "dev_"+randomID(), time.Now().UTC()
	for _, o := range ds {
		if o.Endpoint == d.Endpoint {
			d.ID, d.CreatedAt = o.ID, o.CreatedAt // the same browser again
			continue
		}
		out = append(out, o)
	}
	out = append(out, d)
	if len(out) > maxDevices {
		return d, fmt.Errorf("at most %d devices; remove some first", maxDevices)
	}
	return d, n.saveDevices(ctx, out)
}

// Unsubscribe removes a device by id (or endpoint).
func (n *Notifier) Unsubscribe(ctx context.Context, id string) error {
	n.pushMu.Lock()
	defer n.pushMu.Unlock()
	ds, err := n.devices(ctx)
	if err != nil {
		return err
	}
	out := ds[:0]
	for _, d := range ds {
		if d.ID != id && d.Endpoint != id {
			out = append(out, d)
		}
	}
	if len(out) == len(ds) {
		return store.ErrNotFound
	}
	return n.saveDevices(ctx, out)
}

func randomID() string {
	b := make([]byte, 9)
	_, _ = rand.Read(b)
	return b64u.EncodeToString(b)
}

// pushAll sends a to every device (or the one named) and records how it
// went; devices whose subscription is gone are removed.
func (n *Notifier) pushAll(ctx context.Context, a Alert, only string) []Result {
	ds, err := n.Devices(ctx)
	if err != nil {
		return []Result{{Channel: "push", Error: err.Error()}}
	}
	if only != "" {
		found := false
		for _, d := range ds {
			if d.ID == only {
				ds, found = []Device{d}, true
				break
			}
		}
		if !found {
			return []Result{{Channel: "push", Target: only, Error: "no such device"}}
		}
	}
	if len(ds) == 0 {
		return nil
	}
	key, err := n.vapidKey(ctx)
	if err != nil {
		return []Result{{Channel: "push", Error: err.Error()}}
	}
	payload, _ := json.Marshal(map[string]string{
		"title": a.Title, "body": a.Message, "url": a.Link, "instance": a.Instance, "kind": a.Kind, "severity": a.Severity,
	})
	var results []Result
	sent := map[string]string{} // id → error ("" ok)
	var gone []string
	for _, d := range ds {
		r := Result{Channel: "push", Target: d.Label}
		status, err := n.push(ctx, key, d, payload, a.Severity)
		switch {
		case err == nil:
			r.OK = true
		case status == 404 || status == 410:
			r.Error = "this device turned notifications off; removed"
			gone = append(gone, d.ID)
		default:
			r.Error = err.Error()
		}
		sent[d.ID] = r.Error
		results = append(results, r)
	}
	n.pushMu.Lock()
	defer n.pushMu.Unlock()
	all, err := n.devices(ctx)
	if err == nil {
		out := all[:0]
		now := time.Now().UTC()
		for _, d := range all {
			if e, ok := sent[d.ID]; ok {
				if containsStr(gone, d.ID) {
					n.log.Info("push device removed", "device", d.Label)
					continue
				}
				d.LastSentAt, d.LastError = now, e
			}
			out = append(out, d)
		}
		_ = n.saveDevices(ctx, out)
	}
	return results
}

func containsStr(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// push delivers one encrypted message, returning the push service's status.
func (n *Notifier) push(ctx context.Context, key *ecdsa.PrivateKey, d Device, payload []byte, severity string) (int, error) {
	uaPub, err := decodeB64u(d.P256dh)
	if err != nil {
		return 0, err
	}
	auth, err := decodeB64u(d.Auth)
	if err != nil {
		return 0, err
	}
	body, err := encryptPush(payload, uaPub, auth, nil, nil)
	if err != nil {
		return 0, err
	}
	ep, err := url.Parse(d.Endpoint)
	if err != nil {
		return 0, err
	}
	jwt, err := vapidJWT(key, ep.Scheme+"://"+ep.Host, n.vapidSubject(), time.Now().Add(12*time.Hour))
	if err != nil {
		return 0, err
	}
	pub, _ := key.PublicKey.Bytes()
	req, err := http.NewRequestWithContext(ctx, "POST", d.Endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "vapid t="+jwt+", k="+b64u.EncodeToString(pub))
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", "86400")
	urgency := "normal"
	if severity == "critical" || severity == "warning" {
		urgency = "high"
	}
	req.Header.Set("Urgency", urgency)
	return n.do(req)
}

// vapidSubject is the contact push services see: the panel's URL, or the
// project's.
func (n *Notifier) vapidSubject() string {
	if u := n.PanelURL(); strings.HasPrefix(u, "https://") {
		return u
	}
	return "https://github.com/szydlovski/passify"
}

// vapidJWT is an ES256 JWT for the push service at aud (RFC 8292).
func vapidJWT(key *ecdsa.PrivateKey, aud, sub string, exp time.Time) (string, error) {
	h, _ := json.Marshal(map[string]string{"typ": "JWT", "alg": "ES256"})
	c, _ := json.Marshal(map[string]any{"aud": aud, "exp": exp.Unix(), "sub": sub})
	signing := b64u.EncodeToString(h) + "." + b64u.EncodeToString(c)
	sum := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signing + "." + b64u.EncodeToString(sig), nil
}

// encryptPush encrypts payload for a browser (RFC 8291, aes128gcm of RFC
// 8188 in one record). asKey and salt are random unless given (tests).
func encryptPush(payload, uaPublic, authSecret []byte, asKey *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	const recordSize = 4096
	if len(payload) > recordSize-16-1-86 {
		return nil, errors.New("notification too long")
	}
	ua, err := ecdh.P256().NewPublicKey(uaPublic)
	if err != nil {
		return nil, err
	}
	if asKey == nil {
		if asKey, err = ecdh.P256().GenerateKey(rand.Reader); err != nil {
			return nil, err
		}
	}
	if salt == nil {
		salt = make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			return nil, err
		}
	}
	shared, err := asKey.ECDH(ua)
	if err != nil {
		return nil, err
	}
	asPublic := asKey.PublicKey().Bytes()
	// IKM = HKDF(auth_secret, ecdh_secret, "WebPush: info" || 0 || ua_public || as_public, 32)
	info := append(append([]byte("WebPush: info\x00"), uaPublic...), asPublic...)
	ikm, err := hkdf.Key(sha256.New, shared, authSecret, string(info), 32)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	header := make([]byte, 0, 16+4+1+len(asPublic))
	header = append(header, salt...)
	header = binary.BigEndian.AppendUint32(header, recordSize)
	header = append(header, byte(len(asPublic)))
	header = append(header, asPublic...)
	plain := append(append([]byte{}, payload...), 0x02) // last record, no padding
	return gcm.Seal(header, nonce, plain, nil), nil
}
