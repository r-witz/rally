package rally

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func captureLogs(t *testing.T) *bytes.Buffer {
	logs := &bytes.Buffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return logs
}

const internalError = `{"title":"Internal Server Error","status":500,"detail":"unexpected error occurred"}`

func TestErrors(t *testing.T) {
	logs := captureLogs(t)
	api := newAPI()
	errMissing := Error(401, "missing token")
	auth := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Header.Get("Authorization") {
			case "":
				WriteError(w, r, fmt.Errorf("auth: %w", errMissing))
			case "broken":
				WriteError(w, r, errors.New("token store down"))
			default:
				next.ServeHTTP(w, r)
			}
		})
	}
	errNotFound := Error(404, "no such thing")
	secured := api.Group().Use(auth).Errors(errMissing)
	secured.Route(http.MethodGet, "/missing", func(ctx context.Context, in struct{}) (struct{}, error) {
		return struct{}{}, fmt.Errorf("thing 3: %w", errNotFound)
	}).Errors(errNotFound)
	secured.Route(http.MethodGet, "/plain", func(ctx context.Context, in struct{}) (struct{}, error) {
		return struct{}{}, errNotFound
	}).Errors(errNotFound)
	secured.Route(http.MethodGet, "/internal", func(ctx context.Context, in struct{}) (struct{}, error) {
		return struct{}{}, errors.New("db password is hunter2")
	})
	secured.Route(http.MethodGet, "/undeclared", func(ctx context.Context, in struct{}) (struct{}, error) {
		return struct{}{}, errNotFound
	})
	secured.Route(http.MethodGet, "/rally", func(ctx context.Context, in struct{}) (struct{}, error) {
		return struct{}{}, Error(400, "bad")
	})
	for _, c := range []struct {
		target, token string
		status        int
		body, logged  string
	}{
		{"/missing", "", 401, `{"title":"Unauthorized","status":401,"detail":"auth: missing token"}`, ""},
		{"/missing", "broken", 500, internalError, "token store down"},
		{"/missing", "ok", 404, `{"title":"Not Found","status":404,"detail":"thing 3: no such thing"}`, ""},
		{"/plain", "ok", 404, `{"title":"Not Found","status":404,"detail":"no such thing"}`, ""},
		{"/internal", "ok", 500, internalError, "hunter2"},
		{"/undeclared", "ok", 500, internalError, "undeclared error"},
		{"/rally", "ok", 400, `{"title":"Bad Request","status":400,"detail":"bad"}`, ""},
	} {
		logs.Reset()
		w := do(api, http.MethodGet, c.target, "", "Authorization", c.token)
		if w.Code != c.status || w.Body.String() != c.body || w.Header().Get("Content-Type") != "application/problem+json" {
			t.Errorf("%s with token %q: %d %v %s", c.target, c.token, w.Code, w.Header(), w.Body.String())
		}
		if (c.logged == "") != (logs.Len() == 0) || !strings.Contains(logs.String(), c.logged) {
			t.Errorf("%s with token %q: logs %q, want the cause %q and only for a 500", c.target, c.token, logs.String(), c.logged)
		}
	}
}

type account struct{ Name string }

