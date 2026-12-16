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
	secured := api.Group().Errors(errMissing)
	secured.Route(http.MethodGet, "/auth", returns(struct{}{}, fmt.Errorf("auth: %w", errMissing)))
	secured.Route(http.MethodGet, "/missing", returns(struct{}{}, fmt.Errorf("thing 3: db password is hunter2: %w", errNotFound))).Errors(errNotFound)
	secured.Route(http.MethodGet, "/plain", returns(struct{}{}, errNotFound)).Errors(errNotFound)
	secured.Route(http.MethodGet, "/internal", returns(struct{}{}, errors.New("db password is hunter2")))
	secured.Route(http.MethodGet, "/undeclared", returns(struct{}{}, errNotFound))
	secured.Route(http.MethodGet, "/rally", returns(struct{}{}, Error(400, "bad")))
	for _, c := range []struct {
		target       string
		status       int
		body, logged string
	}{
		{"/auth", 401, `{"title":"Unauthorized","status":401,"code":"missingToken"}`, ""},
		{"/missing", 404, `{"title":"Not Found","status":404,"code":"noSuchThing"}`, ""},
		{"/plain", 404, `{"title":"Not Found","status":404,"code":"noSuchThing"}`, ""},
		{"/internal", 500, internalError, "hunter2"},
		{"/undeclared", 500, internalError, "undeclared error"},
		{"/rally", 500, internalError, "undeclared error"},
	} {
		logs.Reset()
		w := do(api, http.MethodGet, c.target, "")
		if w.Code != c.status || w.Body.String() != c.body || w.Header().Get("Content-Type") != "application/problem+json" {
			t.Errorf("%s: %d %v %s", c.target, w.Code, w.Header(), w.Body.String())
		}
		if (c.logged == "") != (logs.Len() == 0) || !strings.Contains(logs.String(), c.logged) {
			t.Errorf("%s: logs %q, want the cause %q and only for a 500", c.target, logs.String(), c.logged)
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

func TestUndeclaredCodes(t *testing.T) {
	logs := captureLogs(t)
	api := newAPI()
	api.Group().Route(http.MethodGet, "/a", returns(struct{}{}, Error(http.StatusBadRequest, "mine")))
	api.Group().Route(http.MethodGet, "/b", returns(struct{}{}, Error(http.StatusNotFound, "other"))).Errors(Error(http.StatusNotFound, "declared"))
	for _, target := range []string{"/a", "/b"} {
		if w := do(api, http.MethodGet, target, ""); w.Code != http.StatusInternalServerError {
			t.Errorf("%s: %d", target, w.Code)
		}
	}
	_ = logs
}
