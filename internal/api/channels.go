package api

import (
	"encoding/json"

	"passify/internal/alert"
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

// keepChannels: settings an older panel or agent doesn't send keep their
// values.
func keepChannels(sent map[string]json.RawMessage, cur alert.Channels, req *alert.Channels) {
	if _, ok := sent["discordUrl"]; !ok {
		req.DiscordURL = cur.DiscordURL
	}
	if _, ok := sent["telegram"]; !ok {
		req.Telegram = cur.Telegram
	}
	if _, ok := sent["serverOffline"]; !ok {
		req.ServerOffline = cur.ServerOffline
	}
	if _, ok := sent["certificates"]; !ok {
		req.Certificates = cur.Certificates
	}
}
