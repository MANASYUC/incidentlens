// Package healthclient is a small typed HTTP client for the API's health
// endpoints. Later, demo services and the traffic generator will use the
// same pattern (base URL + timeout + typed responses) to call each other.
package healthclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/MANASYUC/incidentlens/internal/httpapi"
)

// Client calls an IncidentLens API.
type Client struct {
	baseURL string
	http    *http.Client
}

// New returns a Client for baseURL (e.g. "http://localhost:8080").
// The timeout caps the whole request, including reading the body.
func New(baseURL string, timeout time.Duration) *Client {
	return &Client{baseURL: baseURL, http: &http.Client{Timeout: timeout}}
}

// StatusError is returned when the server answers with an unexpected status.
// Callers can inspect it with errors.As.
type StatusError struct {
	Code int
	Body httpapi.HealthResponse
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("unexpected status %d (status=%q)", e.Code, e.Body.Status)
}

// Health calls GET /healthz.
func (c *Client) Health(ctx context.Context) (httpapi.HealthResponse, error) {
	return c.get(ctx, "/healthz")
}

// Ready calls GET /readyz. A 503 comes back as a *StatusError.
func (c *Client) Ready(ctx context.Context) (httpapi.HealthResponse, error) {
	return c.get(ctx, "/readyz")
}

func (c *Client) get(ctx context.Context, path string) (httpapi.HealthResponse, error) {
	var out httpapi.HealthResponse
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return out, fmt.Errorf("build request: %w", err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return out, fmt.Errorf("GET %s: %w", path, err)
	}
	defer resp.Body.Close()

	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return out, fmt.Errorf("decode %s: %w", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		return out, &StatusError{Code: resp.StatusCode, Body: out}
	}
	return out, nil
}
