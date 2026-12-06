package rally

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Group is a set of routes sharing middlewares and declared errors. A route
// gets those of its group and of the groups around it, the API first.
type Group struct {
	core        *core
	parent      *Group
	middlewares []func(http.Handler) http.Handler
	errors      []*problem
	routes      bool
}

// Group returns a group inside this one.
func (g *Group) Group() *Group {
	registration.Lock()
	defer registration.Unlock()
	return &Group{core: g.core, parent: g}
}

// Use adds middlewares to every route of the group, outermost first. It must
// be called before the group's first route.
func (g *Group) Use(middlewares ...func(http.Handler) http.Handler) *Group {
	registration.Lock()
	defer registration.Unlock()
	g.configure("Use")
	if slices.ContainsFunc(middlewares, func(m func(http.Handler) http.Handler) bool { return m == nil }) {
		panic("rally: Use got a nil middleware")
	}
	g.middlewares = append(g.middlewares, middlewares...)
	return g
}

// Errors declares errors that every route of the group can return, e.g.
// from a middleware. It must be called before the group's first route.
func (g *Group) Errors(errs ...error) *Group {
	registration.Lock()
	defer registration.Unlock()
	g.configure("Errors")
	g.errors = append(g.errors, declare("Errors", errs)...)
	return g
}

func (g *Group) configure(method string) {
	if g.routes {
		panic(fmt.Errorf("rally: call %s before adding routes to the group", method))
	}
}

func declare(where string, errs []error) []*problem {
	ps := make([]*problem, len(errs))
	for i, err := range errs {
		if ps[i] = asProblem(err); ps[i] == nil {
			panic(fmt.Errorf("rally: %s: %v was not made by rally.Error", where, err))
		}
	}
	return ps
}

// Route adds a route: requests with this method and path go to the handler,
// which receives the decoded and validated input and returns the output, or
// an error made by Error and listed in Errors.
//
// The path is an http.ServeMux pattern path: "/notes/{id}" for a path
// parameter, "/files/{path...}" for the rest of the path, "/{$}" for the root
// alone.
//
// The input's fields tagged path, query, header, cookie or auth are
// parameters, `path:"id"`; its other fields are the properties of the JSON
// object in the request body. The output's fields tagged header are response
// headers, `header:"ETag"` (a []*http.Cookie field tagged
// `header:"Set-Cookie"` sets cookies); its other fields are the properties
// of the JSON object in the response body.
//
// The handler's name is the operation's ID in the document, which generated
// clients name their methods after: an anonymous function gets one made from
// the method and the path. The success status is 204 when the output has no
// body, 201 for POST, 200 otherwise: Route.Status changes it.
//
// Everything is analyzed here, once: misconfigurations panic at startup, and
// requests only go through precompiled functions.
func (g *Group) Route[I, O any](method, path string, handler func(context.Context, I) (O, error)) *Route {
	if handler == nil {
		panic("rally: Route got a nil handler")
	}
	name := runtime.FuncForPC(reflect.ValueOf(handler).Pointer()).Name()
	return g.core.register(g, method, path, name, reflect.TypeFor[I](), reflect.TypeFor[O](), func(p *plan) http.Handler {
		return &operationHandler[I, O]{plan: p, handler: handler}
	})
}

// Route is a registered route. Its methods add to it and return it, to chain
// them after Group.Route.
type Route struct {
	*opInfo
	core        *core
	plan        *plan
	doc         *opDoc
	op          http.Handler
	middlewares []func(http.Handler) http.Handler
	entry       *entry
	messages    map[int][]string
}

type opInfo struct {
	route, method, path, id string
	user                    reflect.Type
}

type entry struct{ h http.Handler }

func (e *entry) ServeHTTP(w http.ResponseWriter, r *http.Request) { e.h.ServeHTTP(w, r) }

// Use adds middlewares to the route, inside those of its groups, outermost
// first.
func (r *Route) Use(middlewares ...func(http.Handler) http.Handler) *Route {
	registration.Lock()
	defer registration.Unlock()
	if slices.ContainsFunc(middlewares, func(m func(http.Handler) http.Handler) bool { return m == nil }) {
		panic(fmt.Errorf("rally: %s: Use got a nil middleware", r.route))
	}
	r.middlewares = append(r.middlewares, middlewares...)
	h := r.op
	for i := len(r.middlewares) - 1; i >= 0; i-- {
		if h = r.middlewares[i](h); isAuthenticator(h) {
			panic(fmt.Errorf("rally: %s: put rally.Bearer on a group, api.Group().Use(rally.Bearer(check)), so that the route can read the user", r.route))
		}
	}
	r.entry.h = h
	return r
}

