package httpapi

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Role is what a caller may do. Ingestion is separate: INGEST_TOKEN can
// send telemetry but never read it, and no role here can send telemetry.
type Role int

const (
	RoleNone   Role = iota
	RoleViewer      // read telemetry, incidents and reports
	RoleAdmin       // also start demo scenarios and AI investigations
)

func (r Role) String() string {
	return [...]string{"none", "viewer", "admin"}[r]
}

const (
	sessionCookie = "incidentlens_session"
	// SessionTTL is how long a dashboard sign-in lasts.
	SessionTTL = 12 * time.Hour

	maxSignInFailures = 10
	signInWindow      = time.Minute
)

// Auth decides who may call the API. A caller proves its role with a bearer
// token (scripts) or with the session cookie POST /v1/session sets
// (the dashboard).
type Auth struct {
	// DashboardToken protects every read. Empty leaves reads open, which is
	// for local development only.
	DashboardToken string
	// AdminToken protects the actions. Empty turns them off.
	AdminToken string
	// SessionKey signs session cookies. NewAuth makes a random one when none
	// is configured, so sessions then end when the API restarts.
	SessionKey []byte
	// TrustProxy reads the client address and scheme from the
	// X-Forwarded-* headers. Set it only behind a proxy that overwrites them.
	TrustProxy bool

	now      func() time.Time
	mu       sync.Mutex
	failures map[string]*failureCount
}

type failureCount struct {
	n     int
	since time.Time
}

// NewAuth returns an Auth.
func NewAuth(dashboardToken, adminToken, sessionSecret string, trustProxy bool) *Auth {
	key := []byte(sessionSecret)
	if len(key) == 0 {
		key = make([]byte, 32)
		_, _ = rand.Read(key)
	}
	return &Auth{DashboardToken: dashboardToken, AdminToken: adminToken, SessionKey: key,
		TrustProxy: trustProxy, now: time.Now, failures: map[string]*failureCount{}}
}

