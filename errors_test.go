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

const internalError = `{"title":"Internal Server Error","status":500,"code":"internalError"}`

func TestErrors(t *testing.T) {
	logs := captureLogs(t)
	api := newAPI()
	errMissing := Error(401, "missingToken")
	errMaintenance := Error(503, "maintenance")
	auth := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Header.Get("Authorization") {
			case "":
				api.WriteError(w, r, fmt.Errorf("auth: %w", errMissing))
			case "broken":
				api.WriteError(w, r, errors.New("token store down"))
			case "expired":
				api.WriteError(w, r, Error(401, "expiredToken"))
			default:
				next.ServeHTTP(w, r)
			}
		})
	}
	secured := api.Group().Use(auth).Errors(errMissing)
	secured.Route(http.MethodGet, "/missing", returns(struct{}{}, fmt.Errorf("thing 3: db password is hunter2: %w", errNotFound))).Errors(errNotFound)
	secured.Route(http.MethodGet, "/plain", returns(struct{}{}, errNotFound)).Errors(errNotFound)
	secured.Route(http.MethodGet, "/internal", returns(struct{}{}, errors.New("db password is hunter2")))
	secured.Route(http.MethodGet, "/undeclared", returns(struct{}{}, errNotFound))
	secured.Route(http.MethodGet, "/rally", returns(struct{}{}, Error(400, "bad")))
	secured.Route(http.MethodGet, "/validation", returns(struct{}{}, Error(400, "validationFailed")))
	secured.Route(http.MethodGet, "/other", returns(struct{}{}, Error(404, "otherThing"))).Errors(errNotFound)
	secured.Route(http.MethodGet, "/status", returns(struct{}{}, Error(409, "noSuchThing"))).Errors(errNotFound)
	secured.Route(http.MethodGet, "/maintenance", noop).Errors(errMaintenance)
	gate := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gate") == "" {
				next.ServeHTTP(w, r)
				return
			}
			api.WriteError(w, r, errMaintenance)
		})
	}
	mux := http.NewServeMux()
	mux.Handle("/", gate(api))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { api.WriteError(w, r, errMaintenance) })
	const maintenance = `{"title":"Service Unavailable","status":503,"code":"maintenance"}`
	for _, c := range []struct {
		target, token, gate string
		status              int
		body, logged        string
	}{
		{"/missing", "", "", 401, `{"title":"Unauthorized","status":401,"code":"missingToken"}`, ""},
		{"/missing", "broken", "", 500, internalError, "token store down"},
		{"/missing", "ok", "", 404, `{"title":"Not Found","status":404,"code":"noSuchThing"}`, ""},
		{"/plain", "ok", "", 404, `{"title":"Not Found","status":404,"code":"noSuchThing"}`, ""},
		{"/internal", "ok", "", 500, internalError, "hunter2"},
		{"/undeclared", "ok", "", 500, internalError, "undeclared error"},
		{"/missing", "expired", "", 500, internalError, "undeclared error"},
		{"/rally", "ok", "", 500, internalError, "undeclared error"},
		{"/validation", "ok", "", 400, `{"title":"Bad Request","status":400,"code":"validationFailed"}`, ""},
		{"/status", "ok", "", 500, internalError, "undeclared error"},
		{"/other", "ok", "", 500, internalError, "undeclared error"},
		{"/maintenance", "ok", "on", 503, maintenance, ""},
		{"/missing", "ok", "on", 500, internalError, "undeclared error"},
		{"/nowhere", "ok", "on", 503, maintenance, ""},
		{"/healthz", "ok", "", 503, maintenance, ""},
	} {
		logs.Reset()
		w := do(mux, http.MethodGet, c.target, "", "Authorization", c.token, "X-Gate", c.gate)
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
	api.Group().Route(http.MethodGet, "/handler", func(context.Context, struct{}) (struct{}, error) { panic("secret state") })
	api.Group().Route(http.MethodGet, "/abort", func(context.Context, struct{}) (struct{}, error) { panic(http.ErrAbortHandler) })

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
	for want, e := range map[string]errorDetail{
		"maxLength 3 (body /name)":     {Code: "maxLength", Expected: "3", In: "body", Pointer: "/name"},
		"required (query parameter q)": {Code: "required", In: "query", Parameter: "q"},
		"syntax (body)":                {Code: "syntax", In: "body"},
		"format":                       {Code: "format"},
	} {
		if got := e.Error(); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

var errNotFound = Error(404, "noSuchThing")
