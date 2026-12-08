package rally

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func noop(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil }

func handle[I, O any](context.Context, I) (O, error) { var o O; return o, nil }

func returns[O any](o O, err error) func(context.Context, struct{}) (O, error) {
	return func(context.Context, struct{}) (O, error) { return o, err }
}

func docOf(api *API) *document { return api.core.doc }

func TestDocumentServed(t *testing.T) {
	api := newComplexAPI()
	var doc map[string]any
	w := do(api, http.MethodGet, "/openapi.json", "")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" || json.Unmarshal(w.Body.Bytes(), &doc) != nil || doc["openapi"] != "3.2.1" {
		t.Errorf("document: %d %v %s", w.Code, w.Header(), w.Body.String())
	}
	w = do(api, http.MethodGet, "/docs", "")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/html; charset=utf-8" || w.Header().Get("Content-Security-Policy") == "" ||
		!strings.Contains(w.Body.String(), `id="api-reference" data-url="openapi.json"`) {
		t.Errorf("docs: %d %v", w.Code, w.Header())
	}
}

func TestConfig(t *testing.T) {
	api := New(Config{Title: "Private", Version: "1", Description: "About.", Servers: []string{"https://api.example.com/v1"}})
	api.Group().Route(http.MethodPost, "/ping", handle[struct {
		S string `json:"s"`
	}, struct{}])
	for _, path := range []string{"/openapi.json", "/docs"} {
		if w := do(api, http.MethodGet, path, ""); w.Code != http.StatusNotFound || !json.Valid(w.Body.Bytes()) {
			t.Errorf("%s served without Docs: %d %q", path, w.Code, w.Body.String())
		}
	}
	for body, want := range map[string]int{`{"s":"ok"}`: http.StatusNoContent, `{"s":"` + strings.Repeat("a", defaultMaxBody) + `"}`: http.StatusRequestEntityTooLarge} {
		if w := do(api, http.MethodPost, "/ping", body); w.Code != want {
			t.Errorf("body of %d bytes with the default limit: status %d, want %d", len(body), w.Code, want)
		}
	}
	if b := api.OpenAPI(); !strings.Contains(string(b), `"info":{"title":"Private","description":"About.","version":"1"},"servers":[{"url":"https://api.example.com/v1"}]`) {
		t.Errorf("document: %s", b)
	}
	api.Group().Route(http.MethodGet, "/later", noop)
	if b := api.OpenAPI(); !strings.Contains(string(b), "/later") {
		t.Error("a route registered after the document was rendered is missing from it")
	}
}

func TestGroupsAndMiddlewares(t *testing.T) {
	var trace []string
	mw := func(name string) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				trace = append(trace, name)
				next.ServeHTTP(w, r)
			})
		}
	}
	api := newAPI()
	outer := api.Group().Use(mw("outer")).Errors(Error(429, "slowDown"))
	inner := outer.Group().Use(mw("group")).Errors(Error(403, "forbidden")).Group().Use(mw("inner"))
	inner.Route(http.MethodGet, "/v1/ping", returns(message{"pong"}, nil)).Use(mw("route1")).Use(mw("route2"))
	outer.Route(http.MethodGet, "/outside", noop)
	w := do(api, http.MethodGet, "/v1/ping", "")
	if w.Body.String() != `{"msg":"pong"}` || !reflect.DeepEqual(trace, []string{"outer", "group", "inner", "route1", "route2"}) {
		t.Errorf("%s %v", w.Body.String(), trace)
	}
	trace = nil
	if w := do(api, http.MethodGet, "/outside", ""); w.Code != http.StatusNoContent || !reflect.DeepEqual(trace, []string{"outer"}) {
		t.Errorf("outside: %d %v", w.Code, trace)
	}
	op := docOf(api).Paths["/v1/ping"]["get"]
	if op.Responses["403"] == nil || op.Responses["429"] == nil {
		t.Errorf("group errors or tags not documented: %+v", op)
	}
	if outside := docOf(api).Paths["/outside"]["get"]; outside.Responses["403"] != nil || outside.Responses["429"] == nil {
		t.Errorf("errors of a sibling group documented: %+v", outside.Responses)
	}
}

func TestOperationIDs(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodGet, "/notes", noop)
	api.Group().Route(http.MethodPost, "/notes", noop).Doc("Creates a note.").Deprecated()
	api.Group().Route(http.MethodGet, "/user-groups/{id}", handle[itemID, struct{}])
	api.Group().Route(http.MethodGet, "/files/{path...}", handle[struct {
		Path string `path:"path"`
	}, struct{}])
	api.Group().Route(http.MethodGet, "/{$}", noop)
	for path, ops := range map[string]map[string]string{
		"/notes":            {"get": "getNotes", "post": "postNotes"},
		"/user-groups/{id}": {"get": "getUserGroupsById"},
		"/files/{path}":     {"get": "getFilesByPath"},
		"/":                 {"get": "get"},
	} {
		for method, want := range ops {
			if op := docOf(api).Paths[path][method]; op.OperationID != want {
				t.Errorf("%s %s: %q, want %q", method, path, op.OperationID, want)
			}
		}
	}
	if op := docOf(api).Paths["/notes"]["post"]; op.Description != "Creates a note." || !op.Deprecated || op.Responses["204"] == nil {
		t.Errorf("POST /notes: %+v", op)
	}
}

