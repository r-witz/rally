package spec

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/r-witz/rally"
)

type protoIn struct {
	Tags []string `query:"tag" maxItems:"5" default:""`
	N    int      `query:"n" default:"0"`
	F    float64  `query:"f" default:"0"`
	S    string   `query:"s" default:"" description:"Any text." example:"a b"`
	B    bool     `query:"b" default:"false"`
	H    string   `header:"X-Thing" default:""`
	C    string   `cookie:"c" default:""`
}

type protoOut struct {
	Tags []string `json:"tags"`
	N    int      `json:"n"`
	F    float64  `json:"f"`
	S    string   `json:"s"`
	B    bool     `json:"b"`
	H    string   `json:"h"`
	C    string   `json:"c"`
}

type protoBody struct {
	Age  int       `json:"age"`
	Name string    `json:"name,omitempty" maxLength:"3" description:"A short name." example:"Bob"`
	ID   uuid.UUID `json:"id,omitzero"`
	F    float64   `json:"f,omitempty"`
	G    float32   `json:"g,omitempty"`
	List []int     `json:"list,omitempty" maxItems:"200"`
}

type protoBodyOut struct {
	Age  int       `json:"age"`
	Name string    `json:"name,omitempty"`
	ID   uuid.UUID `json:"id,omitzero"`
	F    float64   `json:"f,omitempty"`
	G    float32   `json:"g,omitempty"`
	List []int     `json:"list,omitempty"`
}

func protoAPI() *rally.API {
	api := rally.New(rally.Config{Title: "T", Version: "1", MaxBody: 1000})
	api.Group().Route(http.MethodGet, "/q", func(_ context.Context, in protoIn) (protoOut, error) {
		return protoOut(in), nil
	})
	api.Group().Route(http.MethodPost, "/b", func(_ context.Context, in protoBody) (protoBodyOut, error) {
		return protoBodyOut(in), nil
	})
	api.Group().Route(http.MethodGet, "/lmt", func(context.Context, struct{}) (struct {
		T time.Time `json:"t"`
	}, error) {
		return struct {
			T time.Time `json:"t"`
		}{time.Date(1900, 1, 1, 0, 9, 21, 0, time.FixedZone("LMT", 561))}, nil
	})
	api.Group().Route(http.MethodGet, "/p/{id}", func(_ context.Context, in struct {
		ID string `path:"id"`
	}) (struct {
		ID string `json:"id"`
	}, error) {
		return struct {
			ID string `json:"id"`
		}{in.ID}, nil
	})
	api.Group().Route("QUERY", "/search", func(_ context.Context, in protoQuery) (protoBodyOut, error) {
		return protoBodyOut{Age: in.Age}, nil
	})
	return api
}

type protoQuery struct {
	Age int `json:"age"`
}

