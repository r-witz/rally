package rally

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
)

type operationHandler[I, O any] struct {
	*plan
	handler func(context.Context, I) (O, error)
}

func (h *operationHandler[I, O]) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer recoverPanic(w, r)
	if h.outEnc != nil && !acceptsJSON(r.Header["Accept"]) {
		writeProblem(w, errNotAcceptable)
		return
	}
	if h.bodyDec == nil && r.ContentLength != 0 && hasBody(r) {
		writeProblem(w, errBodyNotAllowed)
		return
	}
	s := getState()
	defer putState(s)
	var in I
	if (len(h.params) > 0 || h.bodyDec != nil || r.URL.RawQuery != "") && !h.readInput(w, r, reflect.ValueOf(&in).Elem(), &s.dec) {
		return
	}
	out, err := h.handler(r.Context(), in)
	if err != nil {
		h.writeHandlerError(w, r, err)
		return
	}
	h.writeOutput(w, r, reflect.ValueOf(&out).Elem(), &s.enc)
}

func (p *plan) writeHandlerError(w http.ResponseWriter, r *http.Request, err error) {
	if pr := asProblem(err); pr != nil && !slices.Contains(p.codes[pr.Status], pr.Code) {
		err = fmt.Errorf("undeclared error, list it in the route's Errors: %v", err)
	}
	writeError(w, r, err)
}

const maxQueryParams = 10000

var errReadLimit = errors.New("request body too large")

var jsonContentType = []string{"application/json"}

const netHTTPSetsContentLengthUpTo = 2048

type state struct {
	dec decodeState
	enc encodeState
}

const maxPooledBytes = 1 << 20

var statePool = sync.Pool{New: func() any { return &state{enc: encodeState{buf: make([]byte, 0, 1024)}} }}

func getState() *state { return statePool.Get().(*state) }

func putState(s *state) {
	d, e := &s.dec, &s.enc
	if cap(d.body)+cap(d.scratch)+cap(e.buf) > maxPooledBytes {
		return
	}
	clear(d.errs)
	clear(d.query)
	*d = decodeState{errs: d.errs[:0], frames: d.frames[:0], scratch: d.scratch, body: d.body, query: d.query[:0]}
	*e = encodeState{buf: e.buf[:0]}
	statePool.Put(s)
}

func hasBody(r *http.Request) bool {
	if r.ContentLength != -1 {
		return r.ContentLength > 0
	}
	var b [1]byte
	n, _ := io.ReadFull(r.Body, b[:])
	return n > 0
}

func (p *plan) readInput(w http.ResponseWriter, r *http.Request, in reflect.Value, d *decodeState) bool {
	if q := r.URL.RawQuery; q != "" && strings.Count(q, "&") >= maxQueryParams {
		writeProblem(w, errTooManyParams)
		return false
	}
	var ct []string
	if p.bodyDec != nil {
		ct = r.Header["Content-Type"]
		if pr := p.checkBodyHeaders(r, ct); pr != nil {
			writeProblem(w, pr)
			return false
		}
	}
	if len(p.params) > 0 || r.URL.RawQuery != "" {
		p.bindParams(d, r, in)
	}
	if d.emptyPath {
		writeProblem(w, errNoRoute)
		return false
	}
	var pr *problem
	if p.bodyDec != nil {
		pr = p.readBody(d, r, in, len(ct) == 1)
	}
	switch {
	case pr == nil && len(d.errs) == 0:
		return true
	case pr == nil && d.errs[0].In == "body":
		pr = errBodyInvalid
	case pr == nil:
		pr = errParamsInvalid
	case pr != errMalformedJSON:
		writeProblem(w, pr)
		return false
	}
	m := *pr
	m.Errors = d.errs
	writeProblem(w, &m)
	return false
}

func (p *plan) checkBodyHeaders(r *http.Request, ct []string) *problem {
	if len(ct) > 1 || len(ct) == 1 && !isJSONMediaType(ct[0]) {
		return errUnsupportedMediaType
	}
	if r.ContentLength > p.maxBody {
		return errBodyTooLarge
	}
	return nil
}

