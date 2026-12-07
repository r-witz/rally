package rally

import (
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"runtime/debug"
	"strings"
)

type errorDetail struct {
	Detail    string `json:"detail"`
	Code      string `json:"code,omitempty"`
	In        string `json:"in,omitempty"`
	Pointer   string `json:"pointer,omitempty"`
	Parameter string `json:"parameter,omitempty"`
}

func (e *errorDetail) Error() string {
	where := e.In
	switch {
	case e.Parameter != "":
		where += " parameter " + e.Parameter
	case e.Pointer != "":
		where = strings.TrimSpace(where + " " + e.Pointer)
	}
	if where == "" {
		return e.Detail
	}
	return e.Detail + " (" + where + ")"
}

type problem struct {
	Title  string        `json:"title,omitempty"`
	Status int           `json:"status,omitempty"`
	Detail string        `json:"detail,omitempty"`
	Errors []errorDetail `json:"errors,omitempty"`

	header http.Header
}

func (p *problem) Error() string { return p.Detail }

type message string

// Error returns an error that handlers and middlewares (see WriteError) send
// as an RFC 9457 problem with the status and the message. The message is a
// constant, so that clients never get text built at run time: declare the
// error once, var ErrNoteNotFound = rally.Error(404, "no such note"), list it
// in the Errors of the routes that return it, and return it. Wrapping it with
// %w keeps it for errors.Is and logs; the client still gets the message alone.
func Error(status int, msg message) error {
	if status < 400 || status > 599 {
		panic("rally: Error needs a status between 400 and 599")
	}
	return newProblem(status, string(msg))
}

func newProblem(status int, msg string) *problem {
	return &problem{Status: status, Title: http.StatusText(status), Detail: msg}
}

func asProblem(err error) *problem {
	var p *problem
	if errors.As(err, &p) {
		return p
	}
	return nil
}

// WriteError writes err as an error response, as when a handler returns it:
// an error made by Error is sent with its status, any other error is logged
// and sent as a 500. Middlewares use it so that clients get every error in
// the same format.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	p := asProblem(err)
	if p == nil {
		slog.Default().ErrorContext(r.Context(), "unhandled error", "method", r.Method, "path", r.URL.Path, "error", err)
		p = errUnexpected
	}
	writeProblem(w, p)
}

var errUnexpected = newProblem(http.StatusInternalServerError, "unexpected error occurred")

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
	problemEnc         = compileEncoder(problemType)
	problemContentType = []string{"application/problem+json"}
)

func writeProblem(w http.ResponseWriter, p *problem) {
	h := w.Header()
	for k, vs := range p.header {
		h[k] = vs
	}
	s := getState()
	defer putState(s)
	_ = s.enc.encode(problemEnc, reflect.ValueOf(p).Elem())
	h["Content-Type"] = problemContentType
	w.WriteHeader(p.Status)
	_, _ = w.Write(s.enc.buf)
}
