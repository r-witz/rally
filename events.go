package rally

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"runtime/debug"
	"strings"
	"time"
	"unicode/utf8"
)

// Event is one server-sent event of a Stream. Data is sent as JSON on a
// data line; ID and Name, when not empty, as the id and event fields, which
// a browser's EventSource exposes as lastEventId and the event type.
type Event[T any] struct {
	ID   string
	Name string
	Data T
}

// Stream is a response Body sent as server-sent events (text/event-stream).
// rally calls it after the handler returns: each call to send writes one
// event and flushes it to the client. send returns an error once the client
// is gone or the event cannot be sent (an ID with a line break, a Data that
// breaks its enum), and every later call returns it too; the stream should
// then return. Returning nil ends the stream. An event that cannot be sent, a
// returned error or a panic is logged and the connection is cut, so that the
// client sees a failed stream instead of a complete one.
type Stream[T any] func(send func(Event[T]) error) error

func (s Stream[T]) run(ew *eventWriter) error {
	return s(func(ev Event[T]) error {
		return ew.send(ev.ID, ev.Name, reflect.ValueOf(&ev.Data).Elem())
	})
}

func (Stream[T]) dataType() reflect.Type { return reflect.TypeFor[T]() }

type eventStream interface {
	run(ew *eventWriter) error
	dataType() reflect.Type
}

var (
	eventStreamType        = reflect.TypeFor[eventStream]()
	eventStreamContentType = []string{"text/event-stream"}
)

type eventWriter struct {
	w       http.ResponseWriter
	rc      *http.ResponseController
	ctx     context.Context
	enc     encFunc
	e       *encodeState
	timeout time.Duration
	err     error
	gone    bool
}

func (ew *eventWriter) send(id, name string, data reflect.Value) error {
	if ew.err != nil {
		return ew.err
	}
	if err := ew.ctx.Err(); err != nil {
		ew.err, ew.gone = err, true
		return err
	}
	if !validEventField(id) || strings.ContainsRune(id, 0) || !validEventField(name) {
		ew.err = errors.New("invalid event: an ID or a Name with a line break or invalid UTF-8, or an ID with a NUL")
		return ew.err
	}
	e := ew.e
	e.buf, e.depth = e.buf[:0], 0
	if id != "" {
		e.buf = append(append(append(e.buf, "id: "...), id...), '\n')
	}
	if name != "" {
		e.buf = append(append(append(e.buf, "event: "...), name...), '\n')
	}
	e.buf = append(e.buf, "data: "...)
	if err := e.encode(ew.enc, data); err != nil {
		ew.err = fmt.Errorf("encoding event data: %w", err)
		return ew.err
	}
	e.buf = append(e.buf, "\n\n"...)
	if err := ew.write(e.buf); err != nil {
		ew.err, ew.gone = err, true
		return err
	}
	return nil
}

func (ew *eventWriter) write(b []byte) error {
	if ew.timeout > 0 {
		_ = ew.rc.SetWriteDeadline(time.Now().Add(ew.timeout))
	}
	if _, err := ew.w.Write(b); err != nil {
		return err
	}
	return ew.rc.Flush()
}

func validEventField(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsAny(s, "\r\n")
}

func (p *plan) writeEvents(w http.ResponseWriter, r *http.Request, body reflect.Value, status int, e *encodeState) {
	w.Header()["Content-Type"] = eventStreamContentType
	ew := &eventWriter{w: w, rc: http.NewResponseController(w), ctx: r.Context(), enc: p.events, e: e}
	if srv, ok := r.Context().Value(http.ServerContextKey).(*http.Server); ok {
		ew.timeout = srv.WriteTimeout
	}
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	if err := ew.write(nil); err != nil {
		if errors.Is(err, http.ErrNotSupported) {
			abortStream(r, errors.New("the ResponseWriter cannot flush: a middleware wraps it without an Unwrap method"))
		}
		return
	}
	err := runStream(body.Interface().(eventStream), ew)
	switch {
	case ew.gone:
	case ew.err != nil:
		abortStream(r, ew.err)
	case err != nil:
		abortStream(r, err)
	}
}

func runStream(s eventStream, ew *eventWriter) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("panic: %v\n%s", v, debug.Stack())
		}
	}()
	return s.run(ew)
}

func abortStream(r *http.Request, err error) {
	slog.Default().ErrorContext(r.Context(), "stream failed", "method", r.Method, "path", r.URL.Path, "error", err)
	panic(http.ErrAbortHandler)
}