var (
	errParamsInvalid        = newProblem(http.StatusBadRequest, "validationFailed")
	errBodyInvalid          = newProblem(http.StatusUnprocessableEntity, "validationFailed")
	errTooManyParams        = newProblem(http.StatusBadRequest, "tooManyQueryParameters")
	errNotAcceptable        = newProblem(http.StatusNotAcceptable, "notAcceptable")
	errMalformedJSON        = newProblem(http.StatusBadRequest, "malformedJson")
	errBodyRequired         = newProblem(http.StatusBadRequest, "bodyRequired")
	errBodyUnreadable       = newProblem(http.StatusBadRequest, "bodyUnreadable")
	errBodyTooLarge         = newProblem(http.StatusRequestEntityTooLarge, "bodyTooLarge")
	errUnsupportedMediaType = newProblem(http.StatusUnsupportedMediaType, "unsupportedMediaType")
	errBodyNotAllowed       = newProblem(http.StatusBadRequest, "bodyNotAllowed")
	errNoRoute              = newProblem(http.StatusNotFound, "notFound")
)

func (p *plan) readBody(d *decodeState, r *http.Request, in reflect.Value, hasContentType bool) *problem {
	announced := int(min(max(r.ContentLength+1, 4096), 64<<10))
	buf, err := readAll(r.Body, slices.Grow(d.body[:0], announced), p.maxBody)
	d.body = buf
	if errors.Is(err, errReadLimit) {
		return errBodyTooLarge
	}
	if err != nil {
		return errBodyUnreadable
	}
	if len(buf) == 0 {
		return errBodyRequired
	}
	if !hasContentType {
		return errUnsupportedMediaType
	}
	if err := d.decode(p.bodyDec, buf, in, "body"); err != nil {
		if len(d.errs) == maxErrors {
			d.errs = d.errs[:maxErrors-1]
		}
		d.errs = append(d.errs, errorDetail{Code: "syntax", In: "body"})
		return errMalformedJSON
	}
	return nil
}

func readAll(r io.Reader, buf []byte, limit int64) ([]byte, error) {
	for {
		if len(buf) == cap(buf) {
			buf = append(buf, 0)[:len(buf)]
		}
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if int64(len(buf)) > limit {
			return buf, errReadLimit
		}
		if err == io.EOF {
			return buf, nil
		}
		if err != nil {
			return buf, err
		}
	}
}

func acceptsJSON(fields []string) bool {
	if len(fields) == 0 {
		return true
	}
	best, accepted := -1, false
	for _, field := range fields {
		for r := range strings.SplitSeq(field, ",") {
			mt, params, _ := strings.Cut(r, ";")
			mt = strings.TrimSpace(mt)
			spec := -1
			switch {
			case strings.EqualFold(mt, "application/json"):
				spec = 2
			case strings.EqualFold(mt, "application/*"):
				spec = 1
			case mt == "*/*":
				spec = 0
			}
			if spec < 0 || spec < best {
				continue
			}
			ok := true
			for p := range strings.SplitSeq(params, ";") {
				if k, v, _ := strings.Cut(p, "="); strings.EqualFold(strings.TrimSpace(k), "q") {
					ok = nonzeroQ(strings.TrimSpace(v))
				}
			}
			if spec > best || ok {
				best, accepted = spec, ok
			}
		}
	}
	return accepted
}

func nonzeroQ(v string) bool {
	whole, frac, _ := strings.Cut(v, ".")
	if len(frac) > 3 || strings.Trim(frac, "0123456789") != "" {
		return false
	}
	switch whole {
	case "0", "":
		return strings.Trim(frac, "0") != ""
	case "1":
		return strings.Trim(frac, "0") == ""
	}
	return false
}

func isJSONMediaType(ct string) bool {
	if ct == "application/json" {
		return true
	}
	mt, params := ct, ""
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		mt, params = ct[:i], ct[i:]
	}
	typ, sub, _ := strings.Cut(strings.Trim(mt, " \t"), "/")
	if !isToken(typ) || !isToken(sub) || !validParams(params) {
		return false
	}
	return strings.EqualFold(typ, "application") && strings.EqualFold(sub, "json") ||
		len(sub) > len("+json") && strings.EqualFold(sub[len(sub)-len("+json"):], "+json")
}

