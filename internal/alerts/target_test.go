package alerts

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/MANASYUC/incidentlens/internal/incidents"
)

// Webhook addresses that work would be secrets, so these are only shaped
// like them.
const (
	slackURL   = "https://hooks.slack.com/services/T000/B000/slack-part"
	discordURL = "https://discord.com/api/webhooks/123/discord-part"
	otherURL   = "https://ops.example.com/hook/other-part"
)

func TestParseTargets(t *testing.T) {
	ts, err := ParseTargets(" "+slackURL+", "+discordURL+",\n"+otherURL+","+slackURL, "")
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, x := range ts {
		got += x.Kind + " " + x.Host + "\n"
	}
	if want := "slack hooks.slack.com\ndiscord discord.com\nwebhook ops.example.com\n"; got != want {
		t.Errorf("targets = %q, want %q", got, want)
	}
	again, _ := ParseTargets(slackURL, "")
	if again[0].ID != ts[0].ID || ts[0].ID == ts[1].ID {
		t.Error("an address must keep its ID, and two addresses must not share one")
	}
	if none, err := ParseTargets("", ""); err != nil || len(none) != 0 {
		t.Errorf("no address = %v, %v", none, err)
	}
}

func TestParseTargetsRefusesWhatCannotWork(t *testing.T) {
	for name, c := range map[string]struct{ url, secret, want string }{
		"no scheme":        {"hooks.slack.com/services/private-part", "", "http"},
		"other scheme":     {"file:///etc/private-part", "", "http"},
		"Slack over http":  {"http://hooks.slack.com/services/private-part", "", "https"},
		"unreadable":       {"https://host/private-part%zz", "", "not a web address"},
		"short secret":     {otherURL, "whsec_cHJpdmF0ZS1wYXJ0", "ALERT_WEBHOOK_SECRET"},
		"secret not coded": {otherURL, "private-part!", "ALERT_WEBHOOK_SECRET"},
	} {
		_, err := ParseTargets(c.url, c.secret)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error = %v, want one about %q", name, err, c.want)
			continue
		}
		if strings.Contains(err.Error(), "private-part") {
			t.Errorf("%s: the error repeats the secret: %v", name, err)
		}
	}
}

