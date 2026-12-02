package rally

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type token struct {
	Text string `json:"text"`
	Kind string `json:"kind" enum:"word,end"`
}

type tokensOutput struct {
	Status  int
	ETag    string         `header:"ETag"`
	Cookies []*http.Cookie `header:"Set-Cookie"`
	Body    Stream[token]
}

func serveEvents(h http.Handler, method, target string, headers ...string) (w *httptest.ResponseRecorder, aborted bool) {
	req := httptest.NewRequest(method, target, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w = httptest.NewRecorder()
	defer func() {
		if v := recover(); v != nil {
			if v != http.ErrAbortHandler {
				panic(v)
			}
			aborted = true
		}
	}()
	h.ServeHTTP(w, req)
	return w, false
}

func TestEvents(t *testing.T) {
	mux, api := newAPI()
	var runs atomic.Int32
	streams := map[string]Stream[token]{
		"ok": func(send func(Event[token]) error) error {
			runs.Add(1)
			if err := send(Event[token]{Data: token{"a", "word"}}); err != nil {
				return err
			}
			return send(Event[token]{ID: "2", Name: "done", Data: token{"", "end"}})
		},
		"bad-id": func(send func(Event[token]) error) error {
			_ = send(Event[token]{Data: token{"a", "word"}})
			err := send(Event[token]{ID: "a\nb", Data: token{"b", "word"}})
			if send(Event[token]{Data: token{"c", "word"}}) != err {
				t.Error("send after an error must return the same error")
			}
			return err
		},
		"bad-name": func(send func(Event[token]) error) error {
			return send(Event[token]{Name: "\xff", Data: token{"a", "word"}})
		},
		"nul-id": func(send func(Event[token]) error) error {
			return send(Event[token]{ID: "a\x00", Data: token{"a", "word"}})
		},
		"bad-enum":  func(send func(Event[token]) error) error { return send(Event[token]{Data: token{"a", "sentence"}}) },
		"ignored":   func(send func(Event[token]) error) error { _ = send(Event[token]{ID: "\r"}); return nil },
		"failed":    func(send func(Event[token]) error) error { return errors.New("upstream closed") },
		"panicking": func(send func(Event[token]) error) error { panic("boom") },
		"nil":       nil,
	}
	Register(api, Operation{Method: http.MethodGet, Path: "/tokens/{name}", OperationID: "get-tokens", Statuses: []int{http.StatusNoContent}},
		func(ctx context.Context, in *struct {
			Name string `path:"name"`
		}) (*tokensOutput, error) {
			switch in.Name {
			case "none":
				return &tokensOutput{Status: http.StatusNoContent}, nil
			case "bad-cookie":
				return &tokensOutput{Cookies: []*http.Cookie{nil}, Body: streams["ok"]}, nil
			}
			return &tokensOutput{ETag: `"1"`, Body: streams[in.Name]}, nil
		})

	w, aborted := serveEvents(mux, http.MethodGet, "/tokens/ok")
	want := "data: {\"text\":\"a\",\"kind\":\"word\"}\n\nid: 2\nevent: done\ndata: {\"text\":\"\",\"kind\":\"end\"}\n\n"
	if aborted || w.Code != http.StatusOK || w.Body.String() != want || !w.Flushed ||
		w.Header().Get("Content-Type") != "text/event-stream" || w.Header().Get("ETag") != `"1"` {
		t.Errorf("stream: %d %v %q", w.Code, w.Header(), w.Body.String())
	}
	for accept, code := range map[string]int{"application/json": 406, "text/*": 200, "text/event-stream, application/json;q=0.5": 200} {
		if w, _ := serveEvents(mux, http.MethodGet, "/tokens/ok", "Accept", accept); w.Code != code {
			t.Errorf("Accept %s: %d %s", accept, w.Code, w.Body.String())
		}
	}
	runs.Store(0)
	if w, _ := serveEvents(mux, http.MethodHead, "/tokens/ok"); w.Code != http.StatusOK || w.Body.Len() != 0 || runs.Load() != 0 {
		t.Errorf("HEAD: %d %q, %d runs", w.Code, w.Body.String(), runs.Load())
	}
	if w, _ := serveEvents(mux, http.MethodGet, "/tokens/none"); w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Errorf("204: %d %q", w.Code, w.Body.String())
	}
	logs := captureLogs(t)
	if w, aborted := serveEvents(mux, http.MethodGet, "/tokens/nil"); aborted || w.Code != http.StatusInternalServerError || w.Header().Get("ETag") != "" {
		t.Errorf("nil stream: %d %v", w.Code, w.Header())
	}
	runs.Store(0)
	if w, aborted := serveEvents(mux, http.MethodGet, "/tokens/bad-cookie"); aborted || w.Code != http.StatusInternalServerError || runs.Load() != 0 {
		t.Errorf("invalid cookie: %d, %d runs", w.Code, runs.Load())
	}
	for name, log := range map[string]string{
		"bad-id":    "invalid event",
		"bad-name":  "invalid event",
		"nul-id":    "invalid event",
		"bad-enum":  "encoding event data",
		"ignored":   "invalid event",
		"failed":    "upstream closed",
		"panicking": "panic: boom",
	} {
		logs.Reset()
		w, aborted := serveEvents(mux, http.MethodGet, "/tokens/"+name)
		if !aborted || !strings.Contains(logs.String(), log) || strings.Contains(w.Body.String(), "problem") {
			t.Errorf("%s: aborted %v, body %q, logs %s", name, aborted, w.Body.String(), logs.String())
		}
	}
	if w, _ := serveEvents(mux, http.MethodGet, "/tokens/bad-id"); w.Body.String() != "data: {\"text\":\"a\",\"kind\":\"word\"}\n\n" {
		t.Errorf("events before the failure: %q", w.Body.String())
	}

	runs.Store(0)
	gone := goneWriter{httptest.NewRecorder()}
	mux.ServeHTTP(gone, httptest.NewRequest(http.MethodGet, "/tokens/ok", nil))
	if runs.Load() != 0 || gone.Body.Len() != 0 {
		t.Errorf("a client gone before the headers: %d runs, %q", runs.Load(), gone.Body.String())
	}

	content := api.doc.Paths["/tokens/{name}"]["get"].Responses["200"].Content["text/event-stream"]
	b, _ := content.ItemSchema.MarshalJSON()
	if content.Schema != nil || string(b) != `{"type":"object","additionalProperties":false,"required":["data"],"properties":{"id":{"type":"string"},"event":{"type":"string"},"data":{"type":"string","contentMediaType":"application/json","contentSchema":{"$ref":"#/components/schemas/token"}}}}` {
		t.Errorf("documented stream: %s", b)
	}
}

