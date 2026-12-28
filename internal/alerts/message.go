package alerts

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/telemetry"
)

// Message is what there is to tell, before it is put into an address's format.
type Message struct {
	ID   string // the same on every attempt
	Kind string // opened, resolved, closed or test
	Time time.Time
	// Incident is nil for a test.
	Incident *incidents.Incident
	Detail   string // what the detector saw
	Summary  string // the evidence report's first lines
	Link     string // empty when the dashboard's address is not known
}

const (
	maxSummary = 700 // characters
	testText   = "This is a test from IncidentLens. Messages about incidents will arrive here."
)

// request builds the HTTP request for one attempt.
func (t Target) request(ctx context.Context, m Message, now time.Time) (*http.Request, error) {
	var payload any
	switch t.Kind {
	case Slack:
		payload = map[string]any{"text": slackText(m), "unfurl_links": false}
	case Discord:
		payload = map[string]any{"content": discordText(m), "allowed_mentions": map[string]any{"parse": []string{}}}
	default:
		payload = webhookPayload(m)
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, bytes.NewReader(b))
	if err != nil {
		return nil, withoutURL(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "IncidentLens")
	if t.Kind == Webhook {
		req.Header.Set("webhook-id", m.ID)
		req.Header.Set("webhook-timestamp", strconv.FormatInt(now.Unix(), 10))
		if t.secret != nil {
			req.Header.Set("webhook-signature", sign(t.secret, m.ID, now, b))
		}
	}
	return req, nil
}

// sign follows https://www.standardwebhooks.com, so a receiver can check a
// message with any of its libraries.
func sign(key []byte, id string, at time.Time, body []byte) string {
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "%s.%d.", id, at.Unix())
	mac.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

type webhookData struct {
	IncidentID    int64      `json:"incident_id"`
	Title         string     `json:"title"`
	Service       string     `json:"service"`
	Environment   string     `json:"environment"`
	Kind          string     `json:"kind"`
	Status        string     `json:"status"`
	OpenedAt      time.Time  `json:"opened_at"`
	ResolvedAt    *time.Time `json:"resolved_at"`
	PeakErrorRate float64    `json:"peak_error_rate"`
	PeakP95Ms     *float64   `json:"peak_p95_ms"`
	Detail        string     `json:"detail"`
	Summary       string     `json:"summary"`
	URL           string     `json:"url,omitempty"`
}

func webhookPayload(m Message) any {
	out := struct {
		Type      string    `json:"type"`
		Timestamp time.Time `json:"timestamp"`
		Data      any       `json:"data"`
	}{Type: "test", Timestamp: m.Time.UTC(), Data: map[string]string{"text": testText}}
	if i := m.Incident; i != nil {
		service, env := telemetry.SplitServiceKey(i.Service)
		out.Type = "incident." + m.Kind
		out.Data = webhookData{
			IncidentID: i.IncidentID, Title: i.Title, Service: service, Environment: orProduction(env), Kind: i.Kind, Status: i.Status,
			OpenedAt: i.OpenedAt.UTC(), ResolvedAt: i.ResolvedAt, PeakErrorRate: i.PeakErrorRate, PeakP95Ms: i.PeakP95Ms,
			Detail: m.Detail, Summary: m.Summary, URL: m.Link,
		}
	}
	return out
}

func slackText(m Message) string {
	if m.Incident == nil {
		return testText
	}
	clock := func(t time.Time) string {
		return fmt.Sprintf("<!date^%d^{time}|%s UTC>", t.Unix(), t.UTC().Format("15:04"))
	}
	text := text(m, "*", plain(strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")), clock)
	if m.Link != "" {
		text += "\n<" + m.Link + "|Open the incident>"
	}
	return text
}

func discordText(m Message) string {
	if m.Incident == nil {
		return testText
	}
	clock := func(t time.Time) string { return fmt.Sprintf("<t:%d:t>", t.Unix()) }
	escape := plain(strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "~", `\~`, "`", "\\`", "|", `\|`, "<", `\<`, ">", `\>`, "[", `\[`))
	text := text(m, "**", escape, clock)
	if m.Link != "" {
		text += "\n<" + m.Link + ">" // the brackets keep Discord from adding a preview
	}
	return text
}

// plain returns the escaping for text that may come from telemetry. Such text
// stays on its line, and an address in it does not become a link.
func plain(marks *strings.Replacer) func(string) string {
	return func(s string) string {
		s = strings.Join(strings.Fields(s), " ")
		return marks.Replace(strings.ReplaceAll(s, "://", ": //"))
	}
}

// text lays a message out in lines: what happened, what was seen, and where
// the fault most likely is. bold is the mark around bold text. escape keeps
// text that came from telemetry from being read as formatting or a mention.
func text(m Message, bold string, escape func(string) string, clock func(time.Time) string) string {
	i := m.Incident
	head, seen := i.Title, ""
	switch m.Kind {
	case "opened":
		seen = fmt.Sprintf("Since %s. %s.", clock(i.FirstWindow), escape(sentence(m.Detail)))
	case "closed":
		head = "Closed by hand: " + head
		seen = lasted(i)
	default:
		head = "Resolved: " + head
		seen = lasted(i)
	}
	mark := "🟢"
	if m.Kind == "opened" {
		mark = "🔴"
	}
	lines := []string{mark + " " + bold + escape(head) + bold, seen}
	if m.Summary != "" {
		s := []rune(m.Summary)
		if len(s) > maxSummary {
			s = append(s[:maxSummary], '…')
		}
		lines = append(lines, escape(string(s)))
	}
	return strings.Join(lines, "\n")
}

func lasted(i *incidents.Incident) string {
	s := "It has ended."
	if i.ResolvedAt != nil {
		s = fmt.Sprintf("Lasted %s.", length(i.ResolvedAt.Sub(i.OpenedAt)))
	}
	if i.Kind == incidents.KindSilence {
		return s
	}
	s += fmt.Sprintf(" At worst %s of requests failed", incidents.Percent(i.PeakErrorRate))
	if i.PeakP95Ms != nil {
		s += fmt.Sprintf(" and 95%% took up to %s", latency(*i.PeakP95Ms))
	}
	return s + "."
}

// length writes a duration the way the dashboard does.
func length(d time.Duration) string {
	s := int(max(d, 0).Round(time.Second).Seconds())
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm %ds", s/60, s%60)
	}
	return fmt.Sprintf("%dh %dm", s/3600, s%3600/60)
}

func latency(ms float64) string {
	if ms >= 1000 {
		return strconv.FormatFloat(ms/1000, 'f', 1, 64) + " s"
	}
	return strconv.FormatFloat(ms, 'f', 0, 64) + " ms"
}

func sentence(s string) string {
	s = strings.TrimSuffix(s, ".")
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func orProduction(env string) string {
	if env == "" {
		return "production"
	}
	return env
}
