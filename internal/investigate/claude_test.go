package investigate

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// fakeAPI answers /v1/messages with a canned response and records the
// request body.
func fakeAPI(t *testing.T, status int, body string) (*httptest.Server, *map[string]any, *http.Header) {
	t.Helper()
	var got map[string]any
	var hdr http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		hdr = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, &got, &hdr
}

func message(stop, text string) string {
	b, _ := json.Marshal(map[string]any{
		"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-opus-5-6",
		"content":     []any{map[string]any{"type": "text", "text": text}},
		"stop_reason": stop, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": 1200, "output_tokens": 300},
	})
	return string(b)
}

func claudeFor(url string) *Claude {
	return NewClaude("", "", option.WithBaseURL(url), option.WithAPIKey("test-key"), option.WithMaxRetries(0))
}

func TestClaudeSendsBundleAndParsesReport(t *testing.T) {
	want := Report{
		Summary:        "payment's errors start inside payment.",
		ObservedImpact: Statement{Text: "Error rate peaked at 82.7%.", EvidenceIDs: []string{"metric:payment@2026-12-22T17:45:30Z"}},
		Hypotheses:     []Hypothesis{{Description: "d", Confidence: High, EvidenceIDs: []string{"log:abc"}, Reasoning: "r"}},
	}
	out, _ := json.Marshal(want)
	srv, got, hdr := fakeAPI(t, 200, message("end_turn", string(out)))

	res, err := claudeFor(srv.URL).Investigate(context.Background(), evidence())
	if err != nil {
		t.Fatal(err)
	}
	if res.Report.Summary != want.Summary || res.Report.Hypotheses[0].EvidenceIDs[0] != "log:abc" {
		t.Errorf("report = %+v", res.Report)
	}
	if res.InputTokens != 1200 || res.OutputTokens != 300 || res.Model != "claude-opus-5-6" {
		t.Errorf("usage/model = %+v", res)
	}
	req := *got
	if req["model"] != DefaultModel || req["fallbacks"] != "default" {
		t.Errorf("model %v, fallbacks %v", req["model"], req["fallbacks"])
	}
	if !strings.Contains(hdr.Get("anthropic-beta"), "server-side-fallback-2026-07-01") {
		t.Errorf("beta header = %q", hdr.Get("anthropic-beta"))
	}
	oc, _ := req["output_config"].(map[string]any)
	if oc["effort"] != "medium" || oc["format"] == nil {
		t.Errorf("output_config = %v", oc)
	}
	var msgs []struct {
		Content []struct{ Text string } `json:"content"`
	}
	b, _ := json.Marshal(req["messages"])
	_ = json.Unmarshal(b, &msgs)
	if len(msgs) != 1 || !strings.Contains(msgs[0].Content[0].Text, "<evidence>") ||
		!strings.Contains(msgs[0].Content[0].Text, "payment provider unavailable") {
		t.Error("the evidence bundle should be in the user message")
	}
}

func TestClaudeFailures(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		retryable bool
		msg       string
	}{
		{"overloaded", 529, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`, true, "529"},
		{"rate limited", 429, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`, true, "429"},
		{"bad key", 401, `{"type":"error","error":{"type":"authentication_error","message":"no"}}`, false, "ANTHROPIC_API_KEY"},
		{"refusal", 200, message("refusal", ""), false, "declined"},
		{"cut off", 200, message("max_tokens", `{"summary":`), false, "cut off"},
		{"not json", 200, message("end_turn", "I think it was the database."), false, "not a valid report"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, _, _ := fakeAPI(t, c.status, c.body)
			_, err := claudeFor(srv.URL).Investigate(context.Background(), evidence())
			if err == nil {
				t.Fatal("expected an error")
			}
			if Retryable(err) != c.retryable || !strings.Contains(err.Error(), c.msg) {
				t.Errorf("err = %v (retryable %v), want retryable=%v containing %q", err, Retryable(err), c.retryable, c.msg)
			}
		})
	}
}
