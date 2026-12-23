package alert

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const botToken = "123456789:AAExampleExampleExampleExample_1"

func TestChannelSettings(t *testing.T) {
	n := notifier(t)
	ctx := context.Background()
	for name, c := range map[string]Channels{
		"discord over http":        {DiscordURL: "http://discord.com/api/webhooks/1/x"},
		"not discord":              {DiscordURL: "https://discord.com.evil.test/api/webhooks/1/x"},
		"a channel, not a webhook": {DiscordURL: "https://discord.com/channels/1/2"},
		"telegram without a bot":   {Telegram: &Telegram{Chat: "42"}},
		"telegram without a chat":  {Telegram: &Telegram{BotToken: botToken}},
		"a token with a path":      {Telegram: &Telegram{BotToken: botToken + "/../x", Chat: "42"}},
	} {
		if _, err := n.SetConfig(ctx, Config{Channels: c}); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	good := Channels{DiscordURL: " https://discord.com/api/webhooks/1/abc ", Telegram: &Telegram{BotToken: botToken, Chat: "-100123"}}
	if _, err := n.SetConfig(ctx, Config{Channels: good}); err != nil {
		t.Fatal(err)
	}
	// A blank token keeps the saved one.
	if _, err := n.SetConfig(ctx, Config{Channels: Channels{Telegram: &Telegram{Chat: "@ops_team"}}}); err != nil {
		t.Fatal(err)
	}
	c, _ := n.Config(ctx)
	if c.Telegram == nil || c.Telegram.BotToken != botToken || c.Telegram.Chat != "@ops_team" || c.DiscordURL != "" {
		t.Errorf("%+v", c.Channels)
	}
	if d := DefaultConfig(); d.ServerOffline || d.Certificates || d.Telegram != nil {
		t.Error("the new alerts are off by default")
	}
	// Settings saved by 1.6.4 load, with the new rules off.
	_ = n.st.SetSetting(ctx, keyConfig, []byte(`{"webhookUrl":"https://h.test/x","failedOperations":true,"diskFreePercent":10,"cpuPercent":90,"memoryPercent":90,"restarts":true}`))
	if c, err := n.Config(ctx); err != nil || c.WebhookURL == "" || c.ServerOffline || !c.Restarts {
		t.Errorf("%+v %v", c, err)
	}
}

func TestDiscordAndTelegramBodies(t *testing.T) {
	n := notifier(t)
	var got captured
	srv := got.server(t)
	n.telegramURL = srv.URL
	a := Alert{Kind: "site_down", Severity: "critical", Title: strings.Repeat("ż", 300), Message: "@everyone " + strings.Repeat("x", 5000), Link: "https://p.test/x", Instance: "Acme"}
	if err := n.discord(context.Background(), srv.URL, a); err != nil {
		t.Fatal(err)
	}
	var d struct {
		Embeds []struct {
			Title, Description, URL string
			Color                   int
		}
		Mentions struct{ Parse []string } `json:"allowed_mentions"`
	}
	if err := json.Unmarshal([]byte(got.body[0]), &d); err != nil || len(d.Embeds) != 1 {
		t.Fatalf("%v %s", err, got.body[0])
	}
	if e := d.Embeds[0]; len([]rune(e.Title)) > 256 || len([]rune(e.Description)) > 4096 || e.URL != a.Link || e.Color == 0 || d.Mentions.Parse == nil {
		t.Errorf("%+v", d)
	}
	if err := n.telegram(context.Background(), Telegram{BotToken: botToken, Chat: "42"}, a); err != nil {
		t.Fatal(err)
	}
	var tg map[string]any
	_ = json.Unmarshal([]byte(got.body[1]), &tg)
	if got.reqs[1].URL.Path != "/bot"+botToken+"/sendMessage" || tg["chat_id"] != "42" || len([]rune(tg["text"].(string))) > 4096 || !strings.Contains(tg["text"].(string), a.Link) {
		t.Errorf("%s %v", got.reqs[1].URL.Path, tg)
	}
}

// Addresses and tokens are secrets: an error never repeats them.
func TestErrorsHideAddresses(t *testing.T) {
	n := notifier(t)
	n.telegramURL = "http://127.0.0.1:1"
	ctx := context.Background()
	if _, err := n.SetConfig(ctx, Config{WebhookURL: "http://127.0.0.1:1/services/SECRET", Channels: Channels{Telegram: &Telegram{BotToken: botToken, Chat: "42"}}}); err != nil {
		t.Fatal(err)
	}
	res, err := n.Test(ctx, Only{}, "")
	b, _ := json.Marshal(n.Recent())
	if err == nil || len(res) != 2 || strings.Contains(err.Error()+string(b), "SECRET") || strings.Contains(err.Error()+string(b), "AAExample") {
		t.Errorf("%v %s", err, b)
	}
	if res, _ := n.Test(ctx, Only{Channel: "telegram"}, ""); len(res) != 1 || res[0].Channel != "telegram" {
		t.Errorf("only telegram: %+v", res)
	}
}

func TestProblems(t *testing.T) {
	n := notifier(t)
	var hook captured
	hs := hook.server(t)
	ctx := context.Background()
	if _, err := n.SetConfig(ctx, Config{WebhookURL: hs.URL}); err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	n.now = func() time.Time { return clock }
	start := clock
	raise := func() { n.Raise(ctx, "server:a", start, Alert{Title: "offline"}) }
	// Once, then once a day.
	for range 49 * 60 {
		raise()
		clock = clock.Add(time.Minute)
	}
	if len(hook.body) != 3 {
		t.Fatalf("%d alerts in 49 hours, want 3", len(hook.body))
	}
	// A restart of Passify remembers it: no repeat, and it can end.
	again := New(n.st, n.log)
	again.now = n.now
	again.Raise(ctx, "server:a", clock, Alert{Title: "offline"})
	if len(hook.body) != 3 {
		t.Fatal("repeated after a restart")
	}
	var since time.Time
	over := func(s time.Time) Alert { since = s; return Alert{Title: "back"} }
	again.Resolve(ctx, "server:a", over)
	again.Resolve(ctx, "server:a", over)
	if len(hook.body) != 4 || !since.Equal(start) {
		t.Fatalf("%d alerts, since %s", len(hook.body), since)
	}
	// One that is dropped ends without a word.
	again.Raise(ctx, "site:x", clock, Alert{Title: "down"})
	again.KeepProblems(ctx, "site:", func(string) bool { return false })
	again.Resolve(ctx, "site:x", over)
	if _, open := again.Open(ctx, "site:x"); open || len(hook.body) != 5 {
		t.Fatalf("dropped: %d", len(hook.body))
	}
	// When nothing gets through it is tried again soon.
	hs.Close()
	again.Raise(ctx, "site:y", clock, Alert{Title: "down"})
	n1 := len(again.Recent())
	clock = clock.Add(5 * time.Minute)
	again.Raise(ctx, "site:y", clock, Alert{Title: "down"})
	n2 := len(again.Recent())
	clock = clock.Add(6 * time.Minute)
	again.Raise(ctx, "site:y", clock, Alert{Title: "down"})
	if n3 := len(again.Recent()); n2 != n1 || n3 != n1+1 {
		t.Errorf("tries: %d %d %d", n1, n2, n3)
	}
}

// The news that something is over is tried again when the network was part
// of the outage, and a problem nobody could be told about is raised again.
func TestUndeliveredProblems(t *testing.T) {
	old := againAfter
	againAfter = []time.Duration{10 * time.Millisecond}
	t.Cleanup(func() { againAfter = old })
	n := notifier(t)
	ctx := context.Background()
	now := time.Now()
	n.now = func() time.Time { return now }
	n.Raise(ctx, "site:a", now, Alert{Kind: "site_down", Title: "a is down"}) // nowhere to send it yet
	var c captured
	up := make(chan struct{}, 1)
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.CompareAndSwap(true, false) {
			w.WriteHeader(500)
			return
		}
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.body = append(c.body, string(b))
		c.mu.Unlock()
		if strings.Contains(string(b), "is up") {
			up <- struct{}{}
		}
	}))
	defer srv.Close()
	if _, err := n.SetConfig(ctx, Config{WebhookURL: srv.URL}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(retryAfter + time.Second)
	n.Raise(ctx, "site:a", now, Alert{Kind: "site_down", Title: "a is down"})
	if len(c.body) != 1 {
		t.Fatalf("told %d times once there was a channel", len(c.body))
	}
	fail.Store(true)
	n.Resolve(ctx, "site:a", func(time.Time) Alert { return Alert{Kind: "site_up", Title: "a is up"} })
	select {
	case <-up:
	case <-time.After(5 * time.Second):
		t.Error("a failed recovery message wasn't sent again")
	}
}
