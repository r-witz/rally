package rally

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"uuid"
)

func newAPI() *API { return New(Config{Title: "Test API", Version: "1.0.0", Docs: true}) }

type failingReader struct{ n int }

func (f *failingReader) Read(p []byte) (int, error) {
	if f.n == 0 {
		return 0, errors.New("connection reset")
	}
	n := min(f.n, len(p))
	for i := range n {
		p[i] = ' '
	}
	f.n -= n
	return n, nil
}

type numberBody struct {
	N int `json:"n"`
}

func TestBodyReading(t *testing.T) {
	api := New(Config{Title: "T", Version: "1", MaxBody: 100})
	api.Group().Route(http.MethodPost, "/x", handle[numberBody, struct{}])
	for _, c := range []struct {
		body   io.Reader
		length int64
		want   int
	}{
		{&failingReader{n: 10}, -1, http.StatusBadRequest},
		{&failingReader{n: 1000}, -1, http.StatusRequestEntityTooLarge},
		{strings.NewReader(strings.Repeat(" ", 93) + `{"n":1}`), -1, http.StatusNoContent},
	} {
		r := httptest.NewRequest(http.MethodPost, "/x", c.body)
		r.ContentLength = c.length
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("status %d, want %d: %s", w.Code, c.want, w.Body.String())
		}
	}
	big := New(Config{Title: "T", Version: "1", MaxBody: 4 << 20})
	big.Group().Route(http.MethodPost, "/big", handle[struct {
		S string `json:"s"`
	}, struct{}])
	if w := do(big, http.MethodPost, "/big", `{"s":"`+strings.Repeat("a", 2<<20)+`"}`); w.Code != http.StatusNoContent {
		t.Errorf("2 MiB body: %d", w.Code)
	}
}

func TestBodies(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodPost, "/required", postRequired)
	for body, code := range map[string]int{"": 400, "null": 422, "[]": 422, `{"name":"x"}`: 200} {
		if w := do(api, http.MethodPost, "/required", body); w.Code != code {
			t.Errorf("body %q: %d %s", body, w.Code, w.Body.String())
		}
	}
	b := api.OpenAPI()
	if !strings.Contains(string(b), `"postRequired","requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/PostRequiredRequest"}}},"required":true}`) {
		t.Errorf("the body is not required: %s", b)
	}
}

type headersOutput struct {
	ETag    string `header:"ETag"`
	Count   string `header:"X-Count"`
	Missing string `header:"X-Missing"`
	OK      bool   `json:"ok"`
}

