package httpapi

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/MANASYUC/incidentlens/internal/alerts"
	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/investigate"
	"github.com/MANASYUC/incidentlens/internal/queue"
	"github.com/MANASYUC/incidentlens/internal/scenarios"
	"github.com/MANASYUC/incidentlens/internal/storage"
	"github.com/MANASYUC/incidentlens/internal/telemetry"
	"github.com/MANASYUC/incidentlens/internal/testdb"
)

var update = flag.Bool("update", false, "rewrite docs/openapi.json")

type object = map[string]any

func loadSpec(t *testing.T) object {
	t.Helper()
	b, err := json.Marshal(OpenAPI("dev", LocalURL))
	if err != nil {
		t.Fatal(err)
	}
	var spec object
	if err := json.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}
	return spec
}

// The copy in docs/ is what people see on GitHub and import into other tools.
func TestSpecInDocsIsCurrent(t *testing.T) {
	want, err := json.MarshalIndent(OpenAPI("dev", LocalURL), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	const path = "../../docs/openapi.json"
	if *update {
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := os.ReadFile(path); string(got) != string(want) {
		t.Error("docs/openapi.json is out of date; run: make openapi")
	}
}

func TestSpecIsConsistent(t *testing.T) {
	spec := loadSpec(t)
	schemas := spec["components"].(object)["schemas"].(object)
	ids := map[string]bool{}
	for path, item := range spec["paths"].(object) {
		for method, o := range item.(object) {
			op := o.(object)
			id, _ := op["operationId"].(string)
			if id == "" || ids[id] {
				t.Errorf("%s %s: operationId %q is missing or used twice", method, path, id)
			}
			ids[id] = true
			if s, _ := op["summary"].(string); s == "" {
				t.Errorf("%s %s has no summary", method, path)
			}
			declared := []string{}
			params, _ := op["parameters"].([]any)
			for _, p := range params {
				if p := p.(object); p["in"] == "path" {
					declared = append(declared, p["name"].(string))
				}
			}
			for _, part := range strings.Split(path, "/") {
				if name, ok := strings.CutPrefix(part, "{"); ok && !slices.Contains(declared, strings.TrimSuffix(name, "}")) {
					t.Errorf("%s %s does not describe %s", method, path, part)
				}
			}
		}
	}
	used := map[string]bool{}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case object:
			if ref, ok := v["$ref"].(string); ok {
				name := strings.TrimPrefix(ref, "#/components/schemas/")
				if used[name] = true; schemas[name] == nil {
					t.Errorf("%s does not exist", ref)
				}
			}
			for _, x := range v {
				walk(x)
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(spec)
	for name := range schemas {
		if !used[name] {
			t.Errorf("schema %s is not used", name)
		}
	}
}

// matches is a small JSON Schema check, for the part of it the spec uses.
func matches(schemas object, schema object, v any, at string) error {
	if ref, ok := schema["$ref"].(string); ok {
		return matches(schemas, schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(object), v, at)
	}
	if any, ok := schema["anyOf"].([]any); ok {
		var err error
		for _, s := range any {
			if err = matches(schemas, s.(object), v, at); err == nil {
				return nil
			}
		}
		return err
	}
	types := []string{}
	switch t := schema["type"].(type) {
	case nil:
		return nil // anything
	case string:
		types = append(types, t)
	case []any:
		for _, x := range t {
			types = append(types, x.(string))
		}
	}
	got := "null"
	switch x := v.(type) {
	case string:
		got = "string"
	case bool:
		got = "boolean"
	case float64:
		if got = "number"; !slices.Contains(types, "number") && x == float64(int64(x)) {
			got = "integer"
		}
	case []any:
		got = "array"
		for i, e := range x {
			if err := matches(schemas, schema["items"].(object), e, fmt.Sprintf("%s[%d]", at, i)); err != nil {
				return err
			}
		}
	case object:
		got = "object"
		props, _ := schema["properties"].(object)
		rest, open := schema["additionalProperties"].(object)
		for k, e := range x {
			s, ok := props[k].(object)
			if !ok && open {
				s, ok = rest, true
			}
			if !ok {
				return fmt.Errorf("%s has %q, which the spec does not mention", at, k)
			}
			if err := matches(schemas, s, e, at+"."+k); err != nil {
				return err
			}
		}
		required, _ := schema["required"].([]any)
		for _, k := range required {
			if _, ok := x[k.(string)]; !ok {
				return fmt.Errorf("%s lacks %q", at, k)
			}
		}
	}
	if !slices.Contains(types, got) {
		return fmt.Errorf("%s is %s, the spec says %v", at, got, types)
	}
	if got == "string" && schema["format"] == "date-time" {
		if _, err := time.Parse(time.RFC3339, v.(string)); err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
	}
	return nil
}

// Every read is answered for a service in trouble, and each answer must be
// what the spec promises.
func TestAnswersMatchTheSpec(t *testing.T) {
	pool := testdb.New(t)
	store := storage.New(pool)
	collector := investigate.NewCollector(pool, incidents.DefaultRules())
	h := NewServer(pool, slog.New(slog.NewTextHandler(io.Discard, nil)), "test").WithDeps(Deps{
		Store: store, Queue: queue.New(pool), Incidents: incidents.NewStore(pool), Evidence: collector,
		Investigations: investigate.NewJobs(pool), AIModel: "stub", Alerts: alerts.NewStore(pool),
		Scenarios: &scenarios.Controller{Pool: pool, Targets: scenarios.Targets{Checkout: "http://127.0.0.1:1"}},
		Auth:      NewAuth("", "admin-token", "", false),
	}).Routes()

	start := time.Now().UTC().Add(-3 * time.Minute).Truncate(30 * time.Second)
	b := telemetry.Batch{SchemaVersion: 1, BatchID: "b"}
	var trace string
	for i := range 40 {
		at := start.Add(time.Duration(i) * 1500 * time.Millisecond)
		trace = fmt.Sprintf("%032x", i+1)
		x := telemetry.Exception{Type: "TimeoutError", Message: "too slow", Stacktrace: "at pay()", Time: at}
		b.Spans = append(b.Spans,
			telemetry.Span{TraceID: trace, SpanID: fmt.Sprintf("%016x", i*2+1), Service: "checkout", Operation: "POST /checkout", Kind: "server",
				StartTime: at, EndTime: at.Add(time.Millisecond), Status: "error", HTTPStatus: 500, Version: "1.0.0", Exceptions: []telemetry.Exception{x}},
			telemetry.Span{TraceID: trace, SpanID: fmt.Sprintf("%016x", i*2+2), ParentSpanID: fmt.Sprintf("%016x", i*2+1), Service: "checkout", Operation: "charge",
				Kind: "client", StartTime: at, EndTime: at.Add(time.Millisecond), Status: "error", PeerService: "payment", Attributes: map[string]string{"k": "v"}})
		b.Logs = append(b.Logs, telemetry.Log{EventID: fmt.Sprint("e", i), Timestamp: at, Service: "checkout", Level: "error", Message: "failed", TraceID: trace, Exception: &x})
	}
	err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		_, err := storage.WriteBatch(t.Context(), tx, &b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecomputeMetrics(t.Context()); err != nil {
		t.Fatal(err)
	}
	d := &incidents.Detector{Pool: pool, Rules: incidents.DefaultRules(), Environment: "test", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := d.EvaluateAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `
		WITH t AS (INSERT INTO alert_targets (target_id, kind, host, after_event_id) VALUES ('t', 'slack', 'hooks.slack.com', 0) RETURNING target_id)
		INSERT INTO alerts (target_id, kind, event_id, incident_id, state, attempts, error) SELECT target_id, e.kind, event_id, incident_id, 'failed', 1, 'no' FROM t, incident_events e WHERE e.kind = 'opened'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO scenario_runs (scenario, params, ends_at) VALUES ('payment_outage', '{}', now())`); err != nil {
		t.Fatal(err)
	}

	spec := loadSpec(t)
	schemas := spec["components"].(object)["schemas"].(object)
	call := func(method, path, url, token string) {
		t.Helper()
		req := httptest.NewRequest(strings.ToUpper(method), url, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		op := spec["paths"].(object)[path].(object)[method].(object)
		answer, ok := op["responses"].(object)[fmt.Sprint(rec.Code)].(object)
		if !ok {
			t.Errorf("%s %s answered %d, which the spec does not mention: %s", method, url, rec.Code, rec.Body)
			return
		}
		content, ok := answer["content"].(object)["application/json"].(object)
		if !ok {
			return
		}
		var v any
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Errorf("%s: %v", url, err)
		} else if err := matches(schemas, content["schema"].(object), v, "answer"); err != nil {
			t.Errorf("%s %s: %v", method, url, err)
		}
	}
	call("post", "/v1/incidents/{id}/investigations", "/v1/incidents/1/investigations", "admin-token")
	tried := 0
	for path, item := range spec["paths"].(object) {
		if item.(object)["get"] == nil {
			continue
		}
		tried++
		url := strings.NewReplacer("{id}", "1", "{traceID}", trace, "{service}", "checkout").Replace(path)
		rec := get(h, url, "")
		if rec.Code != 200 {
			t.Errorf("GET %s = %d %s, want an example to check", url, rec.Code, rec.Body)
		}
		call("get", path, url, "")
	}
	if tried < 15 {
		t.Errorf("only %d reads were checked", tried)
	}
	call("get", "/v1/traces", "/v1/traces?limit=x", "")
	call("get", "/v1/traces/{traceID}", "/v1/traces/"+strings.Repeat("0", 32), "")
	call("post", "/v1/alerts/test", "/v1/alerts/test", "admin-token")
	call("post", "/v1/alerts/test", "/v1/alerts/test", "")
}

// The credentials in the spec are the ones the server asks for.
func TestSpecSaysWhoMayCall(t *testing.T) {
	pool := testdb.New(t)
	h := NewServer(pool, slog.New(slog.NewTextHandler(io.Discard, nil)), "test").WithDeps(Deps{
		Store: storage.New(pool), Queue: queue.New(pool), IngestToken: "ingest-token", Incidents: incidents.NewStore(pool),
		Evidence: investigate.NewCollector(pool, incidents.DefaultRules()), Investigations: investigate.NewJobs(pool), Alerts: alerts.NewStore(pool),
		Scenarios: &scenarios.Controller{Pool: pool, Targets: scenarios.Targets{Checkout: "http://127.0.0.1:1"}},
		Auth:      NewAuth("viewer-token", "admin-token", "", false),
	}).Routes()
	for path, item := range loadSpec(t)["paths"].(object) {
		for method, o := range item.(object) {
			op := o.(object)
			ask := func(token string) int {
				req := httptest.NewRequest(strings.ToUpper(method), strings.NewReplacer("{id}", "1", "{traceID}", "x", "{service}", "s").Replace(path), nil)
				if token != "" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				return rec.Code
			}
			name := method + " " + path
			open := path == "/healthz" || path == "/readyz" || path == "/v1/session"
			if security, _ := op["security"].([]any); open != (security != nil && len(security) == 0) {
				t.Errorf("%s: security = %v", name, op["security"])
			}
			if code := ask(""); !open && code != 401 || code == 404 {
				t.Errorf("%s without a token = %d", name, code)
			}
			sender := strings.Contains(op["description"].(string), "ingest token")
			if code := ask("ingest-token"); !open && sender == (code == 401) {
				t.Errorf("%s with the ingest token = %d, and the spec says %q", name, code, op["description"])
			}
			admin := strings.Contains(op["description"].(string), "admin token")
			if code := ask("viewer-token"); admin != (code == 403) {
				t.Errorf("%s with the viewer's token = %d, and the spec says %q", name, code, op["description"])
			}
		}
	}
}