func TestUnknownRoutes(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodGet, "/items/{id}", getItem)
	api.Group().Route(http.MethodPost, "/items", noop)
	api.Group().Route(http.MethodOptions, "/preflight", noop)

	for _, c := range []struct{ method, target, allow, body string }{
		{"GET", "/nope", "", `{"title":"Not Found","status":404,"code":"notFound"}`},
		{"GET", "/items", "POST, OPTIONS", `{"title":"Method Not Allowed","status":405,"code":"methodNotAllowed"}`},
		{"DELETE", "/items/3", "GET, HEAD, OPTIONS", `{"title":"Method Not Allowed","status":405,"code":"methodNotAllowed"}`},
		{"POST", "/openapi.json", "GET, HEAD, OPTIONS", ""},
		{"GET", "/preflight", "OPTIONS", ""},
	} {
		w := do(api, c.method, c.target, "")
		want := http.StatusNotFound
		if c.allow != "" {
			want = http.StatusMethodNotAllowed
		}
		if w.Code != want || w.Header().Get("Content-Type") != "application/problem+json" || w.Header().Get("Allow") != c.allow ||
			(c.body != "" && w.Body.String() != c.body) {
			t.Errorf("%s %s: %d %v %s", c.method, c.target, w.Code, w.Header(), w.Body.String())
		}
	}
	if w := do(api, "OPTIONS", "/items/3", ""); w.Code != http.StatusNoContent || w.Header().Get("Allow") != "GET, HEAD, OPTIONS" || w.Body.Len() != 0 {
		t.Errorf("OPTIONS /items/3: %d %v %s", w.Code, w.Header(), w.Body.String())
	}
	if w := do(api, "OPTIONS", "/nope", ""); w.Code != http.StatusNotFound {
		t.Errorf("OPTIONS /nope: %d", w.Code)
	}
	for accept, want := range map[string]int{
		"application/json": 200, "*/*": 200, "application/*": 200, "text/html, */*;q=0.8": 200, "application/json;q=0.5, text/html": 200,
		"text/html": 406, "application/json;q=0": 406, "*/*, application/json;q=0": 406, "application/*;q=0.000": 406, "application/xml, application/*;q=0, */*": 406,
	} {
		w := do(api, "GET", "/items/3", "", "Accept", accept)
		if w.Code != want || want == 406 && w.Header().Get("Content-Type") != "application/problem+json" {
			t.Errorf("Accept %q: %d %s, want %d", accept, w.Code, w.Body.String(), want)
		}
	}
	if w := do(api, "GET", "/items/3", ""); w.Code != 200 || w.Body.String() != `{"id":3}` {
		t.Errorf("GET /items/3: %d %s", w.Code, w.Body.String())
	}
}

func TestDocumentError(t *testing.T) {
	type withDefault struct {
		S string `json:"s" default:"x"`
	}
	for name, corrupt := range map[string]func(api *API){
		"parameter": func(api *API) { docOf(api).Paths["/x"]["get"].Parameters[0].Schema.Default = code{"bad"} },
		"property":  func(api *API) { api.core.registry.schemas["withDefault"].Properties[0].schema.Default = code{"bad"} },
	} {
		api := newAPI()
		api.Group().Route(http.MethodGet, "/x", handle[struct {
			C code `query:"c" default:"ok"`
		}, struct{}])
		routeBody[withDefault](api)
		corrupt(api)
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic for a document that cannot be encoded", name)
				}
			}()
			api.OpenAPI()
		}()
	}
}

type complexInput struct {
	ID     string `path:"id"`
	Search string `query:"search" minLength:"3"`
	Sort   string `query:"sort" enum:"asc,desc" default:"asc"`
	Page   int    `query:"page" minimum:"1" default:"1"`
	complexBody
}

type complexResult struct {
	String string    `json:"string"`
	Time   time.Time `json:"time"`
}

type complexOutput struct {
	ID      string        `json:"id"`
	Result  complexResult `json:"result"`
	Message string        `json:"message"`
	Sort    string        `json:"sort"`
	Page    int           `json:"page"`
}

func newComplexAPI() *API {
	api := newAPI()
	api.Group().Route(http.MethodPost, "/complex/{id}", postComplex)
	return api
}

func postComplex(ctx context.Context, in complexInput) (complexOutput, error) {
	return complexOutput{ID: in.ID, Result: complexResult{in.String, in.Time}, Message: "Created", Sort: in.Sort, Page: in.Page}, nil
}

type message struct {
	Msg string `json:"msg"`
}

type itemID struct {
	ID int `path:"id"`
}

type item struct {
	ID int `json:"id"`
}

func getItem(_ context.Context, in itemID) (item, error) { return item(in), nil }
