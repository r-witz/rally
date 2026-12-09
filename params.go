package rally

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
)

type paramIn uint8

const (
	inPath paramIn = iota + 1
	inQuery
	inHeader
	inCookie
)

var inNames = [...]string{inPath: "path", inQuery: "query", inHeader: "header", inCookie: "cookie"}

var paramTags = [...][]string{
	inPath:   slices.Concat([]string{"path"}, docTags, ruleTags),
	inQuery:  slices.Concat([]string{"query", "default"}, docTags, ruleTags),
	inHeader: slices.Concat([]string{"header", "default"}, docTags, ruleTags),
	inCookie: slices.Concat([]string{"cookie", "default"}, docTags, ruleTags),
}

type paramBinder struct {
	in       paramIn
	name     string
	key      string
	index    []int
	required bool
	def      string
	hasDef   bool
	one      func(d *decodeState, s string, v reflect.Value)
	many     func(d *decodeState, values []string, v reflect.Value)
}

func paramLocation(f reflect.StructField) (in paramIn, name string) {
	for in := inPath; in <= inCookie; in++ {
		if v := f.Tag.Get(inNames[in]); v != "" {
			name, opts, _ := strings.Cut(v, ",")
			if opts != "" {
				panic(fmt.Errorf("rally: unknown option %q on %s parameter %q", opts, inNames[in], name))
			}
			return in, name
		}
	}
	return 0, ""
}

func newParamBinder(r *Route, f reflect.StructField, index []int) (paramBinder, *param) {
	in, name := paramLocation(f)
	where := fmt.Sprintf("%s parameter %q of %s", inNames[in], name, r.route)
	if name == "" {
		panic(fmt.Errorf("rally: %s needs a name", where))
	}
	if !f.IsExported() {
		panic(fmt.Errorf("rally: %s is the unexported field %s, which rally cannot set: export it", where, f.Name))
	}
	if in == inPath && !slices.Contains(pathParams(r.path), name) {
		panic(fmt.Errorf("rally: %s is not in the path", where))
	}
	rules, items := parseRules(where, f.Tag, f.Type, paramTags[in])
	b := paramBinder{in: in, name: name, index: index}
	if in == inHeader {
		b.key = checkHeaderName(name, where)
		if field, ok := movedHeaders[b.key]; ok {
			panic(fmt.Errorf("rally: %s: net/http moves %s out of the request headers into Request.%s, which rally does not read", where, b.key, field))
		}
		if b.key == "Cookie" {
			panic(fmt.Errorf("rally: %s: read each cookie with a cookie parameter, cookie:\"name\"", where))
		}
	}
	if in == inCookie && !isToken(name) {
		panic(fmt.Errorf("rally: %q is not a valid cookie name (%s)", name, where))
	}

	t := f.Type
	s := r.core.registry.valueSchema(t, false, rules, items)
	if kindOf(t) == kindSlice {
		if in != inQuery {
			panic(fmt.Errorf("rally: %s: only query parameters can be lists", where))
		}
		if t.Elem().Kind() == reflect.Pointer {
			panic(fmt.Errorf("rally: %s is a list of pointers, but a query string cannot say null: use []%s", where, t.Elem().Elem()))
		}
		b.many = sliceParamSetter(rules, paramSetter(where, t.Elem(), items))
	} else {
		b.one = paramSetter(where, t, rules)
	}
	if k := kindOf(t); in == inPath && (k == kindString || k == kindText) && s.MinLength == nil {
		s.MinLength = new(1)
	}
	b.def, b.hasDef = f.Tag.Lookup("default")
	b.required = in == inPath || !b.hasDef && kindOf(t) != kindPointer
	if b.hasDef {
		s.Default = b.staticValue(t, where, "default", b.def)
	}
	if example, ok := f.Tag.Lookup("example"); ok {
		s.Examples = []any{b.staticValue(t, where, "example", example)}
	}
	d := &param{Name: name, In: inNames[in], Description: f.Tag.Get("description"), Required: b.required, Schema: s}
	if in == inCookie {
		d.Style = "cookie"
	}
	return b, d
}

