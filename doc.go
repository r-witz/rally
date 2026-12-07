// Package rally builds strict JSON HTTP APIs on net/http from typed Go
// handlers, and generates their OpenAPI 3.2.1 document from the same code.
//
// Each route is analyzed once, when it is added: misuse panics there with
// the fix in the message, and each type gets functions that bind its
// parameters, decode and validate its JSON body in a single pass, and encode
// its response. Requests that break the rules get an RFC 9457 problem listing
// every error. The document says exactly what is enforced.
//
//	type Name struct {
//		Name string `path:"name" maxLength:"30"`
//	}
//
//	type Greeting struct {
//		Message string `json:"message"`
//	}
//
//	func greet(ctx context.Context, in Name) (Greeting, error) {
//		return Greeting{"Hello, " + in.Name}, nil
//	}
//
//	func main() {
//		api := rally.New(rally.Config{Title: "Greetings", Version: "1.0.0"})
//		greetings := api.Group()
//		greetings.Route("GET", "/greetings/{name}", greet)
//		http.ListenAndServe(":8888", api)
//	}
//
// With Config.Docs, the document is served at /openapi.json (with a reference
// UI at /docs). It is always available as API.OpenAPI, e.g. to check it into
// the repository.
package rally