type goneWriter struct{ *httptest.ResponseRecorder }

func (goneWriter) FlushError() error { return errors.New("connection reset") }

type eventServer struct {
	name   string
	start  func(*httptest.Server)
	proto  int
	client func(*httptest.Server) *http.Client
}

var eventServers = []eventServer{
	{"HTTP/1.1", (*httptest.Server).Start, 1, (*httptest.Server).Client},
	{"HTTP/2", func(s *httptest.Server) { s.EnableHTTP2 = true; s.StartTLS() }, 2, (*httptest.Server).Client},
}

func TestEventsOverHTTP(t *testing.T) {
	for _, es := range eventServers {
		t.Run(es.name, func(t *testing.T) {
			mux, api := newAPI()
			release := make(chan struct{})
			done := make(chan error, 1)
			Register(api, Operation{Method: http.MethodGet, Path: "/events/{name}", OperationID: "get-events"}, func(ctx context.Context, in *struct {
				Name string `path:"name"`
			}) (*struct{ Body Stream[string] }, error) {
				return &struct{ Body Stream[string] }{func(send func(Event[string]) error) error {
					switch in.Name {
					case "late":
						<-release
						return send(Event[string]{Data: "first"})
					case "slow":
						for range 6 {
							time.Sleep(80 * time.Millisecond)
							if err := send(Event[string]{Data: "tick"}); err != nil {
								return err
							}
						}
						return nil
					case "failing":
						_ = send(Event[string]{Data: "one"})
						return errors.New("upstream closed")
					case "forever":
						big := strings.Repeat("x", 32<<10)
						for {
							if err := send(Event[string]{Data: big}); err != nil {
								done <- err
								return err
							}
							time.Sleep(time.Millisecond)
						}
					}
					return nil
				}}, nil
			})
			Register(api, Operation{Method: http.MethodGet, Path: "/wrapped", OperationID: "get-wrapped", Middlewares: []func(http.Handler) http.Handler{
				func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						next.ServeHTTP(struct{ http.ResponseWriter }{w}, r)
					})
				},
			}}, func(ctx context.Context, in *struct{}) (*struct{ Body Stream[string] }, error) {
				return &struct{ Body Stream[string] }{func(send func(Event[string]) error) error { return send(Event[string]{Data: "x"}) }}, nil
			})
			srv := httptest.NewUnstartedServer(mux)
			srv.Config.WriteTimeout = 300 * time.Millisecond
			es.start(srv)
			client := es.client(srv)
			logs := captureLogs(t)
			get := func(ctx context.Context, path string) *http.Response {
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
				resp, err := client.Do(req)
				if err != nil {
					t.Fatalf("%s: %v", path, err)
				}
				if resp.ProtoMajor != es.proto {
					t.Fatalf("%s: %s", path, resp.Proto)
				}
				return resp
			}

			resp := get(context.Background(), "/events/late")
			close(release)
			if b, err := io.ReadAll(resp.Body); err != nil || string(b) != "data: \"first\"\n\n" {
				t.Errorf("headers before the first event, then a clean end: %q %v", b, err)
			}
			resp = get(context.Background(), "/events/slow")
			if b, err := io.ReadAll(resp.Body); err != nil || strings.Count(string(b), "tick") != 6 {
				t.Errorf("a stream longer than WriteTimeout: %q %v", b, err)
			}
			resp = get(context.Background(), "/events/failing")
			if b, err := io.ReadAll(resp.Body); err == nil || string(b) != "data: \"one\"\n\n" {
				t.Errorf("a failed stream must not end cleanly: %q %v", b, err)
			}
			if resp, err := client.Get(srv.URL + "/wrapped"); err == nil {
				if _, err := io.ReadAll(resp.Body); err == nil {
					t.Error("a writer that cannot flush must fail the stream")
				}
			}

			ctx, cancel := context.WithCancel(context.Background())
			resp = get(ctx, "/events/forever")
			if _, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil {
				t.Fatal(err)
			}
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the stream did not end when the client left")
			}
			resp.Body.Close()

			resp = get(context.Background(), "/events/forever")
			select {
			case err := <-done:
				if err == nil {
					t.Error("nil error")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("a client that stops reading was not cut off")
			}
			resp.Body.Close()
			srv.Close()
			if !strings.Contains(logs.String(), "upstream closed") || !strings.Contains(logs.String(), "cannot flush") {
				t.Errorf("logs: %s", logs.String())
			}
		})
	}
}
