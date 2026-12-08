package rally

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"runtime/debug"
	"strconv"
	"strings"
)

type errorDetail struct {
	Code      string  `json:"code"`
	Expected  rawJSON `json:"expected,omitempty"`
	In        string  `json:"in,omitempty"`
	Pointer   string  `json:"pointer,omitempty"`
	Parameter string  `json:"parameter,omitempty"`
}

type rawJSON string

func (e *errorDetail) Error() string {
	s := e.Code
	if e.Expected != "" {
		s += " " + string(e.Expected)
	}
	where := e.In
	switch {
	case e.Parameter != "":
		where += " parameter " + e.Parameter
	case e.Pointer != "":
		where = strings.TrimSpace(where + " " + e.Pointer)
	}
	if where == "" {
		return s
	}
	return s + " (" + where + ")"
}

type problem struct {
	Title  string        `json:"title"`
	Status int           `json:"status"`
	Code   string        `json:"code"`
	Errors []errorDetail `json:"errors,omitempty"`
}

func (p *problem) Error() string { return strconv.Itoa(p.Status) + " " + p.Code }

type errorCode string

// Error returns an error that handlers and middlewares (see API.WriteError) send
// as an RFC 9457 problem with the status and the code, a camelCase constant
// that clients can switch on: declare the error once,
// var ErrNoteNotFound = rally.Error(404, "noteNotFound"), list it in the
// Errors of the routes that return it, and return it. Only constants compile,
// so clients never get text built at run time. Wrapping the error with %w
// keeps it for errors.Is and logs; the client still gets the code alone.
func Error(status int, code errorCode) error {
	if status < 400 || status > 599 {
		panic("rally: Error needs a status between 400 and 599")
	}
	if !camelCase(string(code)) {
		panic(fmt.Errorf("rally: Error code %q is not camelCase: use ASCII letters and digits, starting with a lower-case letter, such as \"noteNotFound\"", code))
	}
	return newProblem(status, string(code))
}

func camelCase(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; !('a' <= c && c <= 'z' || i > 0 && ('A' <= c && c <= 'Z' || '0' <= c && c <= '9')) {
			return false
		}
	}
	return s != ""
}

func newProblem(status int, code string) *problem {
	return &problem{Status: status, Title: http.StatusText(status), Code: code}
}

func asProblem(err error) *problem {
	p, _ := errors.AsType[*problem](err)
	return p
}

// WriteError writes err as an error response, as when a handler returns it:
// an error made by Error and declared on the request's route is sent with its
// status, any other error is logged and sent as a 500. The route is looked
// up on a, by the request's method and path: outside a route of a (a handler
// of your own mux, a path with no route, or a path that still has a mount
// prefix), the error is sent without that check. Middlewares use it so that
// clients get every error in the same format: it answers the request, in
// place of calling next, and must not be called once the response has
// started. Rally does not recover panics in middlewares.
func (a *API) WriteError(w http.ResponseWriter, r *http.Request, err error) {
	h, _ := a.core.mux.Handler(r)
	if e, ok := h.(*entry); ok {
		e.plan.writeHandlerError(w, r, err)
		return
	}
	writeError(w, r, err)
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	p := asProblem(err)
	if p == nil {
		slog.Default().ErrorContext(r.Context(), "unhandled error", "method", r.Method, "path", r.URL.Path, "error", err)
		p = errUnexpected
	}
	writeProblem(w, p)
}

var errUnexpected = newProblem(http.StatusInternalServerError, "internalError")

func recoverPanic(w http.ResponseWriter, r *http.Request) {
	v := recover()
	if v == nil {
		return
	}
	if v == http.ErrAbortHandler {
		panic(v)
	}
	slog.Default().ErrorContext(r.Context(), "panic", "method", r.Method, "path", r.URL.Path, "panic", v, "stack", string(debug.Stack()))
	writeProblem(w, errUnexpected)
}

var (
	problemType        = reflect.TypeFor[problem]()
	errorDetailType    = reflect.TypeFor[errorDetail]()
	rawJSONType        = reflect.TypeFor[rawJSON]()
	problemEnc         = compileEncoder(problemType)
	problemContentType = []string{"application/problem+json"}
)

func writeProblem(w http.ResponseWriter, p *problem) {
	s := getState()
	defer putState(s)
	_ = s.enc.encode(problemEnc, reflect.ValueOf(p).Elem())
	w.Header()["Content-Type"] = problemContentType
	w.WriteHeader(p.Status)
	_, _ = w.Write(s.enc.buf)
}
