package alert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Discord and Telegram. Discord's webhooks need a body of their own;
// Telegram sends through a bot. A Discord webhook URL and a bot token let
// anyone post, so both count as secrets.

// Channels are the chat destinations and the rules added with them. All of
// it is off by default.
type Channels struct {
	// DiscordURL is a Discord channel's webhook.
	DiscordURL string `json:"discordUrl,omitempty"`
	// Telegram sends through a bot; nil is off.
	Telegram *Telegram `json:"telegram,omitempty"`
	// ServerOffline alerts when another server stops reporting, and when it
	// is back.
	ServerOffline bool `json:"serverOffline"`
	// Certificates alerts when a domain's certificate is about to expire or
	// was never issued.
	Certificates bool `json:"certificates"`
}

// Telegram is a bot and the chat it writes to.
type Telegram struct {
	BotToken string `json:"botToken,omitempty"`
	Chat     string `json:"chat"` // a chat id, or @channel
}

var (
	telegramToken = regexp.MustCompile(`^[0-9]{5,20}:[A-Za-z0-9_-]{20,100}$`)
	telegramChat  = regexp.MustCompile(`^(-?[0-9]{1,20}|@[A-Za-z0-9_]{4,64})$`)
)

// prepare checks c; a blank bot token keeps the saved one.
func (c *Channels) prepare(old Channels) error {
	c.DiscordURL = strings.TrimSpace(c.DiscordURL)
	if c.DiscordURL != "" {
		u, err := url.Parse(c.DiscordURL)
		if err != nil || u.Scheme != "https" || !discordHost(u.Hostname()) || !strings.HasPrefix(u.Path, "/api/webhooks/") {
			return errors.New("that isn't a Discord webhook URL (https://discord.com/api/webhooks/…): make one in the channel's settings under Integrations")
		}
	}
	if t := c.Telegram; t != nil {
		t.BotToken, t.Chat = strings.TrimSpace(t.BotToken), strings.TrimSpace(t.Chat)
		if t.BotToken == "" && old.Telegram != nil {
			t.BotToken = old.Telegram.BotToken
		}
		if !telegramToken.MatchString(t.BotToken) {
			return errors.New("set the Telegram bot's token, as @BotFather shows it")
		}
		if !telegramChat.MatchString(t.Chat) {
			return errors.New("set the Telegram chat: its number, or @name for a public channel")
		}
	}
	return nil
}

func discordHost(h string) bool {
	return h == "discord.com" || h == "discordapp.com" || strings.HasSuffix(h, ".discord.com")
}

// clip shortens s to n characters.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

func (n *Notifier) discord(ctx context.Context, u string, a Alert) error {
	color := map[string]int{"critical": 0xe5484d, "warning": 0xf5a623}[a.Severity]
	if color == 0 {
		color = 0x3e9bff
	}
	embed := map[string]any{"title": clip(a.Title, 250), "description": clip(a.Message, 4000), "color": color,
		"footer": map[string]any{"text": clip(a.Instance, 200)}}
	if strings.HasPrefix(a.Link, "https://") || strings.HasPrefix(a.Link, "http://") {
		embed["url"] = a.Link
	}
	return n.postJSON(ctx, u, map[string]any{"embeds": []any{embed},
		"allowed_mentions": map[string]any{"parse": []string{}}}) // a service's error text never pings anyone
}

func (n *Notifier) telegram(ctx context.Context, t Telegram, a Alert) error {
	text := clip(a.Title+"\n\n"+a.Message, 3500)
	if a.Link != "" {
		text += "\n\n" + a.Link
	}
	return n.postJSON(ctx, n.telegramURL+"/bot"+t.BotToken+"/sendMessage", map[string]any{
		"chat_id": t.Chat, "text": text + "\n" + clip(a.Instance, 200), "link_preview_options": map[string]any{"is_disabled": true}})
}

func (n *Notifier) postJSON(ctx context.Context, u string, body any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(b))
	if err != nil {
		return withoutURL(err)
	}
	req.Header.Set("Content-Type", "application/json")
	_, err = n.do(req)
	return err
}

// withoutURL drops the address Go puts in request errors: a webhook's URL
// or a bot's token would end up in the log and the panel.
func withoutURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// chats sends a to Discord and Telegram, where set up.
func (n *Notifier) chats(ctx context.Context, cfg Config, a Alert, only Only) []Result {
	var out []Result
	add := func(ch, target string, err error) {
		r := Result{Channel: ch, Target: target, OK: err == nil}
		if err != nil {
			r.Error = err.Error()
		}
		out = append(out, r)
	}
	if only.wants("discord") && cfg.DiscordURL != "" && only.Device == "" {
		add("discord", "Discord", n.discord(ctx, cfg.DiscordURL, a))
	}
	if t := cfg.Telegram; only.wants("telegram") && t != nil && only.Device == "" {
		add("telegram", fmt.Sprintf("Telegram %s", t.Chat), n.telegram(ctx, *t, a))
	}
	return out
}
