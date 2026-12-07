package rally

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// Config configures an API and the top of its OpenAPI document.
type Config struct {
	// Title, Version and Description head the OpenAPI document.
	Title       string
	Version     string
	Description string

	// Servers lists the URLs the API is served at, for the document.
	Servers []string

	// HideDocs stops serving the document at /openapi.json and its reference
	// at /docs. API.OpenAPI still returns it.
	HideDocs bool

	// MaxBody limits request bodies, in bytes. Zero means 1 MiB.
	MaxBody int64
}

const (
	defaultMaxBody = 1 << 20
	openAPIPath    = "/openapi.json"
	docsPath       = "/docs"
)

// API is an http.Handler serving the routes registered on it and its groups,
// and documenting them.
type API struct {
	root *Group
}

type core struct {
	mux      *http.ServeMux
	config   Config
	doc      *document
	registry *registry

	operationIDs map[string]string
	templates    map[string]string
	methods      []string
}

var registration sync.Mutex

// New creates an API. Requests that match no route get an error in the
// API's format: a 405 with the Allow header when the path exists with other
// methods, a 404 otherwise.
func New(config Config) *API {
	if config.MaxBody == 0 {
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
	c := &core{mux: http.NewServeMux(), config: config, registry: reg, doc: doc, operationIDs: map[string]string{}, templates: map[string]string{}, methods: slices.Clone(probedMethods)}
	if !config.HideDocs {
		c.mux.HandleFunc("GET "+openAPIPath, c.serveSpec)
		c.mux.Handle("GET "+docsPath, docsHandler(config.Title, openAPIPath[1:]))
	}
	c.mux.Handle("/", c.notFoundHandler())
	return &API{root: &Group{core: c}}
}

// ServeHTTP serves a request.
func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) { a.root.core.mux.ServeHTTP(w, r) }

// Use adds middlewares to every route of the API, outermost first. It must be
// called before the first route.
func (a *API) Use(middlewares ...func(http.Handler) http.Handler) *API {
	a.root.Use(middlewares...)
	return a
}

// Errors declares errors that every route of the API can return, e.g. from a
// middleware. It must be called before the first route.
func (a *API) Errors(errs ...error) *API {
	a.root.Errors(errs...)
	return a
}

// Group returns a group of routes sharing middlewares and errors.
func (a *API) Group() *Group { return a.root.Group() }

// Route adds a route: see Group.Route.
func (a *API) Route[I, O any](method, path string, handler func(context.Context, I) (O, error)) *Route {
	return a.root.Route(method, path, handler)
}

// OpenAPI returns the OpenAPI document as JSON, e.g. to write it to a file
// and check it in CI.
func (a *API) OpenAPI() ([]byte, error) { return a.root.core.openAPI() }

func (c *core) openAPI() ([]byte, error) {
	registration.Lock()
	defer registration.Unlock()
	return json.Marshal(c.doc)
}

func (c *core) serveSpec(w http.ResponseWriter, r *http.Request) {
	b, err := c.openAPI()
	if err != nil {
		http.Error(w, "cannot render the OpenAPI document", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
}

func (c *core) notFoundHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		registration.Lock()
		methods := c.methods
		registration.Unlock()
		var allowed []string
		probe := *r
		for _, m := range methods {
			probe.Method = m
			if _, p := c.mux.Handler(&probe); p != "" && p != "/" {
				allowed = append(allowed, m)
			}
		}
		if len(allowed) == 0 {
			writeProblem(w, newProblem(http.StatusNotFound, "no operation matches this path"))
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
		writeProblem(w, newProblem(http.StatusMethodNotAllowed, "method not allowed, see the Allow header"))
	})
}

var probedMethods = []string{
	http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
	http.MethodPatch, http.MethodDelete, "QUERY",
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
