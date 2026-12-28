package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const sendTimeout = 10 * time.Second

// client never follows a redirect: a message goes to the address that was
// configured and nowhere else.
var client = &http.Client{
	Timeout:       sendTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// sendError is a failed attempt, in words that are safe to store and show.
type sendError struct {
	msg   string
	final bool          // trying again cannot help
	after time.Duration // the receiver asked for this much time
}

func (e *sendError) Error() string { return e.msg }

func send(ctx context.Context, t Target, m Message) *sendError {
	req, err := t.request(ctx, m, time.Now())
	if err != nil {
		return &sendError{msg: err.Error(), final: true}
	}
	res, err := client.Do(req)
	if err != nil {
		return &sendError{msg: withoutURL(err).Error()}
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return nil
	}
	e := &sendError{msg: fmt.Sprintf("%s answered HTTP %d%s", t.Host, res.StatusCode, reason(t.Kind, body))}
	switch c := res.StatusCode; {
	case c == http.StatusTooManyRequests:
		if s, err := strconv.ParseFloat(res.Header.Get("Retry-After"), 64); err == nil && s > 0 {
			e.after = min(time.Duration(s*float64(time.Second)), time.Hour)
		}
	case c == http.StatusRequestTimeout || c >= 500:
	default:
		e.final = true
	}
	return e
}

var slackCode = regexp.MustCompile(`^[a-z_]{1,60}$`)

// reason is what Slack or Discord said was wrong. Any other server's answer
// is left out, because error pages like to repeat the address.
func reason(kind string, body []byte) string {
	switch kind {
	case Slack:
		if s := strings.TrimSpace(string(body)); slackCode.MatchString(s) {
			return ": " + s
		}
	case Discord:
		var d struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &d) == nil && d.Message != "" && len(d.Message) < 100 {
			return ": " + d.Message
		}
	}
	return ""
}

// withoutURL drops the address that net/http puts into its errors.
func withoutURL(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		if u.Timeout() {
			return fmt.Errorf("no answer within %s", sendTimeout)
		}
		return u.Err
	}
	return err
}