// TestProtocol checks the rows of docs/PROFILE.md about query strings,
// headers, content negotiation, methods and errors.
func TestProtocol(t *testing.T) {
	h := protoAPI()
	raw, err := h.OpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	doc := parseDocument(t, raw)
	var tree map[string]any
	if err := decodeNumbers(raw, &tree); err != nil {
		t.Fatal(err)
	}
	bodySchema, err := doc.schema("paths", "/b", "post", "requestBody", "content", "application/json", "schema")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := doc.schema("paths", "/search", "query", "requestBody", "content", "application/json", "schema"); err != nil {
		t.Errorf("row 7.4: QUERY /search is not documented: %v", err)
	}
	type req struct {
		row, method, target, ct, body string
		header                        map[string][]string
		status                        int
		want                          string // a substring of the response body, or of "Allow: " + the header
		deviation                     string // the row of a body the document accepts and rally rejects: class A, or a JSON text rule that schemas cannot express
	}
	for _, c := range []req{
		{row: "4.1", method: "GET", target: "/q?s=a+b%2Bc", status: 200, want: `"s":"a b+c"`},
		{row: "5.1", method: "GET", target: "/p/a%20b%2Fc+d", status: 200, want: `"id":"a b/c+d"`},
		{row: "6.1", method: "POST", target: "/b", ct: "application/xml", body: `{"age":1}`, status: 415},
		{row: "6.3", method: "POST", target: "/b", ct: "application/json; charset=latin1", body: `{"age":1}`, status: 200},
		{row: "9.2", method: "GET", target: "/q?n=x", status: 400, want: `"in":"query","parameter":"n"`},
		{row: "4.2", method: "GET", target: "/q?tag=a&tag=b,c", status: 200, want: `"tags":["a","b,c"]`},
		{row: "4.2", method: "GET", target: "/q?tag%5B%5D=a", status: 400, want: `"code":"additionalProperties"`},
		{row: "4.3", method: "GET", target: "/q?n=1&n=2", status: 400, want: `"code":"duplicate"`},
		{row: "4.4", method: "GET", target: "/q?utm_source=x", status: 400, want: `"code":"additionalProperties"`},
		{row: "4.5", method: "GET", target: "/q?s=%zz", status: 400, want: `"code":"syntax"`},
		{row: "4.6", method: "GET", target: "/q?s=%ff", status: 400, want: `"code":"syntax"`},
		{row: "4.7", method: "GET", target: "/q?s=a;b", status: 200, want: `"s":"a;b"`},
		{row: "4.8", method: "GET", target: "/q?s=", status: 200, want: `"s":""`},
		{row: "4.8", method: "GET", target: "/q?n=", status: 400, want: `"parameter":"n"`},
		{row: "4.9", method: "GET", target: "/q?b=true", status: 200, want: `"b":true`},
		{row: "4.9", method: "GET", target: "/q?b=1", status: 400, want: `"parameter":"b"`},
		{row: "4.10", method: "GET", target: "/q?n=2.0&f=1e3", status: 200, want: `"n":2,"f":1000`},
		{row: "4.10", method: "GET", target: "/q?n=2.5", status: 400, want: `"code":"type"`},
		{row: "4.10", method: "GET", target: "/q?n=%2B2", status: 400, want: `"parameter":"n"`},
		{row: "5.2", method: "GET", target: "/q", header: map[string][]string{"X-Thing": {"a", "b"}}, status: 400, want: `"code":"duplicate"`},
		{row: "5.3", method: "GET", target: "/q", header: map[string][]string{"X-Thing": {""}}, status: 200, want: `"h":""`},
		{row: "5.4", method: "GET", target: "/q", header: map[string][]string{"Cookie": {`x=1; c="a%20b"`}}, status: 200, want: `"c":"\"a%20b\""`},
		{row: "5.5", method: "GET", target: "/q", header: map[string][]string{"Cookie": {"c=a; c=b"}}, status: 400, want: `"code":"duplicate"`},
		{row: "5.5", method: "GET", target: "/q", header: map[string][]string{"Cookie": {"c=a", "x=b"}}, status: 400, want: `"code":"duplicate"`},
		{row: "5.6", method: "GET", target: "/q", header: map[string][]string{"Cookie": {"x=a b; c=ok"}}, status: 200, want: `"c":"ok"`},
		{row: "5.6", method: "GET", target: "/q", header: map[string][]string{"Cookie": {"c=a b"}}, status: 400, want: `"in":"cookie","parameter":"c"`},
		{row: "6.1", method: "POST", target: "/b", ct: "text/plain", body: `{"age":1}`, status: 415},
		{row: "6.1", method: "POST", target: "/b", ct: "application/merge-patch+json", body: `{"age":1}`, status: 200},
		{row: "6.2", method: "POST", target: "/b", body: `{"age":1}`, status: 415},
		{row: "6.3", method: "POST", target: "/b", ct: "application/json; charset=utf-8", body: `{"age":1}`, status: 200},
		{row: "6.4", method: "GET", target: "/q", header: map[string][]string{"Accept": {"text/html"}}, status: 406},
		{row: "6.4", method: "GET", target: "/q", header: map[string][]string{"Accept": {"text/html,*/*;q=0.8"}}, status: 200},
		{row: "7.1", method: "DELETE", target: "/q", status: 405, want: "Allow: GET, HEAD, OPTIONS"},
		{row: "7.2", method: "HEAD", target: "/q", status: 200},
		{row: "7.3", method: "OPTIONS", target: "/b", status: 204, want: "Allow: POST, OPTIONS"},
		{row: "8.2", method: "GET", target: "/lmt", status: 200, want: `"t":"1900-01-01T00:00:00Z"`},
		{row: "2.1", method: "POST", target: "/b", ct: "application/json", body: `{"age":36.0}`, status: 200, want: `{"age":36}`},
		{row: "2.1", method: "POST", target: "/b", ct: "application/json", body: `{"age":3.65e1}`, status: 422, want: `"code":"type"`},
		{row: "2.2", method: "POST", target: "/b", ct: "application/json", body: `{"age":1,"f":1e400}`, status: 422, deviation: "2.2"},
		{row: "2.2", method: "POST", target: "/b", ct: "application/json", body: `{"age":1,"g":1e39}`, status: 422, deviation: "2.2"},
		{row: "2.2", method: "POST", target: "/b", ct: "application/json", body: `{"age":9223372036854775808}`, status: 422, want: `"code":"maximum"`},
		{row: "1.4", method: "POST", target: "/b", ct: "application/json", body: `{"age":1,"age":2}`, status: 422, want: `"code":"duplicate"`, deviation: "1.4"},
		{row: "1.5", method: "POST", target: "/b", ct: "application/json", body: `{"Age":1}`, status: 422, want: `"code":"additionalProperties"`},
		{row: "1.8", method: "POST", target: "/b", ct: "application/json", body: `{"age":1,"admin":true}`, status: 422, want: `"pointer":"/admin"`},
		{row: "1.9", method: "POST", target: "/b", ct: "application/json", body: `{"name":"a"}`, status: 422, want: `"code":"required"`},
		{row: "1.9", method: "POST", target: "/b", ct: "application/json", body: `{"age":null}`, status: 422, want: `"code":"type"`},
		{row: "1.10", method: "POST", target: "/b", ct: "application/json", body: `{"age":1,"name":"` + strings.Repeat("x", 1000) + `"}`, status: 413},
		{row: "1.11", method: "POST", target: "/b", ct: "application/json", body: `{"age":1,"list":[` + strings.Repeat(`"x",`, 150) + `1]}`, status: 422, want: strings.Repeat(`"code":"type"`, 1)},
		{row: "3.9", method: "POST", target: "/b", ct: "application/json", body: `{"age":1,"id":"123E4567-E89B-12D3-A456-426614174000"}`, status: 200, want: `"id":"123e4567-e89b-12d3-a456-426614174000"`},
		{row: "3.9", method: "POST", target: "/b", ct: "application/json", body: `{"age":1,"id":"{123e4567-e89b-12d3-a456-426614174000}"}`, status: 422, want: `"code":"format"`},
		{row: "3.9", method: "POST", target: "/b", ct: "application/json", body: `{"age":1,"id":"urn:uuid:123e4567-e89b-12d3-a456-426614174000"}`, status: 422, want: `"code":"format"`},
		{row: "3.9", method: "POST", target: "/b", ct: "application/json", body: `{"age":1,"id":"123e4567e89b12d3a456426614174000"}`, status: 422, want: `"code":"format"`},
		{row: "9.4", method: "POST", target: "/b", ct: "application/json", body: `{"age":1,"name":"secret"}`, status: 422, want: `"code":"maxLength"`},
		{row: "7.4", method: "QUERY", target: "/search", ct: "application/json", body: `{"age":3}`, status: 200, want: `"age":3`},
		{row: "6.5", method: "POST", target: "/b", ct: "application/json", body: `{"age":1}`, status: 200, want: `"age":1`},
		{row: "9.1", method: "POST", target: "/b", ct: "application/json", body: `{"age":"x"}`, status: 422, want: `"pointer":"/age"`},
	} {
		r := httptest.NewRequest(c.method, c.target, strings.NewReader(c.body))
		if c.body == "" {
			r.Body = http.NoBody
		}
		if c.ct != "" {
			r.Header.Set("Content-Type", c.ct)
		}
		for k, v := range c.header {
			r.Header[k] = v
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		got := w.Body.String()
		if strings.HasPrefix(c.want, "Allow: ") {
			got = "Allow: " + w.Header().Get("Allow")
		}
		if w.Code != c.status || !strings.Contains(got, c.want) {
			t.Errorf("row %s: %s %s: %d %s, want %d and %q", c.row, c.method, c.target, w.Code, got, c.status, c.want)
		}
		if c.row == "9.4" && strings.Contains(w.Body.String(), "secret") {
			t.Errorf("row 9.4: the rejected value is echoed: %s", w.Body.String())
		}
		if c.row == "1.11" && strings.Count(w.Body.String(), `"code":"type"`) != 100 {
			t.Errorf("row 1.11: %d errors, want 100", strings.Count(w.Body.String(), `"code":"type"`))
		}
		if c.row == "6.5" && w.Header().Get("Content-Type") != "application/json" {
			t.Errorf("row 6.5: Content-Type %q", w.Header().Get("Content-Type"))
		}
		if c.target == "/b" && c.ct == "application/json" && w.Code != http.StatusRequestEntityTooLarge {
			accepted := w.Code < 300
			if documented := validates(bodySchema, []byte(c.body)); documented != accepted && c.deviation == "" {
				t.Errorf("row %s: %s: the document says valid=%v, rally accepted=%v", c.row, c.body, documented, accepted)
			} else if documented == accepted && c.deviation != "" {
				t.Errorf("row %s: %s: listed as a deviation of row %s, but the document agrees", c.row, c.body, c.deviation)
			}
		}
		if w.Code >= 400 && c.method != "HEAD" {
			var p struct {
				Title, Code string
				Status      int
			}
			if w.Header().Get("Content-Type") != "application/problem+json" || json.Unmarshal(w.Body.Bytes(), &p) != nil || p.Status != w.Code ||
				p.Title != http.StatusText(w.Code) || p.Code == "" {
				t.Errorf("row 9.1: %s %s: not a problem with status %d, its title and a code: %v %s", c.method, c.target, w.Code, w.Header(), w.Body.String())
			}
			var items struct {
				Errors []struct {
					Code, Pointer, Parameter string
					Expected                 json.RawMessage
				}
			}
			_ = json.Unmarshal(w.Body.Bytes(), &items)
			for _, e := range items.Errors {
				if e.Expected == nil {
					continue
				}
				var got any
				_ = decodeNumbers(e.Expected, &got)
				if s := docSchema(tree, c.method, c.target, e.Pointer, e.Parameter); s == nil || !reflect.DeepEqual(s[e.Code], got) {
					t.Errorf("row 9.2: %s %s: expected %s for %s, the document says %v", c.method, c.target, e.Expected, e.Code, s[e.Code])
				}
			}
		}
	}
}

func decodeNumbers(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	return d.Decode(v)
}

func docSchema(tree map[string]any, method, target, pointer, parameter string) map[string]any {
	path, _, _ := strings.Cut(target, "?")
	op, _ := tree["paths"].(map[string]any)[path].(map[string]any)[strings.ToLower(method)].(map[string]any)
	resolve := func(s any) map[string]any {
		m, _ := s.(map[string]any)
		if ref, ok := m["$ref"].(string); ok {
			m, _ = tree["components"].(map[string]any)["schemas"].(map[string]any)[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
		}
		return m
	}
	if parameter != "" {
		for _, p := range op["parameters"].([]any) {
			if p := p.(map[string]any); p["name"] == parameter {
				return resolve(p["schema"])
			}
		}
		return nil
	}
	s := resolve(op["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"])
	for seg := range strings.SplitSeq(pointer, "/") {
		switch {
		case seg == "":
		case strings.Trim(seg, "0123456789") == "":
			s = resolve(s["items"])
		default:
			props, _ := s["properties"].(map[string]any)
			s = resolve(props[seg])
		}
	}
	return s
}
