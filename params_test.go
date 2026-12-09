package rally

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
	"uuid"
)

func do(h http.Handler, method, target, body string, headers ...string) *httptest.ResponseRecorder {
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, r)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func problems(w *httptest.ResponseRecorder) []string {
	var m struct {
		Errors []struct {
			errorDetail
			Expected json.RawMessage `json:"expected"`
		}
	}
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	errs := make([]errorDetail, len(m.Errors))
	for i, e := range m.Errors {
		errs[i] = e.errorDetail
		errs[i].Expected = rawJSON(e.Expected)
	}
	return describe(errs)
}

type paramsInput struct {
	ID         uuid.UUID  `path:"id"`
	Limit      int        `query:"limit" default:"20" minimum:"1" maximum:"100"`
	Size       uint8      `query:"size" maximum:"5" default:"0"`
	Cursor     *int       `query:"cursor"`
	Tags       []string   `query:"tags" maxItems:"3" default:"x,y"`
	Ex         []int      `query:"ex"`
	Since      *time.Time `query:"since"`
	Auth       string     `header:"x-auth"`
	Flag       bool       `query:"flag" default:"false"`
	pagination `json:",omitempty"`
}

type paramsEcho struct {
	ID     uuid.UUID  `json:"ID"`
	Limit  int        `json:"Limit"`
	Size   uint8      `json:"Size"`
	Cursor *int       `json:"Cursor"`
	Tags   []string   `json:"Tags"`
	Ex     []int      `json:"Ex"`
	Since  *time.Time `json:"Since"`
	Auth   string     `json:"Auth"`
	Flag   bool       `json:"Flag"`
	Page   int        `json:"Page"`
}

func newParamsAPI() *API {
	api := newAPI()
	api.Group().Route(http.MethodGet, "/items/{id}", getItemsById)
	return api
}

func TestParams(t *testing.T) {
	api := newParamsAPI()
	w := do(api, http.MethodGet, "/items/123e4567-e89b-12d3-a456-426614174000?size=3&cursor=5&tags=a&tags=b&ex=1&ex=2&since=2024-01-02T00:00:00Z&flag=true&page=3",
		"", "X-Auth", "secret")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var got map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	want := map[string]any{
		"ID": "123e4567-e89b-12d3-a456-426614174000", "Limit": 20.0, "Size": 3.0, "Cursor": 5.0, "Tags": []any{"a", "b"},
		"Ex": []any{1.0, 2.0}, "Since": "2024-01-02T00:00:00Z", "Auth": "secret",
		"Flag": true, "Page": 3.0,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}

	w = do(api, http.MethodGet, "/items/123e4567-e89b-12d3-a456-426614174000?ex=7&tags=", "", "X-Auth", "secret")
	got = nil
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != http.StatusOK || !reflect.DeepEqual(got["Ex"], []any{7.0}) || !reflect.DeepEqual(got["Tags"], []any{""}) {
		t.Errorf("one item, empty item: %d %s", w.Code, w.Body.String())
	}
}

func TestMalformedQueries(t *testing.T) {
	w := do(newParamsAPI(), http.MethodGet, "/items/123e4567-e89b-12d3-a456-426614174000?cursor=%zz&page=2;x=1&limit=5&limit=6&ex=1&x%2Dy=1&size=%ff&flag=1&%zz&since=",
		"", "X-Auth", "secret")
	want := []string{
		"query.cursor: syntax",
		"query.limit: duplicate",
		"query.x-y: additionalProperties",
		"query.size: syntax",
		"query: syntax",
		"query.since: format date-time",
		"query.flag: type boolean",
		"query.page: type integer",
	}
	if got := problems(w); w.Code != http.StatusBadRequest || !slices.Equal(got, want) {
		t.Errorf("status %d\ngot  %q\nwant %q", w.Code, got, want)
	}
	api := newAPI()
	api.Group().Route(http.MethodGet, "/health", noop)
	api.Group().Route(http.MethodGet, "/me", handle[struct {
		ID string `header:"X-Id"`
	}, struct{}])
	if got := problems(do(api, http.MethodGet, "/health?verbose=true&api_key=k", "")); !slices.Equal(got, []string{
		"query.verbose: additionalProperties", "query.api_key: additionalProperties",
	}) {
		t.Errorf("operation without parameters: %q", got)
	}
	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	req.Header["X-Id"] = []string{"a", "b"}
	w = httptest.NewRecorder()
	api.ServeHTTP(w, req)
	if got := problems(w); w.Code != http.StatusBadRequest || !slices.Equal(got, []string{"header.X-Id: duplicate"}) {
		t.Errorf("repeated header: %d %q", w.Code, got)
	}
}