// Errors declares the errors the route's handler and middlewares return.
// A handler returning an error whose status is not declared, nor sent by
// rally itself, is a bug: the client gets a 500 and the error is logged.
func (r *Route) Errors(errs ...error) *Route {
	registration.Lock()
	defer registration.Unlock()
	r.addErrors(declare(r.route+": Errors", errs))
	return r
}

// Doc describes the route in the document.
func (r *Route) Doc(text string) *Route {
	registration.Lock()
	defer registration.Unlock()
	r.doc.Description = text
	r.core.spec = nil
	return r
}

// Status sets the success status, between 200 and 399.
func (r *Route) Status(code int) *Route {
	registration.Lock()
	defer registration.Unlock()
	r.plan.setStatus(r.route, r.doc, code)
	r.core.spec = nil
	return r
}

// Deprecated marks the route as deprecated in the document.
func (r *Route) Deprecated() *Route {
	registration.Lock()
	defer registration.Unlock()
	r.doc.Deprecated = true
	r.core.spec = nil
	return r
}

type headerWriter struct {
	key   string
	index []int
}

type plan struct {
	params []paramBinder

	hasBody bool
	bodyDec decFunc
	maxBody int64

	defaultStatus int
	success       *response
	errStatuses   []int
	headers       []headerWriter
	setCookie     []int
	hasOut        bool
	outEnc        encFunc
}

var docMethods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace", "query"}

func (c *core) register(g *Group, method, path, funcName string, in, out reflect.Type, newOp func(*plan) http.Handler) *Route {
	registration.Lock()
	defer registration.Unlock()
	if method == "" || path == "" {
		panic("rally: Route needs a method and a path")
	}
	method = strings.ToUpper(method)
	route := method + " " + path
	switch {
	case !isToken(method):
		panic(fmt.Errorf("rally: %s: the method is not a token (RFC 9110 §9.1)", route))
	case !strings.HasPrefix(path, "/"):
		panic(fmt.Errorf("rally: %s: the path must start with /", route))
	case strings.HasSuffix(path, "/"):
		panic(fmt.Errorf("rally: %s matches every path below it: end it with {$} to match only this path", route))
	case in.Kind() != reflect.Struct || out.Kind() != reflect.Struct:
		panic(fmt.Errorf("rally: %s: the handler's input and output must be structs", route))
	}
	id := operationID(funcName, method, path)
	if prev, ok := c.operationIDs[id]; ok {
		panic(fmt.Errorf("rally: %s: its handler's name %q is already the operation ID of %s: rename one of them", route, id, prev))
	}

	var middlewares []func(http.Handler) http.Handler
	var declared []*problem
	for x := g; x != nil; x = x.parent {
		x.routes = true
		middlewares = append(slices.Clip(x.middlewares), middlewares...)
		declared = append(slices.Clip(x.errors), declared...)
	}
	e := &entry{}
	var h http.Handler = e
	info := &opInfo{route: route, method: method, path: path, id: id}
	for i := len(middlewares) - 1; i >= 0; i-- {
		h = middlewares[i](h)
		if a, ok := h.(authenticator); ok && info.user == nil {
			info.user = a.userType()
		}
	}

	reg := c.registry
	reg.claims = map[reflect.Type]typeUse{}
	doc := &opDoc{OperationID: id, Summary: summary(id), Tags: tags(path), Responses: map[string]*response{}}
	if info.user != nil {
		doc.Security = []map[string][]string{{"bearer": {}}}
		c.doc.Components.SecuritySchemes = map[string]*securityScheme{"bearer": {Type: "http", Scheme: "bearer"}}
	}
	p := &plan{maxBody: c.config.MaxBody}
	p.compileInput(reg, info, doc, in)
	p.compileOutput(reg, info, doc, out)
	status := http.StatusOK
	switch {
	case !p.hasOut && method != http.MethodHead:
		status = http.StatusNoContent
	case method == http.MethodPost:
		status = http.StatusCreated
	}
	p.setStatus(route, doc, status)
	r := &Route{opInfo: info, core: c, plan: p, doc: doc, entry: e, messages: map[int][]string{}}
	rallyErrors := []int{http.StatusBadRequest}
	if p.hasOut {
		rallyErrors = append(rallyErrors, http.StatusNotAcceptable)
	}
	if p.hasBody {
		rallyErrors = append(rallyErrors, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity)
	}
	if info.user != nil {
		rallyErrors = append(rallyErrors, http.StatusUnauthorized)
	}
	for _, code := range append(rallyErrors, http.StatusInternalServerError) {
		r.documentError(code)
	}
	r.addErrors(declared)

	docPath := strings.ReplaceAll(strings.ReplaceAll(path, "...}", "}"), "{$}", "")
	template := pathTemplate(docPath)
	if other, ok := c.templates[template]; ok && other != docPath {
		panic(fmt.Errorf("rally: %s: OpenAPI cannot tell %s and %s apart, which differ only by parameter names: use the same names", route, docPath, other))
	}
	docMethod := strings.ToLower(method)
	if !slices.Contains(docMethods, docMethod) {
		docMethod = method
	}
	if other := c.doc.Paths[docPath][docMethod]; other != nil {
		panic(fmt.Errorf("rally: %s: OpenAPI documents it as %s %s, like operation %q", route, method, docPath, other.OperationID))
	}
	c.mux.Handle(route, h)
	c.templates[template] = docPath
	if c.doc.Paths[docPath] == nil {
		c.doc.Paths[docPath] = pathItem{}
	}
	c.doc.Paths[docPath][docMethod] = doc
	maps.Copy(reg.uses, reg.claims)
	c.operationIDs[id] = route
	c.spec = nil
	r.op = newOp(p)
	e.h = r.op
	return r
}

