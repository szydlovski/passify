package api

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"passify/internal/alert"
)

func TestNotificationsAPI(t *testing.T) {
	s := testServer(t)
	s.alerts = alert.New(s.st, s.log)
	call := func(method, path, body string, h func(http.ResponseWriter, *http.Request) error, pathID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 15) Chrome/140 Mobile Safari/537.36")
		if pathID != "" {
			req.SetPathValue("id", pathID)
		}
		rec := httptest.NewRecorder()
		s.wrap(h).ServeHTTP(rec, req)
		return rec
	}
	// Nowhere to send yet.
	if rec := call("POST", "/api/v1/system/alerts/test", "", s.testAlert, ""); rec.Code != 400 {
		t.Fatalf("test with nothing set: %d %s", rec.Code, rec.Body)
	}
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	sub, _ := json.Marshal(map[string]any{"endpoint": "https://push.example.com/abc", "expirationTime": nil, "keys": map[string]string{
		"p256dh": base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()), "auth": base64.RawURLEncoding.EncodeToString(make([]byte, 16))}})
	rec := call("POST", "/api/v1/system/alerts/devices", string(sub), s.subscribePush, "")
	var d deviceView
	if rec.Code != 201 || json.Unmarshal(rec.Body.Bytes(), &d) != nil || d.Label != "Chrome on Android" {
		t.Fatalf("subscribe: %d %s", rec.Code, rec.Body)
	}
	// The view never shows the endpoint or email secrets.
	rec = call("PUT", "/api/v1/system/alerts", `{"email":{"provider":"resend","from":"a@example.com","to":["b@example.com"],"resendApiKey":"re_secret"},"failedOperations":true,"diskFreePercent":10}`, s.putAlerts, "")
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "re_secret") || !strings.Contains(rec.Body.String(), `"hasResendApiKey": true`) {
		t.Fatalf("put: %d %s", rec.Code, rec.Body)
	}
	// Rules a client leaves out keep their values; ones it sends change.
	if !strings.Contains(rec.Body.String(), `"cpuPercent": 90`) || !strings.Contains(rec.Body.String(), `"restarts": true`) {
		t.Fatalf("defaults lost: %s", rec.Body)
	}
	rec = call("PUT", "/api/v1/system/alerts", `{"failedOperations":true,"diskFreePercent":10,"cpuPercent":0,"memoryPercent":80,"restarts":false}`, s.putAlerts, "")
	if !strings.Contains(rec.Body.String(), `"cpuPercent": 0`) || !strings.Contains(rec.Body.String(), `"memoryPercent": 80`) || !strings.Contains(rec.Body.String(), `"restarts": false`) {
		t.Fatalf("rules not saved: %s", rec.Body)
	}
	if rec := call("PUT", "/api/v1/system/alerts", `{"failedOperations":true,"diskFreePercent":10,"cpuPercent":5}`, s.putAlerts, ""); rec.Code != 400 {
		t.Fatalf("cpu 5%% accepted: %d", rec.Code)
	}
	rec = call("GET", "/api/v1/system/alerts", "", s.getAlerts, "")
	if strings.Contains(rec.Body.String(), "push.example.com/abc") || !strings.Contains(rec.Body.String(), `"pushPublicKey": "B`) {
		t.Fatalf("view: %s", rec.Body)
	}
	if rec := call("DELETE", "/api/v1/system/alerts/devices/"+d.ID, "", s.unsubscribePush, d.ID); rec.Code != 204 {
		t.Fatalf("unsubscribe: %d", rec.Code)
	}
	if rec := call("DELETE", "/api/v1/system/alerts/devices/"+d.ID, "", s.unsubscribePush, d.ID); rec.Code != 404 {
		t.Fatalf("unsubscribe twice: %d", rec.Code)
	}
}

// A request that changes one setting leaves the others alone; an explicit
// empty value still turns one off.
func TestAlertSettingsLeftOutAreKept(t *testing.T) {
	f := fullServer(t)
	const at = "/api/v1/system/alerts"
	config := func() alert.Config {
		t.Helper()
		c, err := f.s.alerts.Config(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	f.want(200, "PUT", at, map[string]any{
		"email":      map[string]any{"provider": "resend", "from": "a@example.com", "to": []string{"b@example.com"}, "resendApiKey": "re_1"},
		"webhookUrl": "https://hooks.example.com/x", "failedOperations": true, "diskFreePercent": 15, "cpuPercent": 80, "memoryPercent": 70, "restarts": true,
		"discordUrl": "https://discord.com/api/webhooks/1/b", "telegram": map[string]any{"botToken": "123456:ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghi", "chat": "42"}, "certificates": true,
	}, nil)
	want := config()
	f.want(200, "PUT", at, map[string]any{"serverOffline": true}, nil)
	want.ServerOffline = true
	if got := config(); !reflect.DeepEqual(got, want) {
		t.Errorf("after changing one setting:\n%+v, want\n%+v", got, want)
	}

	f.want(200, "PUT", at, map[string]any{"email": nil, "webhookUrl": "", "failedOperations": false, "diskFreePercent": 0}, nil)
	want.Email, want.WebhookURL, want.FailedOperations, want.DiskFreePercent = nil, "", false, 0
	if got := config(); !reflect.DeepEqual(got, want) {
		t.Errorf("after turning four off:\n%+v, want\n%+v", got, want)
	}

	req := httptest.NewRequest("PUT", at, strings.NewReader(`{"certificates":false}}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.s.wrap(f.s.putAlerts).ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Errorf("broken JSON: %d %s", rec.Code, rec.Body)
	}

	// Settings that can't be read are not replaced.
	if err := f.s.st.SetSetting(context.Background(), "alerts", []byte("{")); err != nil {
		t.Fatal(err)
	}
	if code, _ := f.do("PUT", at, map[string]any{"serverOffline": true}, nil); code < 500 {
		t.Errorf("saved over unreadable settings: %d", code)
	}
}