func TestParamErrors(t *testing.T) {
	w := do(newParamsAPI(), http.MethodGet, "/items/nope?limit=0&size=9&cursor=x&tags=a&tags=b&tags=c&tags=d&since=yesterday&flag=maybe", "")
	want := []string{
		"path.id: format uuid",
		"query.limit: minimum 1",
		"query.size: maximum 5",
		"query.cursor: type integer",
		"query.tags: maxItems 3",
		"query.ex: required",
		"query.since: format date-time",
		"header.x-auth: required",
		"query.flag: type boolean",
	}
	if got := problems(w); w.Code != http.StatusBadRequest || !slices.Equal(got, want) {
		t.Errorf("status %d\ngot  %q\nwant %q", w.Code, got, want)
	}
}

func TestParamErrorsCapped(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodPost, "/x", handle[struct {
		IDs []int `query:"ids"`
		N   int   `json:"n"`
	}, struct{}])
	for _, body := range []string{`{"n":1}`, `{"n":"x"}`} {
		w := do(api, http.MethodPost, "/x?ids="+strings.Repeat("x&ids=", 999)+"x", body)
		var got problem
		_ = json.Unmarshal(w.Body.Bytes(), &got)
		if w.Code != http.StatusBadRequest || len(got.Errors) != maxErrors {
			t.Errorf("body %s: status %d, %d errors, want 400 and %d", body, w.Code, len(got.Errors), maxErrors)
		}
	}
}

func TestIntegerParameters(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodGet, "/x", getX2)
	for q, want := range map[string]string{
		"i=-42&u=7&l=ab&l=cd":       `{"S":"-42 7 [ab cd]"}`,
		"i=2.0&u=7e0":               `{"S":"2 7 []"}`,
		"i=-0.5e1&u=1E1":            `{"S":"-5 10 []"}`,
		"l=a%2Cb&l=c+d":             `{"S":"0 0 [a,b c d]"}`,
		"l=a;b&l=c%3Bd":             `{"S":"0 0 [a;b c;d]"}`,
		"i=9223372036854775807&u=0": `{"S":"9223372036854775807 0 []"}`,
	} {
		if w := do(api, http.MethodGet, "/x?"+q, ""); w.Code != 200 || w.Body.String() != want {
			t.Errorf("%s: %d %s, want %s", q, w.Code, w.Body.String(), want)
		}
	}
	want := []string{
		"query.i: type integer", "query.u: type integer", "query.l: minLength 2",
		"query.l: maxItems 2",
	}
	if got := problems(do(api, http.MethodGet, "/x?i=007&u=%2B5&l=a&l=bc&l=d&l=e&l=f", "")); !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestTooManyQueryParameters(t *testing.T) {
	w := do(newParamsAPI(), http.MethodGet, "/items/123e4567-e89b-12d3-a456-426614174000?limit=5"+strings.Repeat("&", maxQueryParams), "", "X-Auth", "secret")
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "tooManyQueryParameters") {
		t.Errorf("status %d: %s", w.Code, w.Body.String())
	}
}

