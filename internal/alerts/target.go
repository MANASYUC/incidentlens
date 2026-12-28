// Package alerts tells people when an incident opens and when it ends, by
// posting to Slack, Discord or any web address.
//
// The detector's incident_events are the outbox: a message exists as soon as
// the event is committed. Each address has its own queue in PostgreSQL, so an
// address that is down neither loses its messages nor delays the others.
package alerts

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
)

// Kinds of address. Slack and Discord each want a format of their own.
const (
	Slack   = "slack"
	Discord = "discord"
	Webhook = "webhook"
)

// Target is an address to post to. The address is a secret: whoever has it
// can post there too. It is unexported and never printed; ID, Kind and Host
// are safe to store and show.
type Target struct {
	ID   string
	Kind string
	Host string

	url    string
	secret []byte
}

// String hides the address from every fmt verb.
func (t Target) String() string { return t.Kind + " " + t.Host }

// GoString hides it from %#v.
func (t Target) GoString() string { return t.String() }

// LogValue hides it from slog.
func (t Target) LogValue() slog.Value { return slog.StringValue(t.String()) }

// ParseTargets reads a comma-separated list of addresses. secret signs what
// is sent to addresses other than Slack and Discord, and may be empty. The
// errors say which address is wrong by its place in the list, not by its text.
func ParseTargets(urls, secret string) ([]Target, error) {
	var key []byte
	if secret != "" {
		var err error
		if key, err = parseSecret(secret); err != nil {
			return nil, err
		}
	}
	var out []Target
	seen := map[string]bool{}
	n := 0
	for raw := range strings.SplitSeq(urls, ",") {
		if raw = strings.TrimSpace(raw); raw == "" {
			continue
		}
		n++
		bad := func(why string) error { return fmt.Errorf("ALERT_WEBHOOK_URL: address %d %s", n, why) }
		u, err := url.Parse(raw)
		if err != nil {
			return nil, bad("is not a web address")
		}
		if (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
			return nil, bad("must begin with https:// or http://")
		}
		t := Target{Host: strings.ToLower(u.Hostname()), url: raw}
		switch {
		case t.Host == "hooks.slack.com" || t.Host == "hooks.slack-gov.com":
			t.Kind = Slack
		case (t.Host == "discord.com" || t.Host == "discordapp.com") && strings.HasPrefix(u.Path, "/api/"):
			t.Kind = Discord
		default:
			t.Kind, t.secret = Webhook, key
		}
		if t.Kind != Webhook && u.Scheme != "https" {
			return nil, bad("must begin with https://, or it would send the channel's secret unprotected")
		}
		sum := sha256.Sum256([]byte(raw))
		if t.ID = hex.EncodeToString(sum[:8]); seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		out = append(out, t)
	}
	return out, nil
}

// parseSecret reads a Standard Webhooks signing secret.
func parseSecret(s string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(s, "whsec_"))
	if err != nil || len(key) < 24 || len(key) > 64 {
		return nil, errors.New(`ALERT_WEBHOOK_SECRET must be 24 to 64 random bytes in base64. Make one with: echo "whsec_$(openssl rand -base64 32)"`)
	}
	return key, nil
}