func TestOutputs(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodGet, "/headers", returns(headersOutput{ETag: `"abc"`, Count: "3", OK: true}, nil)).Status(http.StatusAccepted)
	api.Group().Route(http.MethodDelete, "/nothing", noop)
	api.Group().Route(http.MethodGet, "/cached", returns(struct {
		ETag string `header:"ETag"`
	}{`"abc"`}, nil)).Status(http.StatusNotModified)
	api.Group().Route(http.MethodHead, "/head", noop)
	api.Group().Route(http.MethodGet, "/large", returns(struct {
		L []string `json:"l"`
	}{slices.Repeat([]string{"0123456789"}, 500)}, nil)).Status(http.StatusCreated)

	w := do(api, http.MethodGet, "/headers", "")
	h := w.Header()
	if _, sent := h["X-Missing"]; w.Code != http.StatusAccepted || h.Get("ETag") != `"abc"` || h.Get("X-Count") != "3" ||
		sent || w.Body.String() != `{"ok":true}` {
		t.Errorf("headers: %d %v %s", w.Code, h, w.Body.String())
	}
	if w := do(api, http.MethodDelete, "/nothing", ""); w.Code != http.StatusNoContent || w.Body.Len() != 0 || w.Header().Get("Content-Type") != "" {
		t.Errorf("no content: %d %v %q", w.Code, w.Header(), w.Body.String())
	}
	if w := do(api, http.MethodHead, "/head", ""); w.Code != http.StatusOK {
		t.Errorf("HEAD: %d", w.Code)
	}
	if w := do(api, http.MethodGet, "/cached", ""); w.Code != http.StatusNotModified || w.Body.Len() != 0 || w.Header().Get("Content-Type") != "" || w.Header().Get("ETag") != `"abc"` {
		t.Errorf("not modified: %d %v %q", w.Code, w.Header(), w.Body.String())
	}
	if r := docOf(api).Paths["/cached"]["get"].Responses; r["304"].Content != nil || r["304"].Headers == nil || r["204"] != nil {
		t.Errorf("documented 304: %+v", r)
	}
	if w := do(api, http.MethodGet, "/large", ""); w.Code != http.StatusCreated || w.Header().Get("Content-Length") != "6507" {
		t.Errorf("large: %d, content-length %q", w.Code, w.Header().Get("Content-Length"))
	}
	documented := docOf(api).Paths["/headers"]["get"].Responses["202"]
	if documented.Description != "Accepted" || len(documented.Headers) != 3 || docOf(api).Paths["/large"]["get"].Responses["201"].Description != "Created" {
		t.Errorf("documented responses: %+v", docOf(api).Paths)
	}

	api = newAPI()
	api.Group().Route(http.MethodGet, "/nan", returns(struct {
		ETag string  `header:"ETag"`
		F    float64 `json:"f"`
	}{`"v1"`, math.NaN()}, nil))
	logs := captureLogs(t)
	w = do(api, http.MethodGet, "/nan", "")
	if w.Code != http.StatusInternalServerError || w.Header().Get("ETag") != "" ||
		w.Header().Get("Content-Type") != "application/problem+json" || !strings.Contains(logs.String(), "NaN") {
		t.Errorf("unencodable: %d %v %s / logs %s", w.Code, w.Header(), w.Body.String(), logs.String())
	}
}

func TestNoEcho(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodPost, "/x", handle[struct {
		QueryIP netip.Addr `query:"ip"`
		IP      netip.Addr `json:"ip"`
		ID      uuid.UUID  `json:"id"`
	}, struct{}])
	w := do(api, http.MethodPost, "/x?ip=secret1", `{"ip":"secret2","id":"secret3"}`)
	want := []string{"query.ip: format", "body/ip: format", "body/id: format uuid"}
	if w.Code != http.StatusBadRequest || !slices.Equal(problems(w), want) || strings.Contains(w.Body.String(), "secret") {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}

func TestIsJSONMediaType(t *testing.T) {
	for ct, want := range map[string]bool{
		"application/json": true, "application/json; charset=utf-8": true, " Application/JSON ": true,
		"application/problem+json": true, "application/merge-patch+json;charset=utf-8": true,
		"text/plain": false, "+json": false, "application/jsonx": false, "json": false, "": false,
	} {
		if got := isJSONMediaType(ct); got != want {
			t.Errorf("%q: got %v", ct, got)
		}
	}
}