func validParams(s string) bool {
	for {
		s = strings.TrimLeft(s, " \t")
		if s == "" {
			return true
		}
		if s[0] != ';' {
			return false
		}
		s = strings.TrimLeft(s[1:], " \t")
		if s == "" || s[0] == ';' {
			continue
		}
		i := 0
		for i < len(s) && isTokenChar(s[i]) {
			i++
		}
		if i == 0 || i == len(s) || s[i] != '=' {
			return false
		}
		s = s[i+1:]
		if s != "" && s[0] == '"' {
			i = 1
			for i < len(s) && s[i] != '"' {
				if s[i] == '\\' {
					i++
				}
				if i >= len(s) || s[i] < ' ' && s[i] != '\t' || s[i] == 0x7f {
					return false
				}
				i++
			}
			if i >= len(s) {
				return false
			}
			s = s[i+1:]
			continue
		}
		i = 0
		for i < len(s) && isTokenChar(s[i]) {
			i++
		}
		if i == 0 {
			return false
		}
		s = s[i:]
	}
}

func (p *plan) writeOutput(w http.ResponseWriter, r *http.Request, out reflect.Value, e *encodeState) {
	if p.outEnc != nil {
		if err := e.encode(p.outEnc, out); err != nil {
			writeError(w, r, fmt.Errorf("encoding response body: %w", err))
			return
		}
	}
	for i := range p.headers {
		hw := &p.headers[i]
		if v := fieldByIndex(out, hw.index).String(); !validHeaderValue(v) {
			writeError(w, r, fmt.Errorf("invalid value %q for response header %s", v, hw.key))
			return
		}
	}
	if p.setCookie != nil && !p.writeCookies(w, r, out) {
		return
	}
	h := w.Header()
	for i := range p.headers {
		hw := &p.headers[i]
		if v := fieldByIndex(out, hw.index).String(); v != "" {
			h[hw.key] = []string{v}
		}
	}
	if p.outEnc == nil {
		w.WriteHeader(p.status)
		return
	}
	if _, ok := h["Content-Type"]; !ok {
		h["Content-Type"] = jsonContentType
	}
	if len(e.buf) > netHTTPSetsContentLengthUpTo {
		h["Content-Length"] = []string{strconv.Itoa(len(e.buf))}
	}
	w.WriteHeader(p.status)
	_, _ = w.Write(e.buf)
}

func validHeaderValue(v string) bool {
	if v != "" && (v[0] == ' ' || v[0] == '\t' || v[len(v)-1] == ' ' || v[len(v)-1] == '\t') {
		return false
	}
	for i := 0; i < len(v); i++ {
		if c := v[i]; c < ' ' && c != '\t' || c == 0x7f {
			return false
		}
	}
	return true
}

func checkCookie(c *http.Cookie) error {
	var why string
	switch {
	case c.SameSite < 0 || c.SameSite > http.SameSiteNoneMode:
		why = "unknown SameSite value"
	case c.SameSite == http.SameSiteNoneMode && !c.Secure:
		why = "SameSite=None needs Secure"
	case hasPrefixFold(c.Name, "__Secure-") && !c.Secure:
		why = "a __Secure- cookie needs Secure"
	case hasPrefixFold(c.Name, "__Host-") && (!c.Secure || c.Domain != "" || c.Path != "/"):
		why = "a __Host- cookie needs Secure, Path=/ and no Domain"
	case c.Raw != "" || c.RawExpires != "" || len(c.Unparsed) > 0:
		why = "Raw, RawExpires and Unparsed are only set on parsed cookies, and String ignores them"
	default:
		return nil
	}
	return fmt.Errorf("invalid cookie %q in Set-Cookie: %s", c.Name, why)
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func (p *plan) writeCookies(w http.ResponseWriter, r *http.Request, out reflect.Value) bool {
	cookies, _ := reflect.TypeAssert[[]*http.Cookie](fieldByIndex(out, p.setCookie))
	lines := make([]string, len(cookies))
	for i, c := range cookies {
		var err error
		switch {
		case c == nil:
			err = errors.New("invalid cookie in Set-Cookie: nil")
		case c.Valid() != nil:
			err = fmt.Errorf("invalid cookie %q in Set-Cookie: %w", c.Name, c.Valid())
		case strings.ContainsAny(c.Value, " ,"):
			err = fmt.Errorf("invalid cookie %q in Set-Cookie: a space or a comma in the value is not a cookie-octet (RFC 6265 §4.1.1)", c.Name)
		default:
			err = checkCookie(c)
		}
		if err != nil {
			writeError(w, r, err)
			return false
		}
		lines[i] = c.String()
	}
	h := w.Header()
	h["Set-Cookie"] = append(h["Set-Cookie"], lines...)
	return true
}
