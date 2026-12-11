package api

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