func (r *Route) addErrors(ps []*problem) {
	for _, p := range ps {
		r.messages[p.Status] = append(r.messages[p.Status], p.Detail)
		r.documentError(p.Status)
	}
	r.core.spec = nil
}

func (r *Route) documentError(code int) {
	if !slices.Contains(r.plan.errStatuses, code) {
		r.plan.errStatuses = append(r.plan.errStatuses, code)
	}
	desc := http.StatusText(code)
	if msgs := r.messages[code]; len(msgs) > 0 {
		desc += ": " + strings.Join(msgs, "; ")
	}
	r.doc.Responses[strconv.Itoa(code)] = &response{Description: desc, Content: map[string]*mediaType{
		"application/problem+json": {Schema: r.core.registry.problemSchema()},
	}}
}

func (p *plan) setStatus(route string, doc *opDoc, code int) {
	if code < 200 || code > 399 {
		panic(fmt.Errorf("rally: %s: the success status must be between 200 and 399", route))
	}
	if p.hasOut && bodiless(code) {
		panic(fmt.Errorf("rally: %s: a %d response has no body, but the output has fields", route, code))
	}
	delete(doc.Responses, strconv.Itoa(p.defaultStatus))
	resp := *p.success
	resp.Description = http.StatusText(code)
	doc.Responses[strconv.Itoa(code)] = &resp
	p.defaultStatus = code
}

func operationID(funcName, method, path string) string {
	name := funcName[strings.LastIndexByte(funcName, '/')+1:]
	name = strings.TrimSuffix(strings.TrimSuffix(name, "-fm"), "[...]")
	parts := strings.Split(name, ".")[1:]
	anonymous := slices.ContainsFunc(parts, func(s string) bool {
		return strings.Trim(strings.TrimPrefix(s, "func"), "0123456789") == ""
	})
	if !anonymous {
		return parts[len(parts)-1]
	}
	var b strings.Builder
	b.WriteString(strings.ToLower(method))
	for seg := range strings.SplitSeq(path, "/") {
		if strings.HasPrefix(seg, "{") {
			if seg = strings.TrimSuffix(strings.Trim(seg, "{}"), "..."); seg == "$" {
				continue
			}
			b.WriteString("By")
		}
		b.WriteString(pascal(seg))
	}
	return b.String()
}

func summary(id string) string {
	var words []string
	start := 0
	rs := []rune(id)
	for i := 1; i < len(rs); i++ {
		if unicode.IsUpper(rs[i]) && (!unicode.IsUpper(rs[i-1]) || i+1 < len(rs) && unicode.IsLower(rs[i+1])) {
			words = append(words, string(rs[start:i]))
			start = i
		}
	}
	words = append(words, string(rs[start:]))
	for i, w := range words {
		if strings.ToUpper(w) != w {
			words[i] = strings.ToLower(w)
		}
	}
	s := strings.Join(words, " ")
	return strings.ToUpper(s[:1]) + s[1:]
}

func tags(path string) []string {
	for seg := range strings.SplitSeq(path, "/") {
		switch {
		case seg == "" || seg[0] == 'v' && len(seg) > 1 && strings.Trim(seg[1:], "0123456789") == "":
		case strings.HasPrefix(seg, "{"):
			return nil
		default:
			return []string{seg}
		}
	}
	return nil
}

var cookiesType = reflect.TypeFor[[]*http.Cookie]()

func bodiless(status int) bool {
	return status == http.StatusNoContent || status == http.StatusResetContent || status == http.StatusNotModified
}

func pathTemplate(path string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(path, '{')
		j := strings.IndexByte(path, '}')
		if i < 0 || j < i {
			b.WriteString(path)
			return b.String()
		}
		b.WriteString(path[:i])
		b.WriteString("{}")
		path = path[j+1:]
	}
}

