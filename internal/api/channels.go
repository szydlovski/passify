package api

import (
	"encoding/json"
	"strings"

	"passify/internal/alert"
	"passify/internal/mcp"
)

// channelsView is the chat part of the notification settings. The bot
// token is never sent back; the Discord URL is hidden from read-only users
// (viewerHide), like the webhook's.
type channelsView struct {
	DiscordURL    string        `json:"discordUrl"`
	Telegram      *telegramView `json:"telegram,omitempty"`
	ServerOffline bool          `json:"serverOffline"`
	Certificates  bool          `json:"certificates"`
}

type telegramView struct {
	Chat   string `json:"chat"`
	HasBot bool   `json:"hasBot"`
}

func viewChannels(c alert.Channels) channelsView {
	v := channelsView{DiscordURL: c.DiscordURL, ServerOffline: c.ServerOffline, Certificates: c.Certificates}
	if c.Telegram != nil {
		v.Telegram = &telegramView{Chat: c.Telegram.Chat, HasBot: c.Telegram.BotToken != ""}
	}
	return v
}

// keepAlerts fills req with the current value of every setting the request
// left out, or sent back hidden as a read-only user sees it.
func keepAlerts(sent map[string]json.RawMessage, cur alert.Config, req *alert.Config) {
	given := map[string]bool{}
	for k := range sent {
		given[strings.ToLower(k)] = true // encoding/json takes any case
	}
	for name, keep := range map[string]func(){
		"email":            func() { req.Email = cur.Email },
		"webhookUrl":       func() { req.WebhookURL = cur.WebhookURL },
		"failedOperations": func() { req.FailedOperations = cur.FailedOperations },
		"diskFreePercent":  func() { req.DiskFreePercent = cur.DiskFreePercent },
		"cpuPercent":       func() { req.CPUPercent = cur.CPUPercent },
		"memoryPercent":    func() { req.MemoryPercent = cur.MemoryPercent },
		"restarts":         func() { req.Restarts = cur.Restarts },
		"discordUrl":       func() { req.DiscordURL = cur.DiscordURL },
		"telegram":         func() { req.Telegram = cur.Telegram },
		"serverOffline":    func() { req.ServerOffline = cur.ServerOffline },
		"certificates":     func() { req.Certificates = cur.Certificates },
	} {
		if !given[strings.ToLower(name)] {
			keep()
		}
	}
	if req.WebhookURL == mcp.Hidden {
		req.WebhookURL = cur.WebhookURL
	}
	if req.DiscordURL == mcp.Hidden {
		req.DiscordURL = cur.DiscordURL
	}
}
