package spec

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/r-witz/rally"
)

type respInner struct {
	Name string `json:"name"`
}

type respBody struct {
	ID       uuid.UUID            `json:"id"`
	At       time.Time            `json:"at"`
	Count    int64                `json:"count"`
	Small    uint8                `json:"small"`
	Ratio    float32              `json:"ratio"`
	Tags     []string             `json:"tags"`
	Labels   map[string]string    `json:"labels"`
	Inner    *respInner           `json:"inner"`
	Items    []respInner          `json:"items"`
	ByName   map[string]respInner `json:"by_name"`
	Note     string               `json:"note,omitempty"`
	Optional *int                 `json:"optional,omitzero"`
}

// TestResponsesMatchDocument checks rows 8.3 and 10.4 of docs/PROFILE.md:
// every response body validates against the schema the document gives for
// it, with nil slices, maps and pointers, omitted fields and extreme values.
func TestResponsesMatchDocument(t *testing.T) {
	one := 1
	bodies := []respBody{
		{},
		{ID: uuid.Max(), At: time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.FixedZone("", -(23*3600+59*60))), Count: -1 << 63, Small: 255, Ratio: 3.4e38,
			Tags: []string{"", "é"}, Labels: map[string]string{"": "x"}, Inner: &respInner{"n"}, Items: []respInner{{}}, ByName: map[string]respInner{"k": {}}, Note: "n", Optional: &one},
		{At: time.Date(1900, 1, 1, 0, 0, 0, 0, time.FixedZone("LMT", 561)), Count: 1<<63 - 1, Ratio: -1e-45},
	}
	mux := http.NewServeMux()
	api := rally.New(mux, rally.Config{})
	for i := range bodies {
		rally.Register(api, rally.Operation{Method: http.MethodGet, Path: fmt.Sprintf("/r/%d", i), OperationID: fmt.Sprintf("r%d", i)},
			func(context.Context, *struct{}) (*struct{ Body respBody }, error) {
				return &struct{ Body respBody }{bodies[i]}, nil
			})
	}
	raw, err := api.OpenAPIJSON()
	if err != nil {
		t.Fatal(err)
	}
	doc := parseDocument(t, raw)
	for i := range bodies {
		path := fmt.Sprintf("/r/%d", i)
		s, err := doc.schema("paths", path, "get", "responses", "200", "content", "application/json", "schema")
		if err != nil {
			t.Fatal(err)
		}
		r := do(mux, http.MethodGet, path, "", nil)
		if r.status != http.StatusOK || !validates(s, r.body) {
			t.Errorf("%s: status %d, body does not match the documented schema: %s", path, r.status, r.body)
		}
	}
}

// TestEventsMatchDocument checks row 8.7 of docs/PROFILE.md: each event of a
// stream, parsed as the WHATWG HTML standard says, validates against the
// itemSchema of the document, and its data against the contentSchema.
func TestEventsMatchDocument(t *testing.T) {
	one := 1
	bodies := []respBody{
		{},
		{ID: uuid.Max(), Count: -1 << 63, Small: 255, Ratio: 3.4e38, Tags: []string{"", "é\n"}, Labels: map[string]string{"": "x"},
			Inner: &respInner{"n"}, Items: []respInner{{}}, ByName: map[string]respInner{"k": {}}, Note: "line\r\nbreak", Optional: &one},
	}
	mux := http.NewServeMux()
	api := rally.New(mux, rally.Config{})
	rally.Register(api, rally.Operation{Method: http.MethodGet, Path: "/events", OperationID: "events"},
		func(context.Context, *struct{}) (*struct{ Body rally.Stream[respBody] }, error) {
			return &struct{ Body rally.Stream[respBody] }{func(send func(rally.Event[respBody]) error) error {
				for i, b := range bodies {
					ev := rally.Event[respBody]{Data: b}
					if i == 1 {
						ev.ID, ev.Name = "id: 1", "update"
					}
					if err := send(ev); err != nil {
						return err
					}
				}
				return nil
			}}, nil
		})
	raw, err := api.OpenAPIJSON()
	if err != nil {
		t.Fatal(err)
	}
	doc := parseDocument(t, raw)
	item, err := doc.schema("paths", "/events", "get", "responses", "200", "content", "text/event-stream", "itemSchema")
	if err != nil {
		t.Fatal(err)
	}
	data, err := doc.schema("paths", "/events", "get", "responses", "200", "content", "text/event-stream", "itemSchema", "properties", "data", "contentSchema")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/events", nil))
	events := strings.Split(strings.TrimSuffix(w.Body.String(), "\n\n"), "\n\n")
	if len(events) != len(bodies) {
		t.Fatalf("%d events: %q", len(events), w.Body.String())
	}
	for i, e := range events {
		fields := map[string]string{}
		for line := range strings.SplitSeq(e, "\n") {
			name, value, _ := strings.Cut(line, ":")
			fields[name] = strings.TrimPrefix(value, " ")
		}
		ev, _ := json.Marshal(fields)
		if !validates(item, ev) {
			t.Errorf("event %d does not match itemSchema: %s", i, ev)
		}
		if !validates(data, []byte(fields["data"])) {
			t.Errorf("data of event %d does not match contentSchema: %s", i, fields["data"])
		}
	}
	if !strings.Contains(w.Body.String(), "id: id: 1\nevent: update\n") {
		t.Errorf("fields: %q", w.Body.String())
	}
}