func (p *plan) compileInput(reg *registry, info *opInfo, doc *opDoc, t reflect.Type) {
	reg.input = true
	defer func() { reg.input = false }()
	walkFields(t, func(f reflect.StructField, index []int) bool {
		if in, _ := paramLocation(f); in != 0 {
			b, d := newParamBinder(reg, info, f, index)
			for _, other := range p.params {
				if other.in == b.in && (other.name == b.name || b.key != "" && other.key == b.key) {
					panic(fmt.Errorf("rally: %s parameter %q of %s is declared twice", inNames[b.in], b.name, info.route))
				}
			}
			p.params = append(p.params, b)
			if d != nil {
				doc.Parameters = append(doc.Parameters, d)
			}
			return false
		}
		return embedded(f)
	})
	for _, name := range pathParams(info.path) {
		found := false
		for _, b := range p.params {
			found = found || (b.in == inPath && b.name == name)
		}
		if !found {
			doc.Parameters = append(doc.Parameters, &param{Name: name, In: "path", Required: true, Schema: &schema{Type: "string"}})
		}
	}
	fields := fieldsOf(t)
	if len(fields) == 0 {
		return
	}
	if info.method == http.MethodGet || info.method == http.MethodHead {
		panic(fmt.Errorf("rally: %s: %s.%s has no parameter tag, so it is in the request body, which %s requests do not have: tag it path, query, header or cookie",
			info.route, t, fields[0].goName, info.method))
	}
	reg.claimBody(t, info.route, "the body of "+info.route, false, false, true)
	p.hasBody = true
	p.bodyDec = compileDecoder(t, nil, nil, false)
	doc.RequestBody = &requestBody{Required: true, Content: jsonContent(reg.valueSchema(t, info.id+"Request", false, nil, nil))}
}

func embedded(f reflect.StructField) bool {
	return f.Anonymous && f.Type.Kind() == reflect.Struct && f.Tag.Get("json") == ""
}

func walkFields(t reflect.Type, fn func(f reflect.StructField, index []int) bool) {
	var walk func(t reflect.Type, base []int)
	walk = func(t reflect.Type, base []int) {
		for i := range t.NumField() {
			f := t.Field(i)
			index := append(slices.Clip(base), i)
			if fn(f, index) {
				walk(f.Type, index)
			}
		}
	}
	walk(t, nil)
}

func pathParams(path string) []string {
	var names []string
	for {
		i := strings.IndexByte(path, '{')
		j := strings.IndexByte(path, '}')
		if i < 0 || j < i {
			return names
		}
		if name := strings.TrimSuffix(path[i+1:j], "..."); name != "$" {
			names = append(names, name)
		}
		path = path[j+1:]
	}
}

func (p *plan) compileOutput(reg *registry, info *opInfo, doc *opDoc, t reflect.Type) {
	resp := &response{}
	walkFields(t, func(f reflect.StructField, index []int) bool {
		where := t.String() + "." + f.Name
		name := f.Tag.Get("header")
		if name == "" {
			if in, _ := paramLocation(f); in != 0 {
				panic(fmt.Errorf("rally: the %s tag has no effect on %s, which is in a response", inNames[in], where))
			}
			return embedded(f)
		}
		checkTags(where, f.Tag, responseHeaderTags)
		key := checkHeaderName(name, where)
		switch {
		case slices.ContainsFunc(p.headers, func(h headerWriter) bool { return h.key == key }) || key == "Set-Cookie" && p.setCookie != nil:
			panic(fmt.Errorf("rally: response header %s of %s is declared twice", name, info.route))
		case key == "Set-Cookie":
			if f.Type != cookiesType {
				panic(fmt.Errorf("rally: response header %s of %s must be a []*http.Cookie", name, info.route))
			}
			p.setCookie = index
		case kindOf(f.Type) != kindString:
			panic(fmt.Errorf("rally: response header %s of %s must be a string: format its value in the handler", name, info.route))
		default:
			p.headers = append(p.headers, headerWriter{key: key, index: index})
		}
		if resp.Headers == nil {
			resp.Headers = map[string]*header{}
		}
		s := &schema{Type: "string"}
		if example, ok := f.Tag.Lookup("example"); ok {
			s.Examples = []any{example}
		}
		resp.Headers[name] = &header{Description: f.Tag.Get("description"), Schema: s}
		return false
	})
	p.success = resp
	if len(fieldsOf(t)) == 0 {
		return
	}
	reg.claimBody(t, info.route, "the response of "+info.route, false, false, true)
	p.hasOut = true
	p.outEnc = compileEncoder(t)
	resp.Content = jsonContent(reg.valueSchema(t, info.id+"Response", false, nil, nil))
}

func jsonContent(s *schema) map[string]*mediaType {
	return map[string]*mediaType{"application/json": {Schema: s}}
}