func TestSetCookie(t *testing.T) {
	var cookies []*http.Cookie
	api := newAPI()
	api.Group().Route(http.MethodPost, "/login", func(context.Context, struct{}) (cookiesOutput, error) {
		return cookiesOutput{Cookies: cookies, ETag: `"1"`}, nil
	})
	cookies = []*http.Cookie{{Name: "session", Value: "abc", Path: "/", HttpOnly: true, Secure: true}, {Name: "theme", Value: "dark"}}
	w := do(api, http.MethodPost, "/login", "")
	if want := []string{"session=abc; Path=/; HttpOnly; Secure", "theme=dark"}; w.Code != http.StatusNoContent || !slices.Equal(w.Header()["Set-Cookie"], want) {
		t.Errorf("two cookies: %d %q", w.Code, w.Header()["Set-Cookie"])
	}
	cookies = nil
	if w := do(api, http.MethodPost, "/login", ""); w.Code != http.StatusNoContent || w.Header()["Set-Cookie"] != nil {
		t.Errorf("no cookie: %d %v", w.Code, w.Header())
	}
	logs := captureLogs(t)
	for _, bad := range [][]*http.Cookie{
		{nil},
		{{Name: "a b", Value: "x"}},
		{{Name: "ok", Value: "1"}, {Name: "s", Value: "top secret"}},
		{{Name: "s", Value: "top,secret"}},
	} {
		cookies = bad
		if w := do(api, http.MethodPost, "/login", ""); w.Code != http.StatusInternalServerError || w.Header()["Set-Cookie"] != nil || w.Header().Get("ETag") != "" {
			t.Errorf("invalid cookie %v: %d %v", bad, w.Code, w.Header())
		}
	}
	if strings.Count(logs.String(), "invalid cookie") != 4 || strings.Contains(logs.String(), "secret") {
		t.Errorf("logs: %s", logs.String())
	}
	if h := docOf(api).Paths["/login"]["post"].Responses["204"].Headers["Set-Cookie"]; h == nil || h.Description != "The session." || h.Schema.Type != "string" {
		t.Errorf("documented Set-Cookie: %+v", h)
	}
}

func postRequired(ctx context.Context, in struct {
	Name string `json:"name"`
}) (struct {
	Name string `json:"name"`
}, error) {
	return in, nil
}

type cookiesOutput struct {
	Cookies []*http.Cookie `header:"Set-Cookie" description:"The session."`
	ETag    string         `header:"ETag"`
}

func TestResponseHeaderValues(t *testing.T) {
	type out struct {
		Loc string `header:"Location"`
		N   int    `json:"n"`
	}
	for _, v := range []string{"/a\r\nX-Evil: 1", "a\x00b", " padded", "padded\t", "\x01a", "a\x7f", "a\x1fb"} {
		api := newAPI()
		api.Group().Route(http.MethodGet, "/r", returns(out{Loc: v}, nil))
		w := do(api, http.MethodGet, "/r", "")
		if w.Code != http.StatusInternalServerError || w.Header().Get("Location") != "" {
			t.Errorf("%q: %d Location=%q", v, w.Code, w.Header().Get("Location"))
		}
	}
	api := newAPI()
	api.Group().Route(http.MethodGet, "/r", returns(out{Loc: "/café?a=1\tb c"}, nil))
	if w := do(api, http.MethodGet, "/r", ""); w.Code != http.StatusOK {
		t.Errorf("valid value: %d", w.Code)
	}
}

func TestBodyNotAllowed(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodPost, "/act", handle[struct {
		Q string `query:"q" default:""`
	}, struct{}])
	if got := problemCode(t, do(api, http.MethodPost, "/act?q=%zz", "{}")); got != "400 bodyNotAllowed 0" {
		t.Errorf("body: %s", got)
	}
	r := httptest.NewRequest(http.MethodPost, "/act", strings.NewReader("{}"))
	r.ContentLength = -1
	w := httptest.NewRecorder()
	api.ServeHTTP(w, r)
	if got := problemCode(t, w); got != "400 bodyNotAllowed 0" {
		t.Errorf("chunked body: %s", got)
	}
	r = httptest.NewRequest(http.MethodPost, "/act", strings.NewReader(""))
	r.ContentLength = -1
	w = httptest.NewRecorder()
	api.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent {
		t.Errorf("empty chunked body: %d", w.Code)
	}
	if w := do(api, http.MethodPost, "/act", ""); w.Code != http.StatusNoContent {
		t.Errorf("no body: %d", w.Code)
	}
	if got := problemCode(t, do(api, http.MethodPost, "/act", "1")); got != "400 bodyNotAllowed 0" {
		t.Errorf("one byte: %s", got)
	}
	if !strings.Contains(string(api.OpenAPI()), "bodyNotAllowed") {
		t.Error("bodyNotAllowed is not documented")
	}
}