func FuzzQuery(f *testing.F) {
	for _, raw := range []string{
		"", "a=1", "a=1&a=2&b=3", "a", "a=", "=1", "&&a=1&&", "a=1;b=2&a=3", "a=%zz&a=4", "%61=5&a=6",
		"a+b=c+d&a%20b=e", "a=%E2%82%AC&a=x%3Dy", "b=1&a=1&a=2", "a=1&a=2;&a=3", "a%=1&a=2", "%&%25", "a=1&a=2&b=%41+B;c", "a=%ff", "=%0", "\x80",
	} {
		f.Add(raw)
	}
	f.Fuzz(checkQuery)
}

// checkQuery compares parseQuery with url.ParseQuery, the WHATWG
// application/x-www-form-urlencoded parser except that it rejects ";",
// which WHATWG (and so OpenAPI 3.2) reads as data: ";" is escaped first.
func checkQuery(t *testing.T, raw string) {
	want, err := url.ParseQuery(strings.ReplaceAll(raw, ";", "%3B"))
	p := &plan{}
	for _, k := range []string{"a", "b", "a b"} {
		p.params = append(p.params, paramBinder{in: inQuery, name: k})
	}
	for k := range want {
		if utf8.ValidString(k) && !slices.ContainsFunc(p.params, func(b paramBinder) bool { return b.name == k }) {
			p.params = append(p.params, paramBinder{in: inQuery, name: k})
		}
	}
	d := &decodeState{}
	got := p.parseQuery(d, raw)
	codes := map[string][]string{}
	for _, e := range d.errs {
		codes[e.Code] = append(codes[e.Code], e.Parameter)
	}
	invalidUTF8 := false
	for k, vs := range want {
		invalidUTF8 = invalidUTF8 || !utf8.ValidString(k) || slices.ContainsFunc(vs, func(v string) bool { return !utf8.ValidString(v) })
	}
	if err != nil {
		if len(d.errs) == 0 {
			t.Fatalf("%q: ParseQuery error %v, accepted here", raw, err)
		}
		return
	}
	if invalidUTF8 != (codes["syntax"] != nil) {
		t.Fatalf("%q: invalid UTF-8 %v, our errors %v", raw, invalidUTF8, d.errs)
	}
	if invalidUTF8 {
		return
	}
	if codes["additionalProperties"] != nil {
		t.Fatalf("%q: unknown parameters %v", raw, codes["additionalProperties"])
	}
	for i, b := range p.params {
		vs := want[b.name]
		dup := slices.Contains(codes["duplicate"], b.name)
		if len(vs) > 1 != dup || len(vs) > 0 != got[i].ok || len(vs) > 0 && got[i].s != vs[0] {
			t.Fatalf("%q, key %q: got %+v duplicate %v, want %q", raw, b.name, got[i], dup, vs)
		}
	}
}

type cookieEcho struct {
	Session string `json:"Session"`
	Theme   string `json:"Theme"`
	N       *int   `json:"N"`
}

func TestCookies(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodGet, "/me", getMe2)
	for _, c := range []struct {
		name   string
		cookie []string
		want   string
	}{
		{"one", []string{"session=abc"}, `{"Session":"abc","Theme":"light","N":null}`},
		{"others ignored, no percent-decoding", []string{"other=x y; session=a%20;theme=dark ; n=3"}, `{"Session":"a%20","Theme":"dark","N":3}`},
		{"quotes kept", []string{`session="abc"`}, `{"Session":"\"abc\"","Theme":"light","N":null}`},
		{"empty value", []string{"session="}, `{"Session":"","Theme":"light","N":null}`},
		{"sent twice", []string{"session=a; theme=dark; session=b"}, "cookie.session: duplicate"},
		{"two Cookie fields", []string{"session=a", "theme=dark"}, "cookie.session: duplicate|cookie.theme: duplicate|cookie.n: duplicate"},
		{"comma", []string{"session=a,b"}, "cookie.session: syntax"},
		{"unbalanced quote", []string{`session="abc`}, "cookie.session: syntax"},
		{"missing", nil, "cookie.session: required"},
		{"rules", []string{"session=abcdef; theme=blue; n=x"}, "cookie.session: maxLength 5|cookie.theme: enum [\"light\",\"dark\"]|cookie.n: type integer"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/me", nil)
		if c.cookie != nil {
			req.Header["Cookie"] = c.cookie
		}
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		got := w.Body.String()
		if w.Code == http.StatusBadRequest {
			got = strings.Join(problems(w), "|")
		}
		if got != c.want {
			t.Errorf("%s: %d\ngot  %s\nwant %s", c.name, w.Code, got, c.want)
		}
	}
	srv := httptest.NewUnstartedServer(api)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	req := httptest.NewRequest(http.MethodGet, srv.URL+"/me", nil)
	req.RequestURI = ""
	req.Header.Set("Cookie", "theme=dark; session=h2")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.ProtoMajor != 2 || string(b) != `{"Session":"h2","Theme":"dark","N":null}` {
		t.Errorf("HTTP/2, cookie split by the client: %s %s", resp.Proto, b)
	}
	p := docOf(api).Paths["/me"]["get"].Parameters[0]
	if p.In != "cookie" || p.Style != "cookie" || p.Schema.Type != "string" || !p.Required {
		t.Errorf("documented cookie: %+v", p)
	}
}

