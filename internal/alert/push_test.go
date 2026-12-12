package alert

import (
	"bufio"
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// A vector made with the reference implementation (Python http_ece,
// aes128gcm) from fixed keys and salt: our encryption must match it byte
// for byte.
func TestPushEncryptionMatchesReference(t *testing.T) {
	uaPub, _ := decodeB64u("BEccPnWMSQQoW7p-UxGO0PUkresHV9Jb0vjnsNdt-nFM3VIPesqKi5F6zDf1HejwybvjrYWDgucC3CWhLQn3qFg")
	asPriv, _ := decodeB64u("_ty6CYdlQyH-3LoJh2VDIf7cugmHZUMh_ty6CYdlQyE")
	as, err := ecdh.P256().NewPrivateKey(asPriv)
	if err != nil {
		t.Fatal(err)
	}
	auth, salt := make([]byte, 16), make([]byte, 16)
	for i := range 16 {
		auth[i], salt[i] = byte(i), byte(16+i)
	}
	got, err := encryptPush([]byte(`{"title":"Passify test notification"}`), uaPub, auth, as, salt)
	if err != nil {
		t.Fatal(err)
	}
	want := "EBESExQVFhcYGRobHB0eHwAAEABBBFiJPMZcxcDaRqFMWkKHjYdwA2I83O7GLLmpBp-iwC6kAmWrjKXuxkbT9M3r21XzHO7mbpR8_2nvOiJ0a-izlNRMFPUo-sSHTV-_ztDdIBmrwox68uIqEbIYjDBsiMzmpNiOYYzA_wj6IEVlms-NU1RuOl1DbEI"
	if b64u.EncodeToString(got) != want {
		t.Fatalf("ciphertext differs from the reference:\n got %s\nwant %s", b64u.EncodeToString(got), want)
	}
}

type pushService struct {
	mu     sync.Mutex
	reqs   []*http.Request
	bodies [][]byte
	status map[string]int // path → status
}

func (p *pushService) start(t *testing.T) *httptest.Server {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		p.reqs = append(p.reqs, r)
		p.bodies = append(p.bodies, b)
		st := p.status[r.URL.Path]
		p.mu.Unlock()
		if st == 0 {
			st = 201
		}
		w.WriteHeader(st)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func browser(t *testing.T, endpoint, label string) Device {
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	// Browsers hand out base64url, sometimes padded.
	return Device{Endpoint: endpoint, Label: label, P256dh: base64.URLEncoding.EncodeToString(k.PublicKey().Bytes()), Auth: b64u.EncodeToString(auth)}
}

func TestPushDevices(t *testing.T) {
	n := notifier(t)
	svc := &pushService{status: map[string]int{"/gone": 410, "/broken": 500}}
	srv := svc.start(t)
	n.http = srv.Client()
	n.PanelURL = func() string { return "https://passify.example.com" }
	ctx := context.Background()

	pubKey, err := n.PublicKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := n.PublicKey(ctx); again != pubKey {
		t.Fatal("VAPID key changed")
	}
	for _, bad := range []Device{
		{Endpoint: "http://insecure/x", P256dh: browser(t, "", "").P256dh, Auth: b64u.EncodeToString(make([]byte, 16))},
		{Endpoint: srv.URL + "/x", P256dh: "AAAA", Auth: b64u.EncodeToString(make([]byte, 16))},
		{Endpoint: srv.URL + "/x", P256dh: browser(t, "", "").P256dh, Auth: "AAAA"},
	} {
		if _, err := n.Subscribe(ctx, bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	phone, err := n.Subscribe(ctx, browser(t, srv.URL+"/phone", "Safari on iPhone"))
	if err != nil {
		t.Fatal(err)
	}
	// The same browser subscribing again keeps one entry.
	again, _ := n.Subscribe(ctx, browser(t, srv.URL+"/phone", "Safari on iPhone"))
	if again.ID != phone.ID {
		t.Fatal("re-subscribing made a second device")
	}
	n.Subscribe(ctx, browser(t, srv.URL+"/gone", "Old laptop"))
	n.Subscribe(ctx, browser(t, srv.URL+"/broken", "Firefox"))

	// A test to one device reaches only it.
	res, err := n.Test(ctx, Only{Device: phone.ID}, "you")
	if err != nil || len(res) != 1 || !res[0].OK || len(svc.reqs) != 1 {
		t.Fatalf("one device: %v %+v", err, res)
	}
	r := svc.reqs[0]
	if r.Header.Get("Content-Encoding") != "aes128gcm" || r.Header.Get("TTL") == "" || r.URL.Path != "/phone" {
		t.Fatalf("headers %v", r.Header)
	}
	// VAPID: a JWT for this push service, signed with the key browsers got.
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "vapid t=") || !strings.HasSuffix(auth, ", k="+pubKey) {
		t.Fatalf("authorization %q", auth)
	}
	jwt := strings.TrimSuffix(strings.TrimPrefix(auth, "vapid t="), ", k="+pubKey)
	parts := strings.Split(jwt, ".")
	var claims map[string]any
	cb, _ := b64u.DecodeString(parts[1])
	json.Unmarshal(cb, &claims)
	if claims["aud"] != srv.URL || claims["sub"] != "https://passify.example.com" {
		t.Fatalf("claims %v", claims)
	}
	pub, _ := b64u.DecodeString(pubKey)
	key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pub)
	if err != nil {
		t.Fatalf("VAPID public key: %v", err)
	}
	sig, _ := b64u.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(key, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("VAPID signature does not verify")
	}
	if strings.Contains(string(svc.bodies[0]), "Passify test") {
		t.Fatal("payload sent in the clear")
	}

	// To all: the gone device is dropped, the broken one reports its error.
	res, err = n.Test(ctx, Only{}, "")
	if err == nil || len(res) != 3 {
		t.Fatalf("all: %v %+v", err, res)
	}
	ds, _ := n.Devices(ctx)
	if len(ds) != 2 {
		t.Fatalf("devices after a 410: %+v", ds)
	}
	for _, d := range ds {
		if d.LastSentAt.IsZero() || (d.Label == "Firefox") != (d.LastError != "") {
			t.Fatalf("device state %+v", d)
		}
	}
	if err := n.Unsubscribe(ctx, phone.ID); err != nil {
		t.Fatal(err)
	}
	if err := n.Unsubscribe(ctx, phone.ID); err == nil {
		t.Fatal("removed twice")
	}
}

// fakeSMTP speaks just enough SMTP for one plain-text delivery.
func fakeSMTP(t *testing.T) (port int, got chan string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got = make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		rd := bufio.NewReader(c)
		say := func(s string) { io.WriteString(c, s+"\r\n") }
		say("220 fake ESMTP")
		var tr strings.Builder
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				return
			}
			cmd := strings.ToUpper(strings.TrimSpace(line))
			tr.WriteString(strings.TrimSpace(line) + "\n")
			switch {
			case strings.HasPrefix(cmd, "EHLO"):
				say("250-fake")
				say("250 AUTH PLAIN")
			case strings.HasPrefix(cmd, "AUTH PLAIN"):
				say("235 ok")
			case strings.HasPrefix(cmd, "MAIL"), strings.HasPrefix(cmd, "RCPT"):
				say("250 ok")
			case cmd == "DATA":
				say("354 go")
				for {
					l, err := rd.ReadString('\n')
					if err != nil {
						return
					}
					if l == ".\r\n" {
						break
					}
					tr.WriteString(l)
				}
				say("250 queued")
			case cmd == "QUIT":
				say("221 bye")
				got <- tr.String()
				return
			default:
				say("250 ok")
			}
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, got
}

func TestEmailSMTP(t *testing.T) {
	n := notifier(t)
	port, got := fakeSMTP(t)
	ctx := context.Background()
	_, err := n.SetConfig(ctx, Config{Email: &EmailConfig{Provider: "smtp", From: "Passify <alerts@example.com>", To: []string{"me@example.com"},
		SMTP: &SMTPConfig{Host: "127.0.0.1", Port: port, Security: "none", Username: "u", Password: "p"}}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := n.Test(ctx, Only{Channel: "email"}, "you")
	if err != nil || len(res) != 1 || !res[0].OK {
		t.Fatalf("%v %+v", err, res)
	}
	tr := <-got
	for _, want := range []string{"AUTH PLAIN", "MAIL FROM:<alerts@example.com>", "RCPT TO:<me@example.com>", "Subject: [Passify] Passify test notification", "Content-Transfer-Encoding: base64"} {
		if !strings.Contains(tr, want) {
			t.Errorf("missing %q in\n%s", want, tr)
		}
	}
}

func TestEmailResend(t *testing.T) {
	n := notifier(t)
	var hook captured
	srv := hook.server(t)
	n.resendURL = srv.URL + "/emails"
	ctx := context.Background()
	n.SetConfig(ctx, Config{Email: &EmailConfig{Provider: "resend", From: "alerts@example.com", To: []string{"me@example.com"}, ResendAPIKey: "re_123"}})
	res, err := n.Test(ctx, Only{Channel: "email"}, "")
	if err != nil || !res[0].OK {
		t.Fatalf("%v %+v", err, res)
	}
	var body struct {
		From    string   `json:"from"`
		To      []string `json:"to"`
		Subject string   `json:"subject"`
		Text    string   `json:"text"`
	}
	json.Unmarshal([]byte(hook.body[0]), &body)
	if hook.reqs[0].Header.Get("Authorization") != "Bearer re_123" || body.From != "alerts@example.com" || body.To[0] != "me@example.com" ||
		!strings.HasPrefix(body.Subject, "[Passify] ") || body.Text == "" {
		t.Fatalf("resend request %v %+v", hook.reqs[0].Header, body)
	}
}
