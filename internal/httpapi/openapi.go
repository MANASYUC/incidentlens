package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// LocalURL is where deploy/ serves the API on the machine it runs on.
const LocalURL = "http://localhost:8088/api"

type schema map[string]any

// handleOpenAPI serves the description with the address it was asked at.
func (s *Server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	server := "/"
	if s.auth.TrustProxy { // deploy/'s proxy serves the API below /api
		server = "/api"
	}
	writeJSON(w, http.StatusOK, OpenAPI(s.version, server))
}

// OpenAPI describes every operation in the OpenAPI 3.1 format, for tools that
// make clients, docs and tests from it. Types come from the Go types that the
// handlers encode, so a field cannot be missing here.
func OpenAPI(version, server string) map[string]any {
	types := &schemas{byName: map[string]schema{}, types: map[string]reflect.Type{}}
	paths := map[string]map[string]any{}
	tags := []schema{}
	for _, op := range NewServer(nil, nil, version).operations() {
		method, path, _ := strings.Cut(op.pattern, " ")
		if len(tags) == 0 || tags[len(tags)-1]["name"] != op.tag {
			tags = append(tags, schema{"name": op.tag})
		}
		if paths[path] == nil {
			paths[path] = map[string]any{}
		}
		paths[path][strings.ToLower(method)] = op.describe(types)
	}
	return map[string]any{
		"openapi": "3.1.0",
		"info": schema{
			"title":       "IncidentLens API",
			"version":     version,
			"description": "Finds incidents in OpenTelemetry data and says what probably caused them. The guide with examples is docs/api.md in the repository.",
		},
		"servers": []schema{{"url": server}},
		"tags":    tags,
		"paths":   paths,
		"components": schema{
			"schemas": types.byName,
			"securitySchemes": schema{
				"token":       schema{"type": "http", "scheme": "bearer", "description": "The dashboard token (reads) or the admin token (reads and actions)."},
				"session":     schema{"type": "apiKey", "in": "cookie", "name": sessionCookie, "description": "Set by signing in."},
				"ingestToken": schema{"type": "http", "scheme": "bearer", "description": "The ingest token. It can send telemetry and nothing else."},
			},
		},
	}
}

var pathParamRe = regexp.MustCompile(`\{(\w+)\}`)

func (op operation) describe(types *schemas) schema {
	fails := append([]int{500}, op.fails...)
	who, security := "", []schema{{"token": []string{}}, {"session": []string{}}}
	switch op.access {
	case forEveryone:
		who, security = "Needs no token.", []schema{}
	case forReaders:
		who = "Needs any sign-in."
		fails = append(fails, http.StatusUnauthorized)
	case forAdmins:
		who = "Needs the admin token."
		fails = append(fails, http.StatusUnauthorized, http.StatusForbidden)
	case forSenders:
		who, security = "Needs the ingest token.", []schema{{"ingestToken": []string{}}}
		fails = append(fails, http.StatusUnauthorized)
	}

	parameters := []schema{}
	for _, m := range pathParamRe.FindAllStringSubmatch(op.pattern, -1) {
		s := schema{"type": "string"}
		switch m[1] {
		case "id":
			s = schema{"type": "integer", "format": "int64", "minimum": 1}
		case "traceID":
			s["pattern"] = traceIDRe.String()
		}
		parameters = append(parameters, schema{"name": m[1], "in": "path", "required": true, "schema": s})
	}
	for _, p := range op.query {
		parameters = append(parameters, schema{"name": p.name, "in": "query", "description": p.about, "schema": p.schema})
	}
	if len(parameters) > 0 || op.body != nil {
		fails = append(fails, http.StatusBadRequest)
	}

	responses := schema{}
	for status, v := range op.returns {
		r := schema{"description": http.StatusText(status)}
		switch v.(type) {
		case nil:
		case text:
			r["content"] = schema{"text/plain": schema{"schema": schema{"type": "string"}}}
		default:
			r["content"] = schema{"application/json": schema{"schema": types.of(reflect.TypeOf(v))}}
		}
		responses[strconv.Itoa(status)] = r
	}
	for _, status := range fails {
		if op.returns[status] == nil {
			responses[strconv.Itoa(status)] = schema{"description": http.StatusText(status),
				"content": schema{"application/json": schema{"schema": types.of(reflect.TypeFor[ErrorBody]())}}}
		}
	}

	out := schema{"operationId": op.id, "tags": []string{op.tag}, "summary": op.summary, "description": op.about + " " + who,
		"security": security, "responses": responses}
	if len(parameters) > 0 {
		out["parameters"] = parameters
	}
	if op.body != nil {
		out["requestBody"] = schema{"required": true,
			"content": schema{"application/json": schema{"schema": types.of(reflect.TypeOf(op.body))}}}
	}
	return out
}

// schemas collects the named types that the operations use.
type schemas struct {
	byName map[string]schema
	types  map[string]reflect.Type
}

// of describes how encoding/json writes a value of type t.
func (c *schemas) of(t reflect.Type) schema {
	switch t {
	case reflect.TypeFor[time.Time]():
		return schema{"type": "string", "format": "date-time"}
	case reflect.TypeFor[json.RawMessage]():
		return schema{}
	}
	switch t.Kind() {
	case reflect.Pointer:
		return c.of(t.Elem())
	case reflect.Interface:
		return schema{}
	case reflect.String:
		return schema{"type": "string"}
	case reflect.Bool:
		return schema{"type": "boolean"}
	case reflect.Int, reflect.Int64:
		return schema{"type": "integer", "format": "int64"}
	case reflect.Float64:
		return schema{"type": "number", "format": "double"}
	case reflect.Slice:
		return schema{"type": "array", "items": c.of(t.Elem())}
	case reflect.Map:
		return schema{"type": "object", "additionalProperties": c.of(t.Elem())}
	case reflect.Struct:
		if have := c.types[t.Name()]; have == nil {
			c.types[t.Name()] = t
			c.byName[t.Name()] = c.object(t)
		} else if have != t {
			panic(fmt.Sprintf("the API has two types called %s", t.Name()))
		}
		return schema{"$ref": "#/components/schemas/" + t.Name()}
	}
	panic(fmt.Sprintf("cannot describe a %s", t))
}

func (c *schemas) object(t reflect.Type) schema {
	properties, required := schema{}, []string{}
	var add func(reflect.Type)
	add = func(t reflect.Type) {
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		for i := range t.NumField() {
			f := t.Field(i)
			if f.Anonymous {
				add(f.Type)
				continue
			}
			name, options, _ := strings.Cut(f.Tag.Get("json"), ",")
			if !f.IsExported() || name == "-" {
				continue
			}
			s := c.of(f.Type)
			if options == "" { // always there, but a pointer may be null
				required = append(required, name)
				if f.Type.Kind() == reflect.Pointer {
					s = nullable(s)
				}
			}
			properties[name] = s
		}
	}
	add(t)
	return schema{"type": "object", "properties": properties, "required": required}
}

func nullable(s schema) schema {
	if t, ok := s["type"].(string); ok {
		s["type"] = []string{t, "null"}
		return s
	}
	return schema{"anyOf": []schema{s, {"type": "null"}}}
}