func TestQValues(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodGet, "/r", returns(struct {
		N int `json:"n"`
	}{}, nil))
	for accept, want := range map[string]int{
		"application/json;q=abc":    406,
		"application/json;q=1.5":    406,
		"application/json;q=0.0001": 406,
		"application/json;q=":       406,
		"application/json;q=0.001":  200,
		"application/json;q=1.000":  200,
		"application/json;q=.2":     200,
		"application/json; q=0":     406,
	} {
		if w := do(api, http.MethodGet, "/r", "", "Accept", accept); w.Code != want {
			t.Errorf("%q: %d, want %d", accept, w.Code, want)
		}
	}
}

func TestContentTypeGrammar(t *testing.T) {
	api := newAPI()
	routeBody[struct {
		N int `json:"n"`
	}](api)
	for ct, want := range map[string]int{
		"application/+json":                   415,
		"application/json; charset":           415,
		"application/json; =utf-8":            415,
		"appli cation/json":                   415,
		"application/json; charset=\"utf-8\"": 204,
		"application/json;":                   204,
		"application/problem+json":            204,
		"application/json; a=b ;c=d":          204,
		"application/json;;charset=utf-8":     204,
		"application/json; a=\"\"":            204,
		"application/json; a=\" \\\"\tb\"":    204,
		"application/json; a=b c=d":           415,
		"application/json;@a=b":               415,
		"application/json; a=@b":              415,
		"application/json; a=":                415,
		"application/json; a=\"abc":           415,
		"application/json; a=\"a\\":           415,
		"application/json; a=\"a\\\"":         415,
		"application/json; a=\"a\x01\"":       415,
		"application/json; a=\"\x7f\"":        415,
		"x y/a+json":                          415,
		"application/a b+json":                415,
	} {
		if w := do(api, http.MethodPost, "/x", `{"n":1}`, "Content-Type", ct); w.Code != want {
			t.Errorf("%q: %d, want %d", ct, w.Code, want)
		}
	}
}

func TestSetCookieRules(t *testing.T) {
	for _, c := range []struct {
		cookie *http.Cookie
		why    string
	}{
		{&http.Cookie{Name: "a", Value: "b", SameSite: http.SameSiteNoneMode}, "SameSite=None needs Secure"},
		{&http.Cookie{Name: "a", Value: "b", SameSite: http.SameSite(99)}, "unknown SameSite value"},
		{&http.Cookie{Name: "a", Value: "b", SameSite: http.SameSite(-1)}, "unknown SameSite value"},
		{&http.Cookie{Name: "__Secure-a", Value: "b"}, "a __Secure- cookie needs Secure"},
		{&http.Cookie{Name: "__Secure-", Value: "b"}, "a __Secure- cookie needs Secure"},
		{&http.Cookie{Name: "__Host-a", Value: "b", Secure: true, Path: "/", Domain: "example.com"}, "a __Host- cookie needs"},
		{&http.Cookie{Name: "__Host-a", Value: "b", Secure: true}, "a __Host- cookie needs"},
		{&http.Cookie{Name: "a", Value: "b", Raw: "a=b"}, "Raw, RawExpires or Unparsed is set"},
		{&http.Cookie{Name: "a", Value: "b", Unparsed: []string{"x"}}, "Raw, RawExpires or Unparsed is set"},
		{&http.Cookie{Name: "a", Value: "b", SameSite: http.SameSiteNoneMode, Secure: true}, ""},
		{&http.Cookie{Name: "__Host-a", Value: "b", Secure: true, Path: "/"}, ""},
	} {
		logs := captureLogs(t)
		api := newAPI()
		api.Group().Route(http.MethodGet, "/s", returns(struct {
			C []*http.Cookie `header:"Set-Cookie"`
		}{[]*http.Cookie{c.cookie}}, nil))
		w := do(api, http.MethodGet, "/s", "")
		if c.why == "" {
			if w.Code != http.StatusNoContent || w.Header().Get("Set-Cookie") == "" {
				t.Errorf("%s: %d %q", c.cookie.Name, w.Code, w.Header().Get("Set-Cookie"))
			}
			continue
		}
		if w.Code != http.StatusInternalServerError || w.Header().Get("Set-Cookie") != "" || !strings.Contains(logs.String(), c.why) {
			t.Errorf("%+v: %d %q, log %q", c.cookie, w.Code, w.Header().Get("Set-Cookie"), logs)
		}
	}
}