func (b *paramBinder) staticValue(t reflect.Type, where, name, s string) json.RawMessage {
	v := reflect.New(t).Elem()
	d := &decodeState{}
	if b.many != nil {
		b.many(d, splitCSV(s), v)
	} else {
		b.one(d, s, v)
	}
	if len(d.errs) > 0 {
		panic(fmt.Errorf("rally: invalid %s %q for %s: %v", name, s, where, &d.errs[0]))
	}
	return json.RawMessage(jsonValue(where, t, name, s))
}

type queryValue struct {
	s     string
	ok    bool
	bad   bool
	items []string
}

func (p *plan) bindParams(d *decodeState, r *http.Request, in reflect.Value) {
	var query []queryValue
	if r.URL.RawQuery != "" {
		query = p.parseQuery(d, r.URL.RawQuery)
	}
	for i := range p.params {
		b := &p.params[i]
		d.in, d.param = inNames[b.in], b.name
		var s string
		var items []string
		present := false
		switch b.in {
		case inPath:
			if s = r.PathValue(b.name); s == "" {
				d.emptyPath = true
				continue
			}
			present = true
		case inQuery:
			if query != nil {
				if query[i].bad {
					continue
				}
				s, present, items = query[i].s, query[i].ok, query[i].items
			}
		case inHeader:
			v := r.Header[b.key]
			if len(v) > 1 {
				d.addErr("duplicate", "")
				continue
			}
			if present = len(v) == 1; present {
				s = v[0]
			}
		case inCookie:
			v := r.Header["Cookie"]
			n := len(v)
			malformed := false
			if n == 1 {
				s, n, malformed = findCookie(v[0], b.name)
			}
			if malformed {
				d.addErr("syntax", "")
				continue
			}
			if n > 1 {
				d.addErr("duplicate", "")
				continue
			}
			if present = n == 1; present && !validCookieValue(s) {
				d.addErr("syntax", "")
				continue
			}
		}
		if present && (b.in == inPath || b.in == inHeader) && !validText(s) {
			d.addErr("syntax", "")
			continue
		}
		if !present {
			if !b.hasDef {
				if b.required {
					d.addErr("required", "")
				}
				continue
			}
			s = b.def
		}
		v := fieldByIndex(in, b.index)
		if b.many != nil {
			if !present {
				items = splitCSV(s)
			}
			b.many(d, items, v)
		} else {
			b.one(d, s, v)
		}
	}
	d.in, d.param = "", ""
}

func (p *plan) parseQuery(d *decodeState, raw string) []queryValue {
	values := slices.Grow(d.query[:0], len(p.params))[:len(p.params)]
	clear(values)
	d.query = values
	d.in = "query"
	for raw != "" {
		var pair string
		pair, raw, _ = strings.Cut(raw, "&")
		if pair == "" {
			continue
		}
		k, v, _ := strings.Cut(pair, "=")
		i := p.queryParam(k)
		if i < 0 {
			d.param = ""
			if name, ok := unescapeQuery(d, k); ok {
				d.param = name
				d.addErr("additionalProperties", "")
			}
			continue
		}
		d.param = p.params[i].name
		s, ok := unescapeQuery(d, v)
		switch {
		case !ok:
			values[i].ok, values[i].bad = true, true
		case p.params[i].many != nil:
			values[i].ok = true
			values[i].items = append(values[i].items, s)
		case values[i].ok:
			d.addErr("duplicate", "")
		default:
			values[i] = queryValue{s: s, ok: true}
		}
	}
	return values
}

func (p *plan) queryParam(rawKey string) int {
	for i := range p.params {
		if p.params[i].in == inQuery && queryKeyIs(rawKey, p.params[i].name) {
			return i
		}
	}
	return -1
}

func unescapeQuery(d *decodeState, s string) (string, bool) {
	u, err := url.QueryUnescape(s)
	if err != nil || !validText(u) {
		d.addErr("syntax", "")
		return "", false
	}
	return u, true
}

var movedHeaders = map[string]string{"Host": "Host", "Transfer-Encoding": "TransferEncoding", "Trailer": "Trailer"}

func checkHeaderName(name, where string) string {
	if !isToken(name) {
		panic(fmt.Errorf("rally: %q is not a valid header name (%s)", name, where))
	}
	return http.CanonicalHeaderKey(name)
}

func isToken(name string) bool {
	for i := range len(name) {
		if !isTokenChar(name[i]) {
			return false
		}
	}
	return name != ""
}

