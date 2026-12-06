package rally

import (
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"runtime/debug"
	"strings"
)

// ErrorDetail describes one problem with a request, e.g. a validation error.
// Following the example of RFC 9457, a problem in the body is located with a
// JSON Pointer; a problem in a parameter with its location and name, as in
// OpenAPI. The value sent by the client is not echoed.
type ErrorDetail struct {
	Detail string `json:"detail"` // explanation of the problem
	// Code is machine-readable: the JSON Schema keyword that failed (type,
	// required, minLength...), additionalProperties for an unknown property
	// or query parameter, duplicate for a repeated one, format for a value its
	// type rejects (time, UUID...), syntax for malformed JSON or query string.
	Code      string `json:"code,omitempty"`
	In        string `json:"in,omitempty"`        // body, path, query, header or cookie
	Pointer   string `json:"pointer,omitempty"`   // JSON Pointer (RFC 6901) in the body; absent for the whole body
	Parameter string `json:"parameter,omitempty"` // name of the parameter with the problem
}

// Error returns the detail and where the problem is.
func (e *ErrorDetail) Error() string {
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
	Type     string        `json:"type,omitempty"`     // URI of documentation for the error
	Title    string        `json:"title,omitempty"`    // short summary of the problem type, the same for every occurrence
	Status   int           `json:"status,omitempty"`   // HTTP status code
	Detail   string        `json:"detail,omitempty"`   // explanation specific to this occurrence
	Instance string        `json:"instance,omitempty"` // URI of this occurrence
	Errors   []ErrorDetail `json:"errors,omitempty"`   // individual problems, e.g. validation errors

	header http.Header
}

func (p *problem) Error() string { return p.Detail }

// Error returns an error that handlers and middlewares (see WriteError) send
// as an RFC 9457 problem with the status and the message. Declare it once,
// var ErrNoteNotFound = rally.Error(404, "note not found"), list it in the
// Errors of the routes that return it, and return it, wrapped with %w to add
// details: fmt.Errorf("note %d: %w", id, ErrNoteNotFound) sends the whole
// message. Each of details becomes an item of the problem's errors; an
// *ErrorDetail is used as is.
func Error(status int, msg string, details ...error) error {
	if status < 400 || status > 599 {
		panic("rally: Error needs a status between 400 and 599")
	}
	return newProblem(status, msg, details...)
}

func newProblem(status int, msg string, details ...error) *problem {
	p := &problem{Status: status, Title: http.StatusText(status), Detail: msg}
	for _, err := range details {
		var d *ErrorDetail
		switch {
		case err == nil:
			continue
		case errors.As(err, &d):
			p.Errors = append(p.Errors, *d)
		default:
			p.Errors = append(p.Errors, ErrorDetail{Detail: err.Error()})
		}
	}
	return p
}

func asProblem(err error) *problem {
	var p *problem
	if !errors.As(err, &p) {
		return nil
	}
	if error(p) != err {
		wrapped := *p
		wrapped.Detail = err.Error()
		p = &wrapped
	}
	return p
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
