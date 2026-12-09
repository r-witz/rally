package rally

import (
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"net/http"
	"path"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// Config configures an API and the top of its OpenAPI document.
type Config struct {
	// Title, Version and Description head the OpenAPI document. Title and
	// Version are required.
	Title       string
	Version     string
	Description string

	// Servers lists the URLs the API is served at, for the document.
	Servers []string

	// Docs serves the document at /openapi.json and its reference at /docs.
	// API.OpenAPI returns it either way.
	Docs bool

	// MaxBody limits request bodies, in bytes. Zero means 1 MiB.
	MaxBody int64
}

const (
	defaultMaxBody = 1 << 20
	openAPIPath    = "/openapi.json"
	docsPath       = "/docs"
)

// API is an http.Handler serving the routes of its groups, and documenting
// them.
type API struct {
	core *core
}

type core struct {
	mux      *http.ServeMux
	config   Config
	doc      *document
	registry *registry

	operationIDs map[string]string
	templates    map[string]string
	tails        map[string]bool
	redirects    bool

	served atomic.Bool
	spec   []byte
}

var registration sync.Mutex

// New creates an API. It panics when config has no Title or Version, or a
// negative MaxBody. Requests that match no route get an error in the API's
// format: a 405 with the Allow header when the path exists with other
// methods, a 404 otherwise.
func New(config Config) *API {
	switch {
	case config.Title == "" || config.Version == "":
		panic("rally: Config needs a Title and a Version, which head the OpenAPI document")
	case config.MaxBody < 0:
		panic("rally: Config.MaxBody must be positive, or zero for 1 MiB")
	case config.MaxBody == 0:
		config.MaxBody = defaultMaxBody
	}
	reg := newRegistry()
	doc := &document{
		OpenAPI: "3.2.1", Info: info{Title: config.Title, Description: config.Description, Version: config.Version},
		Paths: map[string]pathItem{}, Components: components{Schemas: reg.schemas},
	}
	for _, url := range config.Servers {
		doc.Servers = append(doc.Servers, server{URL: url})
	}
	c := &core{mux: http.NewServeMux(), config: config, registry: reg, doc: doc, operationIDs: map[string]string{}, templates: map[string]string{}, tails: map[string]bool{}}
	if config.Docs {
		c.mux.HandleFunc("GET "+openAPIPath, c.serveSpec)
		c.mux.Handle("GET "+docsPath, docsHandler(config.Title, openAPIPath[1:]))
	}
	c.mux.HandleFunc("/", c.notFound)
	return &API{core: c}
}

// ServeHTTP serves a request. The first request freezes the API: adding
// routes, or calling Status, Errors, Doc or Deprecated, then panics.
func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c := a.core
	if !c.served.Load() {
		c.freeze()
	}
	if mayBeUnclean(r.URL.Path) {
		if p := r.URL.EscapedPath(); cleanPath(p) != p {
			writeProblem(w, errNoRoute)
			return
		}
	}
	if r.URL.Path == "" && r.Method != http.MethodConnect {
		u := *r.URL
		u.Path = "/"
		r = r.WithContext(r.Context())
		r.URL = &u
	}
	if c.redirects && !strings.HasSuffix(r.URL.Path, "/") {
		if h, _ := c.mux.Handler(r); reflect.TypeOf(h) == redirectType {
			writeProblem(w, errNoRoute)
			return
		}
	}
	c.mux.ServeHTTP(w, r)
}

var redirectType = reflect.TypeOf(http.RedirectHandler("/", http.StatusTemporaryRedirect))

func (c *core) freeze() {
	registration.Lock()
	defer registration.Unlock()
	if !c.served.Load() {
		for pattern := range c.tails {
			if slices.Contains(slices.Collect(maps.Values(c.operationIDs)), pattern) {
				continue
			}
			c.tails[pattern] = c.handleTail(pattern)
			c.redirects = c.redirects || !c.tails[pattern]
		}
		c.spec = c.marshalDoc()
		c.served.Store(true)
	}
}