func isTokenChar(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

func findCookie(header, name string) (value string, n int, malformed bool) {
	for header != "" {
		var pair string
		pair, header, _ = strings.Cut(header, ";")
		k, v, ok := strings.Cut(strings.TrimSpace(pair), "=")
		switch {
		case ok && k == name:
			value, n = v, n+1
		case strings.TrimSpace(k) == name:
			malformed = true
		}
	}
	return value, n, malformed
}

func validCookieValue(v string) bool {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		v = v[1 : len(v)-1]
	}
	for i := range len(v) {
		if c := v[i]; c < 0x21 || c > 0x7e || c == '"' || c == ',' || c == ';' || c == '\\' {
			return false
		}
	}
	return true
}

func queryKeyIs(raw, key string) bool {
	j := 0
	for i := 0; i < len(raw); i, j = i+1, j+1 {
		c := raw[i]
		switch c {
		case '+':
			c = ' '
		case '%':
			hi, lo := unhex(raw, i+1), unhex(raw, i+2)
			if hi < 0 || lo < 0 {
				return false
			}
			c, i = byte(hi<<4|lo), i+2
		}
		if j == len(key) || key[j] != c {
			return false
		}
	}
	return j == len(key)
}

func unhex(s string, i int) int {
	if i < len(s) {
		switch c := s[i]; {
		case '0' <= c && c <= '9':
			return int(c - '0')
		case 'a' <= c && c <= 'f':
			return int(c - 'a' + 10)
		case 'A' <= c && c <= 'F':
			return int(c - 'A' + 10)
		}
	}
	return -1
}

func splitCSV(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

func paramSetter(where string, t reflect.Type, r *rules) func(d *decodeState, s string, v reflect.Value) {
	switch kindOf(t) {
	case kindPointer:
		et := t.Elem()
		elem := paramSetter(where, et, r)
		return func(d *decodeState, s string, v reflect.Value) {
			p := reflect.New(et)
			elem(d, s, p.Elem())
			v.Set(p)
		}
	case kindText:
		if t == timeType {
			return func(d *decodeState, s string, v reflect.Value) { setTime(d, []byte(s), v) }
		}
		if readsText(t) {
			text := newTextSetter(t, r)
			return func(d *decodeState, s string, v reflect.Value) { text.set(d, []byte(s), v) }
		}
	case kindString:
	case kindBool:
		return func(d *decodeState, s string, v reflect.Value) {
			if s != "true" && s != "false" {
				d.addErr("type", `"boolean"`)
				return
			}
			v.SetBool(s == "true")
		}
	case kindInt:
		return intParamSetter(newIntSetter[int64](t, r))
	case kindUint:
		return intParamSetter(newIntSetter[uint64](t, r))
	case kindFloat:
		f := newFloatSetter(t, r)
		return func(d *decodeState, s string, v reflect.Value) {
			if _, ok := parseDecimal(s); !ok || !f.set(d, []byte(s), v) {
				d.addErr("type", `"number"`)
			}
		}
	default:
		panic(fmt.Errorf("rally: unsupported type %s for %s", t, where))
	}
	r = stringRules(r)
	return func(d *decodeState, s string, v reflect.Value) { setString(d, s, v, r) }
}

func intParamSetter[T int64 | uint64](n *intSetter[T]) func(d *decodeState, s string, v reflect.Value) {
	return func(d *decodeState, s string, v reflect.Value) {
		if _, ok := parseDecimal(s); ok {
			n.set(d, []byte(s), !strings.ContainsAny(s, ".eE"), v)
		} else {
			d.addErr("type", `"integer"`)
		}
	}
}

func sliceParamSetter(r *rules, elem func(*decodeState, string, reflect.Value)) func(*decodeState, []string, reflect.Value) {
	limit := -1
	if r != nil && r.maxItems != nil {
		limit = *r.maxItems
	}
	return func(d *decodeState, values []string, v reflect.Value) {
		tooMany := limit >= 0 && len(values) > limit
		if tooMany {
			values = values[:limit]
		}
		v.Grow(len(values))
		v.SetLen(len(values))
		errs := len(d.errs)
		for i, s := range values {
			if len(d.errs) == maxErrors {
				break
			}
			elem(d, s, v.Index(i))
		}
		if tooMany {
			d.addErr("maxItems", r.expMaxItems)
		}
		if r != nil {
			r.checkArray(d, v, len(d.errs) == errs)
		}
	}
}