// sameToken compares in constant time. An empty expected token matches nothing.
func sameToken(got, want string) bool {
	return want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func (a *Auth) roleForToken(token string) Role {
	switch {
	case sameToken(token, a.AdminToken):
		return RoleAdmin
	case sameToken(token, a.DashboardToken):
		return RoleViewer
	}
	return RoleNone
}

// credentialRole is the role the request proves. An Authorization header
// always decides on its own, so a wrong token is never rescued by a cookie.
func (a *Auth) credentialRole(r *http.Request) Role {
	if h := r.Header.Get("Authorization"); h != "" {
		token, ok := strings.CutPrefix(h, "Bearer ")
		if !ok {
			return RoleNone
		}
		return a.roleForToken(token)
	}
	if c, err := r.Cookie(sessionCookie); err == nil {
		return a.verify(c.Value)
	}
	return RoleNone
}

// sign makes a session value: role.expiry.mac. The mac also covers the
// token the role came from, so changing a token ends its sessions.
func (a *Auth) sign(role Role, expires time.Time) string {
	body := fmt.Sprintf("%s.%d", role, expires.Unix())
	return body + "." + a.mac(role, body)
}

func (a *Auth) mac(role Role, body string) string {
	token := a.DashboardToken
	if role == RoleAdmin {
		token = a.AdminToken
	}
	sum := sha256.Sum256([]byte(token))
	m := hmac.New(sha256.New, a.SessionKey)
	m.Write([]byte(body))
	m.Write(sum[:])
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (a *Auth) verify(value string) Role {
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		return RoleNone
	}
	var role Role
	switch {
	case parts[0] == RoleViewer.String() && a.DashboardToken != "":
		role = RoleViewer
	case parts[0] == RoleAdmin.String() && a.AdminToken != "":
		role = RoleAdmin
	default:
		return RoleNone
	}
	if !hmac.Equal([]byte(parts[2]), []byte(a.mac(role, parts[0]+"."+parts[1]))) {
		return RoleNone
	}
	expires, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || a.now().Unix() >= expires {
		return RoleNone
	}
	return role
}

// public lists the only requests that need no role. Everything else is
// denied by default, so a new route cannot be exposed by forgetting a check.
func public(r *http.Request) bool {
	switch r.URL.Path {
	case "/healthz", "/readyz", "/v1/session":
		return true
	case "/v1/telemetry/batches": // has its own check, the ingest token
		return true
	}
	return false
}

// requireRead lets a request through when reads are open or the caller has a role.
func (a *Auth) requireRead(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.DashboardToken != "" && !public(r) && a.credentialRole(r) == RoleNone {
			WriteError(w, http.StatusUnauthorized, "unauthorized", "sign in, or send a valid bearer token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireAdmin guards the actions: 401 without a valid credential, 403 with
// one that may only read.
func (a *Auth) requireAdmin(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch a.credentialRole(r) {
		case RoleAdmin:
			next(w, r)
		case RoleViewer:
			WriteError(w, http.StatusForbidden, "forbidden", "this action needs the admin token")
		default:
			WriteError(w, http.StatusUnauthorized, "unauthorized", "this action needs the admin token")
		}
	})
}

func (a *Auth) clientIP(r *http.Request) string {
	if a.TrustProxy {
		// The proxy appends the address it saw, so only the last entry is
		// one a client cannot choose.
		if v := r.Header.Values("X-Forwarded-For"); len(v) > 0 {
			parts := strings.Split(v[len(v)-1], ",")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (a *Auth) https(r *http.Request) bool {
	return r.TLS != nil || a.TrustProxy && r.Header.Get("X-Forwarded-Proto") == "https"
}

// blocked reports whether this client has failed too often recently.
func (a *Auth) blocked(ip string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.failures[ip]
	return f != nil && a.now().Sub(f.since) < signInWindow && f.n >= maxSignInFailures
}

func (a *Auth) recordFailure(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	// Forget old entries here, so the map cannot grow without bound.
	for k, f := range a.failures {
		if now.Sub(f.since) >= signInWindow {
			delete(a.failures, k)
		}
	}
	if a.failures[ip] == nil {
		a.failures[ip] = &failureCount{since: now}
	}
	a.failures[ip].n++
}

// SessionResponse is the body of every /v1/session response.
type SessionResponse struct {
	// AuthRequired is false when reads are open (local development).
	AuthRequired bool   `json:"auth_required"`
	Role         string `json:"role"`
	// Demo says whether this server has the demo scenario controls.
	Demo bool `json:"demo"`
}

func (s *Server) session(role Role) SessionResponse {
	return SessionResponse{AuthRequired: s.auth.DashboardToken != "", Role: role.String(), Demo: s.demoEnabled()}
}

func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.session(s.auth.credentialRole(r)))
}

// SignInRequest is the body of POST /v1/session.
type SignInRequest struct {
	Token string `json:"token"` // the dashboard or the admin token
}

// handleSignIn exchanges a token for a session cookie. The cookie is
// HttpOnly, so page scripts never hold a credential.
func (s *Server) handleSignIn(w http.ResponseWriter, r *http.Request) {
	ip := s.auth.clientIP(r)
	if s.auth.blocked(ip) {
		w.Header().Set("Retry-After", strconv.Itoa(int(signInWindow.Seconds())))
		WriteError(w, http.StatusTooManyRequests, "too_many_attempts", "too many failed sign-ins; wait a minute")
		return
	}
	var req SignInRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_json", `body must be {"token": "..."}`)
		return
	}
	role := s.auth.roleForToken(req.Token)
	if role == RoleNone {
		s.auth.recordFailure(ip)
		s.logger.Warn("sign-in failed", "client", ip)
		WriteError(w, http.StatusUnauthorized, "unauthorized", "that token is not valid")
		return
	}
	s.setSession(w, r, s.auth.sign(role, s.auth.now().Add(SessionTTL)), int(SessionTTL.Seconds()))
	s.logger.Info("signed in", "role", role.String(), "client", ip)
	writeJSON(w, http.StatusOK, s.session(role))
}

func (s *Server) handleSignOut(w http.ResponseWriter, r *http.Request) {
	s.setSession(w, r, "", -1)
	writeJSON(w, http.StatusOK, s.session(RoleNone))
}

func (s *Server) setSession(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	//nolint:gosec // Secure is set whenever the browser came over HTTPS
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: s.auth.https(r)})
}
