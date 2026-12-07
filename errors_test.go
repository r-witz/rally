package rally

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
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
		return struct{}{}, fmt.Errorf("thing 3: db password is hunter2: %w", errNotFound)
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
		{"/missing", "", 401, `{"title":"Unauthorized","status":401,"detail":"missing token"}`, ""},
		{"/missing", "broken", 500, internalError, "token store down"},
		{"/missing", "ok", 404, `{"title":"Not Found","status":404,"detail":"no such thing"}`, ""},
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

func TestErrorDetailText(t *testing.T) {
	detail := errorDetail{Detail: "too long", Code: "maxLength", In: "body", Pointer: "/name"}
	for want, e := range map[string]errorDetail{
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