func TestContentTypeAndLengthChecks(t *testing.T) {
	api := New(Config{Title: "T", Version: "1", MaxBody: 7})
	routeBody[struct {
		N int `json:"n"`
	}](api)
	r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"n":1}`))
	r.Header["Content-Type"] = []string{"application/json", "application/json"}
	w := httptest.NewRecorder()
	api.ServeHTTP(w, r)
	if w.Code != http.StatusUnsupportedMediaType {
		t.Errorf("two Content-Type fields: %d", w.Code)
	}
	if w := do(api, http.MethodPost, "/x", `{"n":1}`); w.Code != http.StatusNoContent {
		t.Errorf("a body of MaxBody bytes: %d %s", w.Code, w.Body)
	}
	if w := do(api, http.MethodPost, "/x", `{"n":12}`); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("one byte over MaxBody: %d", w.Code)
	}
}

func TestInvalidMapKeyInResponse(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodGet, "/m", returns(struct {
		M map[string]int `json:"m"`
	}{map[string]int{"a\xff": 1, "a\xfe": 2}}, nil))
	if w := do(api, http.MethodGet, "/m", ""); w.Code != http.StatusInternalServerError {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestErrorsOnlyWithValidation(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodPost, "/b", handle[struct {
		Q int `query:"q"`
		N int `json:"n"`
	}, struct{}])
	if got := problemCode(t, do(api, http.MethodPost, "/b?q=x", "{}", "Content-Type", "text/plain")); got != "415 unsupportedMediaType 0" {
		t.Errorf("415: %s", got)
	}
	if got := problemCode(t, do(api, http.MethodPost, "/b?q=x", "")); got != "400 bodyRequired 0" {
		t.Errorf("bodyRequired: %s", got)
	}
}

func TestErrorCap(t *testing.T) {
	api := newAPI()
	routeBody[struct {
		L []int `json:"l" maxItems:"1000"`
	}](api)
	items := strings.Repeat(`"x",`, 150)
	if got := problemCode(t, do(api, http.MethodPost, "/x", `{"l":[`+items+"1]}")); got != "422 validationFailed 100" {
		t.Errorf("well-formed: %s", got)
	}
	if got := problemCode(t, do(api, http.MethodPost, "/x", `{"l":[`+items+"1]")); got != "400 malformedJson 100" {
		t.Errorf("malformed after the cap: %s", got)
	}
	long := strings.Repeat("k", 200)
	var b strings.Builder
	b.WriteString("{")
	for i := range 150 {
		fmt.Fprintf(&b, `"%s%d":1,`, long, i)
	}
	b.WriteString(`"l":[]}`)
	w := do(api, http.MethodPost, "/x", b.String())
	var p struct{ Errors []struct{ Pointer string } }
	_ = json.Unmarshal(w.Body.Bytes(), &p)
	total := 0
	for _, e := range p.Errors {
		total += len(e.Pointer)
	}
	if total > 16<<10 {
		t.Errorf("pointers take %d bytes", total)
	}
	for _, e := range p.Errors {
		if e.Pointer == "" {
			t.Errorf("an error without its pointer among %d", len(p.Errors))
			break
		}
	}
	huge := strings.Repeat("k", 20000)
	for _, body := range []string{
		`{"` + huge + `":1,"l":[]}`,
		`{"l":["x"],"` + huge + `":1}`,
		`{"` + huge + `":{"a":1,"b":2},"l":["x"]}`,
	} {
		p.Errors = nil
		_ = json.Unmarshal(do(api, http.MethodPost, "/x", body).Body.Bytes(), &p)
		if len(p.Errors) != 1 || p.Errors[0].Pointer == "" {
			t.Errorf("%.30s: %d errors, want 1 with its pointer", body, len(p.Errors))
		}
	}
}

var (
	qGrammar     = regexp.MustCompile(`^(?:0(?:\.[0-9]{0,3})?|1(?:\.0{0,3})?|\.[0-9]{1,3})$`)
	tchar        = "[!#$%&'*+\\-.^_`|~0-9A-Za-z]"
	mediaGrammar = regexp.MustCompile("^[ \t]*(" + tchar + "+)/(" + tchar + "+)(?:[ \t]*;[ \t]*(?:" + tchar + "+=(?:" + tchar + "+|\"(?:[^\\x00-\\x08\\x0a-\\x1f\"\\\\\\x7f]|\\\\[\t\\x20-\\x7e\\x{80}-\\x{10FFFF}])*\"))?)*[ \t]*$")
)

func FuzzQValues(f *testing.F) {
	for _, s := range []string{"0", "1", "0.5", ".2", "1.000", "1.001", "0.", "", "."} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		want := false
		if qGrammar.MatchString(v) {
			x, _ := strconv.ParseFloat(v, 64)
			want = x > 0
		}
		if got := nonzeroQ(v); got != want {
			t.Errorf("nonzeroQ(%q) = %v, want %v", v, got, want)
		}
	})
}