func TestBearer(t *testing.T) {
	errDown := Error(503, "token store down")
	api := newAPI()
	api.Route(http.MethodGet, "/public", noop)
	private := api.Group().Use(Bearer(func(ctx context.Context, token string) (account, error) {
		switch token {
		case "ada":
			return account{"Ada"}, nil
		case "down":
			return account{}, errDown
		}
		return account{}, errors.New("unknown")
	})).Errors(errDown)
	private.Route(http.MethodGet, "/me", func(ctx context.Context, in struct {
		Me account `auth:"bearer"`
	}) (struct {
		Name string `json:"name"`
	}, error) {
		return struct {
			Name string `json:"name"`
		}{in.Me.Name}, nil
	})
	private.Route(http.MethodDelete, "/me", noop)
	for _, c := range []struct {
		auth          []string
		status        int
		body, wwwAuth string
	}{
		{nil, 401, `{"title":"Unauthorized","status":401,"detail":"missing bearer token"}`, "Bearer"},
		{[]string{"Basic YWRhOg=="}, 401, `{"title":"Unauthorized","status":401,"detail":"missing bearer token"}`, "Bearer"},
		{[]string{"Bearer"}, 401, `{"title":"Unauthorized","status":401,"detail":"missing bearer token"}`, "Bearer"},
		{[]string{"Bearer ada", "Bearer ada"}, 401, `{"title":"Unauthorized","status":401,"detail":"missing bearer token"}`, "Bearer"},
		{[]string{"Bearer eve"}, 401, `{"title":"Unauthorized","status":401,"detail":"invalid bearer token"}`, `Bearer error="invalid_token"`},
		{[]string{"Bearer down"}, 503, `{"title":"Service Unavailable","status":503,"detail":"token store down"}`, ""},
		{[]string{"Bearer ada"}, 200, `{"name":"Ada"}`, ""},
		{[]string{"bearer  ada"}, 200, `{"name":"Ada"}`, ""},
	} {
		r := httptest.NewRequest(http.MethodGet, "/me", nil)
		r.Header["Authorization"] = c.auth
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		if w.Code != c.status || w.Body.String() != c.body || w.Header().Get("WWW-Authenticate") != c.wwwAuth {
			t.Errorf("%q: %d %v %s", c.auth, w.Code, w.Header(), w.Body.String())
		}
	}
	if w := do(api, http.MethodGet, "/public", ""); w.Code != http.StatusNoContent {
		t.Errorf("public: %d", w.Code)
	}
	doc := docOf(api)
	me := doc.Paths["/me"]["get"]
	if !slices.Equal(slices.Collect(func(yield func(string) bool) {
		for _, s := range me.Security {
			for k := range s {
				yield(k)
			}
		}
	}), []string{"bearer"}) || me.Responses["401"] == nil || me.Responses["503"] == nil || me.RequestBody != nil || len(me.Parameters) != 0 {
		t.Errorf("GET /me: %+v", me)
	}
	if pub := doc.Paths["/public"]["get"]; pub.Security != nil || pub.Responses["401"] != nil {
		t.Errorf("GET /public: %+v", pub)
	}
	if s := doc.Components.SecuritySchemes["bearer"]; s == nil || s.Type != "http" || s.Scheme != "bearer" {
		t.Errorf("security schemes: %+v", doc.Components.SecuritySchemes)
	}
}

func TestPanics(t *testing.T) {
	logs := captureLogs(t)
	api := newAPI()
	api.Route(http.MethodGet, "/handler", func(ctx context.Context, in struct{}) (struct{}, error) {
		panic("secret state")
	})
	api.Route(http.MethodGet, "/abort", func(ctx context.Context, in struct{}) (struct{}, error) {
		panic(http.ErrAbortHandler)
	})

	if w := do(api, "GET", "/handler", ""); w.Code != 500 || w.Body.String() != internalError {
		t.Errorf("panic: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(logs.String(), "msg=panic") || !strings.Contains(logs.String(), "stack=") {
		t.Errorf("panic not logged: %s", logs.String())
	}
	logs.Reset()
	func() {
		defer func() {
			if v := recover(); v != http.ErrAbortHandler {
				t.Errorf("abort: recovered %v, want http.ErrAbortHandler", v)
			}
		}()
		do(api, "GET", "/abort", "")
	}()
	if logs.Len() != 0 {
		t.Errorf("abort: logs %q", logs.String())
	}
}

func TestErrorDetails(t *testing.T) {
	detail := ErrorDetail{Detail: "too long", Code: "maxLength", In: "body", Pointer: "/name"}
	err := Error(http.StatusUnprocessableEntity, "invalid", errors.New("plain"), nil, fmt.Errorf("wrapped: %w", &detail))
	if p := asProblem(err); err.Error() != "invalid" || p.Title != "Unprocessable Entity" || !slices.Equal(p.Errors, []ErrorDetail{{Detail: "plain"}, detail}) {
		t.Errorf("got %+v", p)
	}
	for want, e := range map[string]ErrorDetail{
		"too long (body /name)":       detail,
		"missing (query parameter q)": {Detail: "missing", In: "query", Parameter: "q"},
		"malformed (body)":            {Detail: "malformed", In: "body"},
		"plain":                       {Detail: "plain"},
	} {
		if got := e.Error(); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