func (c *core) handleTail(pattern string) (handled bool) {
	defer func() { _ = recover() }()
	c.mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) { writeProblem(w, errNoRoute) })
	return true
}

func (c *core) checkNotServed(what string) {
	if c.served.Load() {
		panic(fmt.Errorf("rally: %s: the API has already served a request: add routes and call Status, Errors, Doc and Deprecated before serving", what))
	}
}

func mayBeUnclean(p string) bool {
	for i := 1; i < len(p); i++ {
		if p[i-1] == '/' && (p[i] == '/' || p[i] == '.') {
			return true
		}
	}
	return false
}

func cleanPath(p string) string {
	np := path.Clean(p)
	if strings.HasSuffix(p, "/") && np != "/" {
		np += "/"
	}
	return np
}

// Group returns a group, on which routes are added. The routes of a group
// share its errors.
func (a *API) Group() *Group { return &Group{core: a.core} }

// OpenAPI returns the OpenAPI document as JSON, e.g. to write it to a file
// and check it in CI. Registration checks every value the document holds:
// OpenAPI panics only on a bug in rally, or on types nested thousands of
// levels deep, past what encoding/json writes.
func (a *API) OpenAPI() []byte { return slices.Clone(a.core.openAPI()) }

func (c *core) openAPI() []byte {
	if c.served.Load() {
		return c.spec
	}
	registration.Lock()
	defer registration.Unlock()
	return c.marshalDoc()
}

func (c *core) marshalDoc() []byte {
	b, err := json.Marshal(c.doc)
	if err != nil {
		panic(err)
	}
	return b
}

func (c *core) serveSpec(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(c.openAPI())
}

func (c *core) notFound(w http.ResponseWriter, r *http.Request) {
	var allowed []string
	probe := *r
	for _, m := range methods {
		probe.Method = m
		if _, p := c.mux.Handler(&probe); p != "" && !strings.HasPrefix(p, "/") && !c.tails[p] {
			allowed = append(allowed, m)
		}
	}
	if len(allowed) == 0 {
		writeProblem(w, errNoRoute)
		return
	}
	if !slices.Contains(allowed, http.MethodOptions) {
		allowed = append(allowed, http.MethodOptions)
	}
	w.Header().Set("Allow", strings.Join(allowed, ", "))
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeProblem(w, newProblem(http.StatusMethodNotAllowed, "methodNotAllowed"))
}

const scalarScript = "https://cdn.jsdelivr.net/npm/@scalar/api-reference@1.75.1/dist/browser/standalone.js"

const scalarConfig = `{"showDeveloperTools":"never","agent":{"disabled":true},"mcp":{"disabled":true}}`

func docsHandler(title, specPath string) http.Handler {
	body := []byte(`<!doctype html>
<html lang="en">
  <head>
    <meta charset="utf-8">
    <meta name="referrer" content="no-referrer">
    <meta name="viewport" content="width=device-width, initial-scale=1">
    <title>` + html.EscapeString(title) + `</title>
  </head>
  <body>
    <script id="api-reference" data-url="` + html.EscapeString(specPath) + `" data-configuration="` + html.EscapeString(scalarConfig) + `"></script>
    <script src="` + scalarScript + `" crossorigin integrity="sha384-G+2Q2i9l3PPfmYkk0b4BAIUrs7xb/DNaTL1wCYYab4c9dIKlCyiqzC0Qx3eq9Wf6"></script>
  </body>
</html>`)
	const csp = "default-src 'none'; base-uri 'none'; connect-src 'self'; form-action 'none'; frame-ancestors 'none'; " +
		"sandbox allow-same-origin allow-scripts allow-popups allow-popups-to-escape-sandbox allow-downloads; " +
		"script-src " + scalarScript + "; style-src 'unsafe-inline'; font-src https://fonts.scalar.com"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", csp)
		_, _ = w.Write(body)
	})
}