func FuzzContentType(f *testing.F) {
	for _, s := range []string{"application/json", "application/json; charset=utf-8", "text/plain", "application/problem+json;a=\"b\\\"c\"", " a/b ; ; x=y "} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, ct string) {
		m := mediaGrammar.FindStringSubmatch(ct)
		want := m != nil && (strings.EqualFold(m[1], "application") && strings.EqualFold(m[2], "json") ||
			len(m[2]) > 5 && strings.EqualFold(m[2][len(m[2])-5:], "+json"))
		if got := isJSONMediaType(ct); got != want {
			t.Errorf("isJSONMediaType(%q) = %v, want %v", ct, got, want)
		}
	})
}

func TestBodyOverRealServers(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodDelete, "/n", func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil })
	api.Group().Route(http.MethodPost, "/n", func(_ context.Context, in struct {
		A int `json:"a"`
	}) (struct{}, error) {
		return struct{}{}, nil
	})
	for _, h2 := range []bool{false, true} {
		srv := httptest.NewUnstartedServer(api)
		srv.EnableHTTP2 = h2
		srv.StartTLS()
		client := srv.Client()
		for _, c := range []struct {
			method, body  string
			unknownLength bool
			want          int
		}{
			{"DELETE", "", false, 204},
			{"DELETE", "{}", false, 400},
			{"DELETE", "{}", true, 400},
			{"DELETE", "", true, 204},
			{"POST", `{"a":1}`, true, 204},
			{"POST", `{"a":1}`, false, 204},
		} {
			var body io.Reader = strings.NewReader(c.body)
			if c.unknownLength {
				body = io.MultiReader(strings.NewReader(c.body))
			}
			req, _ := http.NewRequest(c.method, srv.URL+"/n", body)
			if c.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			io.Copy(io.Discard, res.Body)
			res.Body.Close()
			if res.StatusCode != c.want || res.ProtoMajor != map[bool]int{false: 1, true: 2}[h2] {
				t.Errorf("h2 %v %s %q unknown length %v: %s %d, want %d", h2, c.method, c.body, c.unknownLength, res.Proto, res.StatusCode, c.want)
			}
		}
		srv.Close()
	}
}
