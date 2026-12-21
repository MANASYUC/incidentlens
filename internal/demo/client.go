package demo

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/MANASYUC/incidentlens/internal/telemetry"
)

// CallResult is the outcome of a traced call to another demo service.
type CallResult struct {
	Status int
	Body   []byte
}

// Call makes a traced HTTP call to a peer service with its own deadline.
// It creates a client span that names the peer (this is how the service map
// learns edges) and injects the traceparent header so the peer's server
// span joins the same trace.
func (rt *Runtime) Call(ctx context.Context, client *http.Client, peer, method, url string, timeout time.Duration, body any) (CallResult, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ctx, span := rt.Tracer.Start(ctx, method+" "+peer,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(telemetry.PeerService(peer)),
	)
	defer span.End()

	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return CallResult{}, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rdr)
	if err != nil {
		return CallResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(req.Header))

	resp, err := client.Do(req)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return CallResult{}, fmt.Errorf("call %s: %w", peer, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))

	span.SetAttributes(telemetry.HTTPStatus(resp.StatusCode))
	if resp.StatusCode >= 500 {
		span.SetStatus(codes.Error, http.StatusText(resp.StatusCode))
	}
	return CallResult{Status: resp.StatusCode, Body: b}, nil
}

// DB runs fn inside a client span for a database operation on the demo
// database. Naming the peer "demo-db" puts the database on the service map.
// An injected DBDelayMS is applied here, inside the span, as if the query
// itself were slow; callers pass the delay into SQL so the DB really waits.
func (rt *Runtime) DB(ctx context.Context, operation string, fn func(ctx context.Context) error) error {
	ctx, span := rt.Tracer.Start(ctx, operation,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(telemetry.PeerService("demo-db")),
	)
	defer span.End()
	if err := fn(ctx); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}
	return nil
}