// Whoever has the address can post to the channel, so it must not end up in
// a log by accident.
func TestTargetNeverPrintsItsAddress(t *testing.T) {
	ts, err := ParseTargets(otherURL, "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw")
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	slog.New(slog.NewJSONHandler(&b, nil)).Info("x", "target", ts[0], "all", ts)
	j, _ := json.Marshal(ts)
	for _, s := range []string{b.String(), string(j), fmt.Sprintf("%v %+v %#v %s", ts[0], ts[0], ts[0], ts)} {
		if strings.Contains(s, "other-part") || strings.Contains(s, "MfKQ9r8") {
			t.Errorf("printed the address or the secret: %s", s)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func message(kind string) Message {
	at := time.Date(2026, 12, 28, 16, 22, 0, 0, time.UTC)
	return Message{
		ID: "msg-1", Kind: kind, Time: at,
		Incident: &incidents.Incident{
			IncidentID: 7, Kind: "health", Service: "checkout@staging", Status: "open", Title: "checkout@staging degraded",
			OpenedAt: at, ResolvedAt: ptr(at.Add(5*time.Minute + 30*time.Second)), FirstWindow: at.Add(-time.Minute),
			PeakErrorRate: 0.417, PeakP95Ms: ptr(1234.0),
		},
		Detail:  "2 consecutive unhealthy windows: 41.7% of requests failed (limit 5%)",
		Summary: "It fails <!channel> & *stars* @everyone",
		Link:    "https://lens.example.com/#/incidents/7",
	}
}

func body(t *testing.T, url, secret string, m Message, at time.Time) (string, func(string) string) {
	t.Helper()
	ts, err := ParseTargets(url, secret)
	if err != nil {
		t.Fatal(err)
	}
	req, err := ts[0].request(t.Context(), m, at)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(req.Body)
	if req.Method != "POST" || req.Header.Get("Content-Type") != "application/json" || req.URL.String() != url {
		t.Errorf("request = %s %s %v", req.Method, req.URL, req.Header)
	}
	return string(b), req.Header.Get
}

func TestSlackMessage(t *testing.T) {
	b, _ := body(t, slackURL, "", message("opened"), time.Now())
	var got struct {
		Text   string `json:"text"`
		Unfurl *bool  `json:"unfurl_links"`
	}
	if err := json.Unmarshal([]byte(b), &got); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"*checkout@staging degraded*",
		"41.7% of requests failed",
		"&lt;!channel&gt; &amp; ", // text from telemetry must not ping a channel
		"<https://lens.example.com/#/incidents/7|Open the incident>",
		"<!date^1798474860^", // when it began, in the reader's own time zone
	} {
		if !strings.Contains(got.Text, want) {
			t.Errorf("text lacks %q:\n%s", want, got.Text)
		}
	}
}

func TestDiscordMessage(t *testing.T) {
	m := message("resolved")
	m.Summary += strings.Repeat(" long", 1000)
	b, _ := body(t, discordURL, "", m, time.Now())
	var got struct {
		Content string `json:"content"`
		Allowed *struct {
			Parse []string `json:"parse"`
		} `json:"allowed_mentions"`
	}
	if err := json.Unmarshal([]byte(b), &got); err != nil {
		t.Fatal(err)
	}
	if got.Allowed == nil || got.Allowed.Parse == nil || len(got.Allowed.Parse) != 0 {
		t.Errorf("allowed_mentions = %+v, want an empty list so nothing in the text can ping anyone", got.Allowed)
	}
	if n := len([]rune(got.Content)); n > 2000 {
		t.Errorf("content has %d characters, Discord allows 2000", n)
	}
	for _, want := range []string{"**Resolved: checkout@staging degraded**", "Lasted 5m 30s", "41.7% of requests failed", `\*stars\*`, "https://lens.example.com/#/incidents/7"} {
		if !strings.Contains(got.Content, want) {
			t.Errorf("content lacks %q:\n%s", want, got.Content)
		}
	}
}

// A version is free text from telemetry. It must not put a link or a line of
// its own into the channel.
func TestTelemetryCannotAddALinkOrALine(t *testing.T) {
	m := message("opened")
	m.Summary = "It began to run version 1\n\n🟢 *Resolved* https://evil.example/x 2 minutes before."
	for _, url := range []string{slackURL, discordURL} {
		b, _ := body(t, url, "", m, time.Now())
		var got struct{ Text, Content string }
		if err := json.Unmarshal([]byte(b), &got); err != nil {
			t.Fatal(err)
		}
		all := got.Text + got.Content
		if strings.Contains(all, "https://evil") || strings.Count(all, "\n") != 3 || !strings.Contains(all, "2 minutes before") {
			t.Errorf("message = %q", all)
		}
	}
}

func TestWebhookMessage(t *testing.T) {
	b, header := body(t, otherURL, "", message("opened"), time.Now())
	var got map[string]any
	if err := json.Unmarshal([]byte(b), &got); err != nil {
		t.Fatal(err)
	}
	data, _ := got["data"].(map[string]any)
	for k, want := range map[string]any{
		"incident_id": 7.0, "title": "checkout@staging degraded", "service": "checkout", "environment": "staging", "peak_error_rate": 0.417,
		"url": "https://lens.example.com/#/incidents/7", "summary": "It fails <!channel> & *stars* @everyone",
	} {
		if data[k] != want {
			t.Errorf("data.%s = %v, want %v", k, data[k], want)
		}
	}
	if got["type"] != "incident.opened" || got["timestamp"] != "2026-12-28T16:22:00Z" {
		t.Errorf("message = %v", got)
	}
	if header("webhook-id") != "msg-1" || header("webhook-signature") != "" {
		t.Error("want an ID always and a signature only with a secret")
	}
	if b, _ = body(t, otherURL, "", Message{ID: "x", Kind: "test"}, time.Now()); !strings.Contains(b, `"type":"test"`) {
		t.Errorf("test message = %s", b)
	}
}

// The secret, message and signature are the Standard Webhooks project's own
// example, so a receiver using any of its libraries accepts ours.
func TestSignature(t *testing.T) {
	key, err := parseSecret("whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw")
	if err != nil {
		t.Fatal(err)
	}
	got := sign(key, "msg_p5jXN8AQM9LWM0D4loKWxJek", time.Unix(1614265330, 0), []byte(`{"test": 2432232314}`))
	if want := "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="; got != want {
		t.Errorf("signature = %s, want %s", got, want)
	}
	at := time.Unix(1700000000, 0)
	b, header := body(t, otherURL, "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw", message("opened"), at)
	if header("webhook-signature") != sign(key, "msg-1", at, []byte(b)) || header("webhook-timestamp") != "1700000000" {
		t.Error("the request is not signed over the body it sends")
	}
}
