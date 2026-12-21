package httpapi

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"regexp"
)

// ErrorBody is the shape of every error response:
//
//	{"error": {"code": "invalid_request", "message": "...", "details": [...]}, "request_id": "..."}
type ErrorBody struct {
	Error     ErrorDetail `json:"error"`
	RequestID string      `json:"request_id"`
}

// ErrorDetail describes what went wrong.
type ErrorDetail struct {
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Details []string `json:"details,omitempty"`
}

// WriteError writes a consistent error response.
func WriteError(w http.ResponseWriter, status int, code, msg string, details ...string) {
	writeJSON(w, status, ErrorBody{
		Error:     ErrorDetail{Code: code, Message: msg, Details: details},
		RequestID: w.Header().Get("X-Request-ID"),
	})
}

var requestIDRe = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)

// requestID reuses a well-formed incoming X-Request-ID or makes one, and
// echoes it on the response so logs and errors can be matched up.
func (s *Server) requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if !requestIDRe.MatchString(id) {
			b := make([]byte, 8)
			_, _ = rand.Read(b)
			id = hex.EncodeToString(b)
		}
		w.Header().Set("X-Request-ID", id)
		next.ServeHTTP(w, r)
	})
}

// requireIngestToken guards ingestion. An unset token disables auth, which
// is only acceptable for local experiments; main logs a warning then.
func (s *Server) requireIngestToken(next http.Handler) http.Handler {
	return RequireBearer(s.deps.IngestToken, next)
}

// RequireBearer checks "Authorization: Bearer <token>" in constant time.
// An empty token lets everything through.
func RequireBearer(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			WriteError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
			return
		}
		next.ServeHTTP(w, r)
	})
}