func getItemsById(ctx context.Context, in paramsInput) (paramsEcho, error) {
	return paramsEcho{in.ID, in.Limit, in.Size, in.Cursor, in.Tags, in.Ex, in.Since, in.Auth, in.Flag, in.Page}, nil
}

func getX2(ctx context.Context, in struct {
	I int64    `query:"i" default:"0"`
	U uint     `query:"u" default:"0"`
	L []string `query:"l" maxItems:"2" minLength:"2" default:""`
}) (struct {
	S string `json:"S"`
}, error) {
	return struct {
		S string `json:"S"`
	}{fmt.Sprint(in.I, in.U, in.L)}, nil
}

func getMe2(ctx context.Context, in struct {
	Session string `cookie:"session" maxLength:"5"`
	Theme   string `cookie:"theme" enum:"light,dark" default:"light"`
	N       *int   `cookie:"n"`
}) (cookieEcho, error) {
	return cookieEcho{in.Session, in.Theme, in.N}, nil
}

func TestParamsMustBeUTF8(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodGet, "/u/{name}", handle[struct {
		Name  string `path:"name" pattern:"^.$" maxLength:"1"`
		Trace string `header:"X-Trace" default:""`
	}, struct{}])
	for _, c := range []struct {
		target string
		header []string
		want   string
	}{
		{"/u/%FF", nil, "path.name: syntax"},
		{"/u/a", []string{"X-Trace", "\xff"}, "header.X-Trace: syntax"},
		{"/u/a", []string{"X-Trace", "a\xff"}, "header.X-Trace: syntax"},
	} {
		if got := problems(do(api, http.MethodGet, c.target, "", c.header...)); !slices.Equal(got, []string{c.want}) {
			t.Errorf("%s %v: %q, want %q", c.target, c.header, got, c.want)
		}
	}
	if got := problems(do(api, http.MethodGet, "/u/%FF", "", "X-Trace", "\xff")); len(got) != 2 {
		t.Errorf("both invalid: %q", got)
	}
	if w := do(api, http.MethodGet, "/u/%EF%BF%BD", "", "X-Trace", "�"); w.Code != http.StatusNoContent {
		t.Errorf("U+FFFD: %d %s", w.Code, w.Body)
	}
	if w := do(api, http.MethodGet, "/u/%C3%A9", "", "X-Trace", "café"); w.Code != http.StatusNoContent {
		t.Errorf("valid UTF-8: %d %s", w.Code, w.Body)
	}
}

func hasCode(got []string, code string) bool {
	return slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, code) })
}

