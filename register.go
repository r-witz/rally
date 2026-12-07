package rally

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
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
func (g *Group) Group() *Group { return &Group{core: g.core, parent: g} }

// Use adds middlewares to every route of the group, outermost first. It must
// be called before the group's first route.
func (g *Group) Use(middlewares ...func(http.Handler) http.Handler) *Group {
	registration.Lock()
	defer registration.Unlock()
	g.configure("Use")
	checkMiddlewares("Use", middlewares)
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

func checkMiddlewares(where string, middlewares []func(http.Handler) http.Handler) {
	if slices.ContainsFunc(middlewares, func(m func(http.Handler) http.Handler) bool { return m == nil }) {
		panic(fmt.Errorf("rally: %s got a nil middleware", where))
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
// The input's fields tagged path, query, header or cookie are parameters,
// `path:"id"`; its fields tagged json are the properties of the JSON object
// in the request body. The output's fields tagged header are response
// headers, `header:"ETag"` (a []*http.Cookie field tagged
// `header:"Set-Cookie"` sets cookies); its fields tagged json are the
// properties of the JSON object in the response body. A field without one of
// these tags panics.
//
// The operation's ID in the document, which generated clients name their
// methods after, is made from the method and the path: getNotesById for
// GET /notes/{id}. The success status is 200, or 204 when the output has no
// body (except for HEAD): Route.Status changes it, e.g. to 201 for a route
// that creates.
//
// Everything is analyzed here, once: misconfigurations panic at startup, and
// requests only go through precompiled functions.
func (g *Group) Route[I, O any](method, path string, handler func(context.Context, I) (O, error)) *Route {
	if handler == nil {
		panic("rally: Route got a nil handler")
	}
	return g.core.register(g, method, path, reflect.TypeFor[I](), reflect.TypeFor[O](), func(p *plan) http.Handler {
		return &operationHandler[I, O]{plan: p, handler: handler}
	})
}

// Route is a registered route. Its methods add to it and return it, to chain
// them after Group.Route.
type Route struct {
	core                    *core
	route, method, path, id string
	plan                    *plan
	doc                     *opDoc
	success                 *response
	op                      http.Handler
	middlewares             []func(http.Handler) http.Handler
	entry                   *entry
	codes                   map[int][]string
}

type entry struct{ h http.Handler }

func (e *entry) ServeHTTP(w http.ResponseWriter, r *http.Request) { e.h.ServeHTTP(w, r) }

// Use adds middlewares to the route, inside those of its groups, outermost
// first.
func (r *Route) Use(middlewares ...func(http.Handler) http.Handler) *Route {
	registration.Lock()
	defer registration.Unlock()
	checkMiddlewares(r.route+": Use", middlewares)
	r.middlewares = append(r.middlewares, middlewares...)
	h := r.op
	for i := len(r.middlewares) - 1; i >= 0; i-- {
		h = r.middlewares[i](h)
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
	return r
}

// Status sets the success status, between 200 and 399.
func (r *Route) Status(code int) *Route {
	registration.Lock()
	defer registration.Unlock()
	r.setStatus(code)
	return r
}

// Deprecated marks the route as deprecated in the document.
func (r *Route) Deprecated() *Route {
	registration.Lock()
	defer registration.Unlock()
	r.doc.Deprecated = true
	return r
}

type headerWriter struct {
	key   string
	index []int
}

type plan struct {
	params []paramBinder

	bodyDec decFunc
	maxBody int64

	status      int
	errStatuses []int
	headers     []headerWriter
	setCookie   []int
	outEnc      encFunc
}

var methods = []string{
	http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
	http.MethodPatch, http.MethodDelete, "QUERY", http.MethodOptions,
}

func (c *core) register(g *Group, method, path string, in, out reflect.Type, newOp func(*plan) http.Handler) *Route {
	registration.Lock()
	defer registration.Unlock()
	if method == "" || path == "" {
		panic("rally: Route needs a method and a path")
	}
	route := method + " " + path
	switch {
	case !slices.Contains(methods, method):
		panic(fmt.Errorf("rally: %s: unsupported method %q: use GET, HEAD, POST, PUT, PATCH, DELETE, QUERY or OPTIONS", route, method))
	case !strings.HasPrefix(path, "/"):
		panic(fmt.Errorf("rally: %s: the path must start with /", route))
	case strings.HasSuffix(path, "/"):
		panic(fmt.Errorf("rally: %s matches every path below it: end it with {$} to match only this path", route))
	case in.Kind() != reflect.Struct || out.Kind() != reflect.Struct:
		panic(fmt.Errorf("rally: %s: the handler's input and output must be structs", route))
	}
	id := operationID(method, path)
	if prev, ok := c.operationIDs[id]; ok {
		panic(fmt.Errorf("rally: %s: its operation ID %q, made from the method and the path, is already the one of %s: rename one of the paths", route, id, prev))
	}

	p := &plan{maxBody: c.config.MaxBody}
	doc := &opDoc{OperationID: id, Responses: map[string]*response{}}
	r := &Route{core: c, route: route, method: method, path: path, id: id, plan: p, doc: doc, entry: &entry{}, codes: map[int][]string{}}
	var h http.Handler = r.entry
	var declared []*problem
	for x := g; x != nil; x = x.parent {
		x.routes = true
		for _, m := range slices.Backward(x.middlewares) {
			h = m(h)
		}
		declared = append(slices.Clip(x.errors), declared...)
	}

	c.registry.claims = map[reflect.Type]typeUse{}
	r.compileInput(in)
	r.compileOutput(out)
	status := http.StatusOK
	if p.outEnc == nil && method != http.MethodHead {
		status = http.StatusNoContent
	}
	r.setStatus(status)
	rallyErrors := []*problem{errParamsInvalid, errTooManyParams}
	if p.bodyDec != nil {
		rallyErrors = append(rallyErrors, errMalformedJSON, errBodyRequired, errBodyUnreadable, errBodyTooLarge, errUnsupportedMediaType, errBodyInvalid)
	}
	if p.outEnc != nil {
		rallyErrors = append(rallyErrors, errNotAcceptable)
	}
	r.addErrors(append(rallyErrors, errUnexpected))
	r.addErrors(declared)

	docPath := strings.ReplaceAll(strings.ReplaceAll(path, "...}", "}"), "{$}", "")
	template := docPath
	for _, name := range pathParams(docPath) {
		template = strings.Replace(template, "{"+name+"}", "{}", 1)
	}
	if other, ok := c.templates[template]; ok && other != docPath {
		panic(fmt.Errorf("rally: %s: OpenAPI cannot tell %s and %s apart, which differ only by parameter names: use the same names", route, docPath, other))
	}
	c.mux.Handle(route, h)
	c.templates[template] = docPath
	if c.doc.Paths[docPath] == nil {
		c.doc.Paths[docPath] = pathItem{}
	}
	c.doc.Paths[docPath][strings.ToLower(method)] = doc
	maps.Copy(c.registry.uses, c.registry.claims)
	c.operationIDs[id] = route
	r.op = newOp(p)
	r.entry.h = r.op
	return r
}

func (r *Route) addErrors(ps []*problem) {
	for _, p := range ps {
		if !slices.Contains(r.codes[p.Status], p.Code) {
			r.codes[p.Status] = append(r.codes[p.Status], p.Code)
		}
		if !slices.Contains(r.plan.errStatuses, p.Status) {
			r.plan.errStatuses = append(r.plan.errStatuses, p.Status)
		}
		r.doc.Responses[strconv.Itoa(p.Status)] = &response{
			Description: http.StatusText(p.Status) + ": " + strings.Join(r.codes[p.Status], ", "),
			Content:     map[string]*mediaType{"application/problem+json": {Schema: r.core.registry.structRef(problemType, "")}},
		}
	}
}

func (r *Route) setStatus(code int) {
	if code < 200 || code > 399 {
		panic(fmt.Errorf("rally: %s: the success status must be between 200 and 399", r.route))
	}
	if r.plan.outEnc != nil && bodiless(code) {
		panic(fmt.Errorf("rally: %s: a %d response has no body, but the output has fields", r.route, code))
	}
	delete(r.doc.Responses, strconv.Itoa(r.plan.status))
	resp := *r.success
	resp.Description = http.StatusText(code)
	r.doc.Responses[strconv.Itoa(code)] = &resp
	r.plan.status = code
}

func operationID(method, path string) string {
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

var cookiesType = reflect.TypeFor[[]*http.Cookie]()

func bodiless(status int) bool {
	return status == http.StatusNoContent || status == http.StatusResetContent || status == http.StatusNotModified
}

func (r *Route) compileInput(t reflect.Type) {
	reg, p := r.core.registry, r.plan
	reg.input = true
	defer func() { reg.input = false }()
	walkFields(t, func(f reflect.StructField, index []int) bool {
		if in, _ := paramLocation(f); in != 0 {
			b, d := newParamBinder(r, f, index)
			for _, other := range p.params {
				if other.in == b.in && (other.name == b.name || b.key != "" && other.key == b.key) {
					panic(fmt.Errorf("rally: %s parameter %q of %s is declared twice", inNames[b.in], b.name, r.route))
				}
			}
			p.params = append(p.params, b)
			r.doc.Parameters = append(r.doc.Parameters, d)
			return false
		}
		return embedded(f)
	})
	for _, name := range pathParams(r.path) {
		if !slices.ContainsFunc(p.params, func(b paramBinder) bool { return b.in == inPath && b.name == name }) {
			panic(fmt.Errorf("rally: %s: the input has no field tagged path:%q", r.route, name))
		}
	}
	fields := fieldsOf(t)
	if len(fields) == 0 {
		return
	}
	if r.method == http.MethodGet || r.method == http.MethodHead {
		panic(fmt.Errorf("rally: %s: %s.%s is tagged json, so it is in the request body, which %s requests do not have: tag it path, query, header or cookie",
			r.route, t, fields[0].goName, r.method))
	}
	reg.claimBody(t, r.route, "the body of "+r.route, false, false, true)
	p.bodyDec = compileDecoder(t, nil, nil, false)
	r.doc.RequestBody = &requestBody{Required: true, Content: jsonContent(reg.schema(t, r.id+"Request"))}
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

func (r *Route) compileOutput(t reflect.Type) {
	reg, p, resp := r.core.registry, r.plan, &response{}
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
			panic(fmt.Errorf("rally: response header %s of %s is declared twice", name, r.route))
		case key == "Set-Cookie":
			if f.Type != cookiesType {
				panic(fmt.Errorf("rally: response header %s of %s must be a []*http.Cookie", name, r.route))
			}
			p.setCookie = index
		case kindOf(f.Type) != kindString:
			panic(fmt.Errorf("rally: response header %s of %s must be a string: format its value in the handler", name, r.route))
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
	r.success = resp
	if len(fieldsOf(t)) == 0 {
		return
	}
	reg.claimBody(t, r.route, "the response of "+r.route, false, false, true)
	p.outEnc = compileEncoder(t)
	resp.Content = jsonContent(reg.schema(t, r.id+"Response"))
}

func jsonContent(s *schema) map[string]*mediaType {
	return map[string]*mediaType{"application/json": {Schema: s}}
}
