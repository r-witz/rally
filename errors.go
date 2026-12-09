package rally

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"runtime/debug"
	"slices"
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

// Error returns an error that handlers send as an RFC 9457 problem with the
// status and the code, a camelCase constant that clients can switch on:
// declare the error once,
// var ErrNoteNotFound = rally.Error(404, "noteNotFound"), list it in the
// Errors of the routes that return it, and return it. Only constants compile,
// so clients never get text built at run time. Wrapping the error with %w
// keeps it for errors.Is and logs; the client still gets the code alone.
// Error panics on a status outside 400-599 or without a standard reason
// phrase, and on a code that rally sends itself, such as "notFound".
func Error(status int, code errorCode) error {
	if status < 400 || status > 599 {
		panic("rally: Error needs a status between 400 and 599")
	}
	if !camelCase(string(code)) {
		panic(fmt.Errorf("rally: Error code %q is not camelCase: use ASCII letters and digits, starting with a lower-case letter, such as \"noteNotFound\"", code))
	}
	if slices.Contains(rallyCodes, string(code)) {
		panic(fmt.Errorf("rally: Error code %q is sent by rally itself: use a code of your own, such as \"noteNotFound\"", code))
	}
	if http.StatusText(status) == "" {
		panic(fmt.Errorf("rally: Error status %d has no standard reason phrase, which is the problem's title: use a registered status", status))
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
	var p *problem
	if errors.As(err, &p) {
		return p
	}
	return nil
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

var rallyCodes = []string{"internalError", "notFound", "methodNotAllowed", "validationFailed", "tooManyQueryParameters", "notAcceptable",
	"malformedJson", "bodyRequired", "bodyUnreadable", "bodyTooLarge", "unsupportedMediaType", "bodyNotAllowed"}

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