func TestMalformedQueryValueIsNotMissing(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodGet, "/q", handle[struct {
		A string `query:"a"`
		B string `query:"b" default:"x"`
		C int    `query:"c" default:"1"`
	}, struct{}])
	got := problems(do(api, http.MethodGet, "/q?a=%FF&b=%zz&c=%zz", ""))
	if want := []string{"query.a: syntax", "query.b: syntax", "query.c: syntax"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

func TestEmptyTextRejected(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodPost, "/t", handle[struct {
		Q netip.Addr `query:"q"`
		A netip.Addr `json:"a"`
	}, struct{}])
	got := problems(do(api, http.MethodPost, "/t?q=", `{"a":"::1"}`))
	if want := []string{"query.q: minLength 1"}; !slices.Equal(got, want) {
		t.Errorf("query: %q, want %q", got, want)
	}
	got = problems(do(api, http.MethodPost, "/t?q=::1", `{"a":""}`))
	if want := []string{"body/a: minLength 1"}; !slices.Equal(got, want) {
		t.Errorf("body: %q, want %q", got, want)
	}
}

func problemCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var p struct {
		Code   string            `json:"code"`
		Errors []json.RawMessage `json:"errors"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &p)
	return fmt.Sprintf("%d %s %d", w.Code, p.Code, len(p.Errors))
}

func TestCookieNameWithSpace(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodGet, "/c", handle[struct {
		Theme string `cookie:"theme" default:"light"`
	}, struct{}])
	if got := problems(do(api, http.MethodGet, "/c", "", "Cookie", "theme =dark")); !slices.Equal(got, []string{"cookie.theme: syntax"}) {
		t.Errorf("%q", got)
	}
}

func FuzzCookies(f *testing.F) {
	for _, s := range []string{"a=1; b=2", "a=\"x\"", "a=1;a=2", " a = 1", "a=", "b=1;  a=x y"} {
		f.Add(s, "a")
	}
	f.Fuzz(func(t *testing.T, header, name string) {
		cookies, err := http.ParseCookie(header)
		if err != nil || !isToken(name) {
			return
		}
		var want []string
		for _, c := range cookies {
			if c.Name == name {
				want = append(want, c.Value)
			}
		}
		v, n, malformed := findCookie(header, name)
		if malformed || n != len(want) {
			t.Fatalf("findCookie(%q, %q) = %q, %d, %v; ParseCookie finds %q", header, name, v, n, malformed, want)
		}
		if n == 1 {
			if validCookieValue(v) && strings.Trim(v, "\"") != want[0] || !validCookieValue(v) && !strings.ContainsAny(want[0], " ,") {
				t.Errorf("findCookie(%q, %q) = %q; ParseCookie %q", header, name, v, want[0])
			}
		}
	})
}

func TestMalformedCookieKeepsChecking(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodGet, "/c", handle[struct {
		Theme string `cookie:"theme"`
		N     int    `query:"n"`
	}, struct{}])
	got := problems(do(api, http.MethodGet, "/c?n=x", "", "Cookie", "theme =dark"))
	if len(got) != 2 {
		t.Errorf("%q, want a cookie and a query error", got)
	}
}

func TestIsTokenChar(t *testing.T) {
	const tchar = "!#$%&'*+-.^_`|~0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	for c := range 256 {
		if want := strings.IndexByte(tchar, byte(c)) >= 0; isTokenChar(byte(c)) != want {
			t.Errorf("isTokenChar(%q) = %v", byte(c), !want)
		}
	}
}

func TestPathParamsDocumentedNonEmpty(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodGet, "/p/{s}/{n}/{a}", handle[struct {
		S string     `path:"s"`
		N int        `path:"n"`
		A netip.Addr `path:"a"`
		Q string     `query:"q" default:""`
	}, struct{}])
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name   string
				Schema struct{ MinLength *int }
			}
		}
	}
	if err := json.Unmarshal(api.OpenAPI(), &doc); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, p := range doc.Paths["/p/{s}/{n}/{a}"]["get"].Parameters {
		got[p.Name] = p.Schema.MinLength != nil && *p.Schema.MinLength == 1
	}
	if want := map[string]bool{"s": true, "n": false, "a": true, "q": false}; !maps.Equal(got, want) {
		t.Errorf("minLength 1 on %v, want %v", got, want)
	}
}
