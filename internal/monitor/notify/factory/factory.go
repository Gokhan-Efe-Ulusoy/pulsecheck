// Package factory builds notification channel adapters from configuration.
//
// Validation is entirely offline: building a channel validates its deep URL,
// header, chat ID, token, and transport settings without opening a socket.
// Disabled channels are validated too, so a typo in a paused destination is
// reported before it is enabled.
package factory

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/config"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/notify"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/notify/discord"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/notify/telegram"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/notify/webhook"
)

// Result is the validated output of Build.
type Result struct {
	// ConfiguredIDs contains every configured channel ID in configuration
	// order, including channels that are disabled. The store uses this list to
	// preserve queued deliveries for disabled channels and fail deliveries for
	// channels that were removed from the configuration.
	ConfiguredIDs []string
	// Channels contains the active adapters for enabled channels only, in
	// configuration order.
	Channels []notify.Channel
}

// Build validates the notification section and constructs one adapter per
// configured channel. It never performs network I/O.
func Build(cfg *config.Notifications) (*Result, error) {
	if cfg == nil {
		return nil, errors.New("factory: notifications configuration is required")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	result := &Result{
		ConfiguredIDs: make([]string, 0, len(cfg.Channels)),
		Channels:      make([]notify.Channel, 0, len(cfg.Channels)),
	}
	for i, channel := range cfg.Channels {
		adapter, err := buildChannel(channel)
		if err != nil {
			return nil, fmt.Errorf("factory: channels[%d] (id %q): %w", i, channel.ID, err)
		}
		result.ConfiguredIDs = append(result.ConfiguredIDs, channel.ID)
		if channel.Enabled {
			result.Channels = append(result.Channels, adapter)
		}
	}
	return result, nil
}

func buildChannel(channel config.NotificationChannel) (notify.Channel, error) {
	switch channel.Type {
	case config.NotificationChannelWebhook:
		return webhook.New(webhook.Options{
			ID:                   channel.ID,
			URL:                  channel.URL.Reveal(),
			Headers:              webhookHeaders(channel.Headers),
			AllowPrivateNetworks: channel.AllowPrivateNetworks,
			AllowPlaintext:       channel.AllowPlaintext,
			InsecureSkipVerify:   channel.InsecureSkipVerify,
			Timeout:              channel.Timeout,
		})
	case config.NotificationChannelDiscord:
		return discord.New(discord.Options{
			ID:                   channel.ID,
			WebhookURL:           channel.WebhookURL.Reveal(),
			Embeds:               channel.Embeds,
			AllowPrivateNetworks: channel.AllowPrivateNetworks,
			AllowPlaintext:       channel.AllowPlaintext,
			InsecureSkipVerify:   channel.InsecureSkipVerify,
			Timeout:              channel.Timeout,
		})
	case config.NotificationChannelTelegram:
		return telegram.New(telegram.Options{
			ID:                   channel.ID,
			Token:                channel.Token.Reveal(),
			ChatID:               channel.ChatID.Value(),
			APIBase:              channel.APIBase,
			AllowPrivateNetworks: channel.AllowPrivateNetworks,
			AllowPlaintext:       channel.AllowPlaintext,
			InsecureSkipVerify:   channel.InsecureSkipVerify,
			Timeout:              channel.Timeout,
		})
	default:
		return nil, fmt.Errorf("unsupported channel type %q", channel.Type)
	}
}

func webhookHeaders(configured []config.NotificationHeader) http.Header {
	if len(configured) == 0 {
		return nil
	}
	// Configuration validation rejects case-insensitive duplicates before Build
	// reaches this point. Set canonicalizes names so the http.Header map has one
	// unambiguous key per header regardless of the spelling in YAML.
	headers := make(http.Header, len(configured))
	for _, header := range configured {
		headers.Set(header.Name, header.Value.Reveal())
	}
	return headers
}
