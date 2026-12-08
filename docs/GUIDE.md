# Guide

Everything rally does, feature by feature. The [README](../README.md) has the overview and a first example; the API reference and runnable examples are on [pkg.go.dev](https://pkg.go.dev/github.com/r-witz/rally).

- [Routes](#routes) · [Inputs](#inputs) · [Outputs](#outputs) · [One type per direction](#one-type-per-direction)
- [Validation tags](#validation-tags) · [Documentation tags](#documentation-tags)
- [What is rejected](#what-is-rejected) · [Errors](#errors)
- [The OpenAPI document](#the-openapi-document)
- [Middlewares and groups](#middlewares-and-groups) · [Recipes](#recipes) · [What rally does not support](#what-rally-does-not-support)

## Routes

An API is an `http.Handler`. Routes are added on a group, whose routes share its middlewares and errors (see [Middlewares and groups](#middlewares-and-groups)). `Route` adds a route: a method, a path and a handler.

```go
var ErrNoteNotFound = rally.Error(404, "noteNotFound")

type NoteID struct {
	ID int `path:"id" minimum:"1"`
}

func getNote(ctx context.Context, in NoteID) (Note, error) {
	n, ok := notes[in.ID]
	if !ok {
		return Note{}, ErrNoteNotFound
	}
	return n, nil
}

func main() {
	api := rally.New(rally.Config{Title: "Notes", Version: "1.0.0"})
	notes := api.Group()
	notes.Route("GET", "/notes/{id}", getNote).Errors(ErrNoteNotFound)
	http.ListenAndServe(":8888", api)
}
```

A handler is `func(context.Context, I) (O, error)`, where `I` and `O` are structs, named or anonymous. The **input** declares the parameters and the body the handler reads (see [Inputs](#inputs)), the **output** the headers and the body it writes (see [Outputs](#outputs)). A handler that reads or writes nothing uses `struct{}`.

- **The method** is `"GET"`, `"HEAD"`, `"POST"`, `"PUT"`, `"PATCH"`, `"DELETE"`, `"QUERY"` or `"OPTIONS"`. Any other method panics, lower-case ones included.
- **The path** is an `http.ServeMux` pattern: `/notes/{id}`, `/files/{path...}`, `/{$}`.
- **The operation ID** in the document is made from the method and the path: `getNotesById` for `GET /notes/{id}`, `postNotes` for `POST /notes`. Generated clients name their methods after it. It is unique, since two routes never share a method and a path, and stable as long as the route does not change. Paths that differ only by punctuation, such as `/user-groups` and `/user_groups`, would get the same ID and panic.
- **The success status** is 200, or 204 when the output has no body (except for `HEAD`). A route that creates sets 201 with `.Status(http.StatusCreated)`.

`Route` returns the route, whose methods can be chained:

| Method | Effect |
|---|---|
| `.Errors(errs...)` | Declares the errors the handler and the route's middlewares return (see [Errors](#errors)). |
| `.Use(mws...)` | Adds middlewares to this route only (see [Middlewares and groups](#middlewares-and-groups)). |
| `.Status(code)` | Sets the success status, from 200 to 399. |
| `.Doc(text)` | Describes the route in the document. |
| `.Deprecated()` | Marks the route as deprecated in the document. |

## Inputs

### Parameters

```go
type ListNotesInput struct {
	Owner string     `path:"owner"`                                    // a path parameter
	Tags  []string   `query:"tag" maxItems:"10" default:""`            // a list: ?tag=a&tag=b, empty when absent
	Limit int        `query:"limit" default:"20" maximum:"100"`        // 20 when absent
	Since *time.Time `query:"since"`                                   // RFC 3339, nil when absent
	Trace string     `header:"X-Trace-Id"`                             // a header, required
	Theme string     `cookie:"theme" enum:"light,dark" default:"light"` // a cookie
}
```

- **A parameter** is a string, a boolean, a number, a `time.Time` or an `encoding.TextUnmarshaler` type, such as `uuid.UUID` from the standard `uuid` package or `netip.Addr`. A pointer to one of those is nil when the parameter is absent.
- **Query parameters** can also be slices, sent as repeated keys.
- **A parameter is required** unless it has a `default` or is a pointer. A list too: `default:""` makes it empty when absent.
- **Path parameters** are always required, and each `{name}` of the path needs a field tagged `path:"name"`.
- **Cookies** are read from the `Cookie` header exactly as sent, without percent-decoding. Cookies that are not parameters are ignored.
- **Embedded structs** are searched for parameters too, e.g. a shared `Pagination`.

### Body

The fields of the input tagged `json` are the properties of the JSON object in the request body:

```go
type NoteInput struct {
	// required
	Title string `json:"title" minLength:"1" maxLength:"100"`
	// optional
	Tags []string `json:"tags,omitempty" maxItems:"5" uniqueItems:"true"`
	// optional, "normal" when absent
	Priority string `json:"priority,omitempty" enum:"low,normal,high" default:"normal"`
}

type UpdateNoteInput struct {
	ID int `path:"id"` // a parameter
	NoteInput         // the body: title, tags, priority
}
```

- **A route with body fields requires a body**: an absent body gets a 400, and `null` or anything else than an object a 422.
- **A field of the body is required** unless it has `omitempty`, `omitzero` or a `default`.
- **Every field has a tag** that says where it comes from: `json`, `path`, `query`, `header` or `cookie`. A field without one panics, nested types included. Unexported fields, `_` and fields tagged `json:"-"` are skipped, and take no other tag.
- **`GET` and `HEAD` routes** have no body: a field tagged `json` panics.
- **Parameter tags** only work at the top of the input, or in a struct it embeds. In a nested type, they panic.

`PATCH` bodies use pointer fields with `omitempty`: an absent property leaves its field nil.

```go
type NotePatch struct {
	Title    *string `json:"title,omitempty" minLength:"1" maxLength:"100"`
	Priority *string `json:"priority,omitempty" enum:"low,normal,high"`
}
```

`{"title": "Milk"}` sets `Title` and leaves `Priority` nil.

## Outputs

The fields of the output tagged `header` are response headers, and those tagged `json` the properties of the JSON object in the response body. A field with neither tag panics:

```go
type CreatedNote struct {
	Location string         `header:"Location"`   // a response header, omitted when empty
	Cookies  []*http.Cookie `header:"Set-Cookie"` // one Set-Cookie line per cookie
	Note                                         // the body: id, title, tags, priority
}
```

- **No body** is sent with 204, 205 and 304, nor when the output has no body fields.
- **These mistakes** are logged and answered with a 500: an invalid `Set-Cookie` cookie; a response field with an `enum` whose value is outside the list; a handler or middleware error whose status and code the route does not declare (see [Errors](#errors)).

`enum` is the only rule checked on responses, so that generated clients can rely on the list (TypeScript unions, Dart enums). Any other rule, or a `default`, written in a response type panics at registration.

## One type per direction

A struct type, nested ones included, is used in request bodies or in response bodies, never both. A client can only send what the request type declares (no `id` or `role` sneaks in), and a response only contains what the response type declares (no `password` leaks).

To share fields, embed a struct in both:

```go
type NoteInput struct {
	Title string `json:"title" minLength:"1" maxLength:"100"`
}

type Note struct {
	ID int `json:"id"`
	NoteInput
	CreatedAt time.Time `json:"created_at"`
}
```

Rules that reach a response this way, here `minLength` and `maxLength`, are left out of the response schema, except `enum`.

A field of struct type cannot be shared this way: give it a type per direction too (`Author`, `AuthorInput`).

## Validation tags

| Tag | On | Notes |
|---|---|---|
| `json` | body fields | Name, `omitempty`, `omitzero`. Which fields are required: see [Body](#body). |
| `default` | body fields, query, header and cookie parameters | Applies when the value is absent, so the value is optional. Lists are comma-separated: `default:"a,b"`, and `default:""` is an empty list. |
| `enum:"a,b"` | strings, numbers, text types such as `netip.Addr` | Also checked on responses (see [Outputs](#outputs)). |
| `minimum`, `maximum`, `exclusiveMinimum`, `exclusiveMaximum` | numbers | Compared exactly, without float rounding. An integer must also fit its Go type. |
| `multipleOf` | numbers | The tag value is greater than 0. The check is exact: `0.3` is a multiple of `0.1`. On an integer, a value that leaves only 0, such as `multipleOf:"200"` on an `int8`, panics. |
| `minLength`, `maxLength` | strings | Counted in Unicode code points. |
| `pattern` | strings | ECMAScript regular expression, not anchored unless it says `^` and `$`. Write backslashes twice: `pattern:"^\\d{4}$"`. |
| `minItems`, `maxItems`, `uniqueItems:"true"` | lists | `maxItems` is mandatory in request bodies (see below). |
| `minProperties`, `maxProperties` | maps | `maxProperties` is mandatory in request bodies (see below). |

- **Every list in a request body needs `maxItems`, and every map `maxProperties`**: they bound the memory a request can take.
- On a list, the scalar tags (such as `enum`, `pattern` or `minLength`) apply to its items.
- `uuid.UUID` and `time.Time` are checked by their type and take no string tag.
- Patterns are compiled at registration and matched in time proportional to the string. Not supported: lookaround, backreferences, named groups, Unicode properties other than a category or a script, repetition counts over 1000, and Go-only syntax such as `(?i)`.
- Anything else, such as rules across fields, belongs in the handler: return an error made by `rally.Error(422, "endBeforeStart")` (see [Errors](#errors)).

## Documentation tags

Both tags go on body fields, parameters and response headers.

- **`description`** is shown in the reference and in the comments of generated clients.
- **`example`** is one value, written like a `default` (lists comma-separated). It becomes the JSON Schema `examples` of the value, and is **checked against the field's rules at registration**, so an example can never be wrong.

```go
type NoteInput struct {
	Title string `json:"title" maxLength:"100" description:"Shown in lists." example:"Groceries"`
}
```

## What is rejected

### At registration

Each of these is a panic that says how to fix it, for example:

```text
rally: main.NoteInput.Tags is a list in a request body without maxItems: bound it (wrap a list of lists or a map of lists in a struct)
```

- **Tags.** Misspelled tags (`minLenght`, `qeury`), tags rally does not support, such as `format`, `nullable`, `readOnly`, `required`, `validate`, `binding` (Gin) or `db`, and tags placed where they have no effect.
- **Rules.** Rules that no value can pass (`minimum:"10" maximum:"1"`, `minimum:"200"` on an `int8`, an enum value that breaks `maxLength`), and defaults or examples that break their rules.
- **Bodies.** A list in a request body without `maxItems`, a map without `maxProperties`, a type used in both directions, body fields on a `GET` or `HEAD` route, parameter tags in a nested type.
- **Fields.** Fields without a `json`, `path`, `query`, `header` or `cookie` tag; unexported fields with a parameter or header tag.
- **Headers and cookies.** Invalid header and cookie names; the `Host` and `Cookie` headers (use `cookie:"name"`); a `Set-Cookie` header that is not a `[]*http.Cookie`.
- **Types.** Unsupported types, such as interfaces, `[]byte`, arrays, maps with non-string keys, or a type with a custom `MarshalJSON`.
- **Configuration.** A `Config` without `Title` or `Version`, a negative `MaxBody`.
- **Routes.** A path parameter without its field, a method outside that list (`get`, `PURGE`), a path ending with `/`, two paths that differ only by parameter names, two routes with the same operation ID, a status out of range, an error code that is not camelCase, an error not made by `rally.Error`, `Use` or `Errors` on a group that already has routes.

### At request time

Each of these is answered with a [problem](#errors) that lists every error (up to 100):

| Status | When |
|---|---|
| `400` | A query parameter is unknown. A parameter is repeated (unless it is a list), malformed, or breaks its type or rules. A header is sent twice. |
| `400` | The JSON is malformed, or the body is missing. |
| `406` | `Accept` excludes `application/json` on a route that answers with a body. |
| `413` | The body is larger than `Config.MaxBody` (1 MiB by default). |
| `415` | A body has no `Content-Type`, or one that is neither `application/json` nor `+json`. |
| `422` | The body breaks its schema. When a parameter is invalid too, the status is `400` and the errors of both are listed. |

### How values are read

rally reads values strictly:

- **JSON.** Unknown and duplicate properties are rejected, and names are case-sensitive. `null` is only accepted by a pointer without `omitempty`/`omitzero`.
- **Timestamps** are RFC 3339.
- **Query strings.** `+` is a space, and `;` is data: `?a=1;b=2` is `a` = `1;b=2`.

The [specification profile](PROFILE.md) has the full rules for JSON, numbers, timestamps, parameters and HTTP, row by row, each with the test that checks it.

## Errors

Every error is an [RFC 9457](https://www.rfc-editor.org/rfc/rfc9457) problem (`application/problem+json`):

```json
{
  "title": "Unprocessable Entity",
  "status": 422,
  "code": "validationFailed",
  "errors": [
    {"code": "minLength", "expected": 3, "in": "body", "pointer": "/items/1/name"},
    {"code": "required", "in": "body", "pointer": "/email"}
  ]
}
```

`title` is the name of the status, and `code` a constant that clients can switch on. Validation failures add `errors`, where each item says what failed and where:

- **`code`** is the JSON Schema keyword that failed, or `additionalProperties` (unknown property or query parameter), `duplicate`, `format` (a value its type rejects) or `syntax`.
- **`expected`** is the value of that keyword, as the OpenAPI document shows it: `3` for `minLength`, `["low", "high"]` for `enum`, `"integer"` for `type`, `"uuid"` for `format`. It is absent when there is no value to show, as with `required` or `uniqueItems`. With `code` and `expected`, a client can write its own message in the user's language, such as "at least 3 characters".
- **In the body**, `pointer` locates the problem with a JSON Pointer.
- **In a parameter**, `in` and `parameter` name it:
  ```json
  {"code": "maximum", "expected": 100, "in": "query", "parameter": "limit"}
  ```

Rejected values are never echoed.

Where errors come from:

- **Handlers** return an error made by `rally.Error(status, code)`, declared once and listed in the route's `Errors`:
  ```go
  var ErrNoteNotFound = rally.Error(404, "noteNotFound")

  notes.Route("GET", "/notes/{id}", getNote).Errors(ErrNoteNotFound)
  ```
  The code is a camelCase constant: a string built at run time, such as `"db: " + err.Error()`, does not compile, so no internal text reaches clients. Wrapping the error with `%w` keeps it for `errors.Is` and your logs, and the client still gets `"code": "noteNotFound"`. Any other error, or one whose status and code the route does not declare, is logged with `slog` and answered with a generic 500: the document lists every status a client can get.
- **Middlewares** call `api.WriteError(w, r, err)` instead of `next`, before anything is written. It checks the error against the declarations of the request's route, as for a handler: declare their errors with `Errors` on the group or the route. A middleware wrapping the API (`mw(api)`) is checked the same way; for a path with no route, or a handler of your own mux, the error is sent as is.
- **Panics** in handlers are logged with their stack and answered with a 500. Rally does not recover panics in middlewares: put a recovering middleware around the API if you need one.
- **Unknown routes** get a 404, or a 405 with `Allow`; `OPTIONS` on an existing path gets a 204 with `Allow`.

The codes rally sends itself:

| Status | Code | When |
|---|---|---|
| 400 | `validationFailed` | A parameter is invalid (see `errors`). |
| 400 | `tooManyQueryParameters` | The query has more than 10,000 parameters. |
| 400 | `malformedJson` | The body is not valid JSON. |
| 400 | `bodyRequired` | The body is empty. |
| 400 | `bodyUnreadable` | The body could not be read. |
| 404 | `notFound` | No route has this path. |
| 405 | `methodNotAllowed` | The path exists, but not with this method. |
| 406 | `notAcceptable` | `Accept` excludes `application/json`. |
| 413 | `bodyTooLarge` | The body is larger than `MaxBody`. |
| 415 | `unsupportedMediaType` | `Content-Type` is missing or not JSON. |
| 422 | `validationFailed` | The body is invalid (see `errors`). |
| 500 | `internalError` | An undeclared error or a panic. |

## The OpenAPI document

With `Config.Docs`, rally serves the document at `/openapi.json`, and a [Scalar](https://github.com/scalar/scalar) reference page at `/docs`; without it, neither is served. The page loads Scalar from jsDelivr (pinned version, subresource integrity), so the browser needs internet access. `api.OpenAPI()` returns the document, e.g. to commit it and diff it in CI.

- **Version.** OpenAPI 3.2.1 (JSON Schema 2020-12), checked against the official schema. Every method is documented, `QUERY` included. Some tools do not read OpenAPI 3.2 yet: see the tests below.
- **Configuration.** `Config` gives the title and the version, both required, and optionally a description and servers.
- **Names.** Named structs become components (`Page[User]` becomes `PageUser`); anonymous bodies are named after their operation (`PostNotesRequest`).
- **Schemas.** Request schemas show `required`, rules and defaults as the decoder applies them. Response schemas mark as `required` what is always written. A pointer without `omitempty` is nullable; nil slices and maps are sent as `[]` and `{}`.
- **Statuses.** Every status a client can get is documented: 400 and 500 on every route; 406 on routes with a response body; 413, 415 and 422 on routes with a request body; the success status and the declared errors, each described by its codes.

Tool tests:

- **On OpenAPI 3.1**, which rally produced until 2026-12-02. On 2026-11-24, from a rally document, openapi-typescript 7.13 generated strict-mode TypeScript, with descriptions and examples as JSDoc and response enums as unions (`"dog" | "cat" | "bird"`, `"happy" | "sleepy" | null`); openapi-generator 7.27 (`dart-dio`) generated Dart that compiles, with response enums as enum classes (`PetKindEnum`, `PetMoodEnum?`).
- **On OpenAPI 3.2.** On 2026-11-23, openapi-generator, swagger-parser and openapi-python-client refused any OpenAPI 3.2 document ([profile](PROFILE.md), row 10.1).

## Middlewares and groups

Middlewares are plain `func(http.Handler) http.Handler`, so existing ones (logging, tracing, compression) apply as they are. They go on a group or on a route:

```go
v1 := api.Group().Use(logging)                          // the group's routes
admin := v1.Group().Use(readOnly).Errors(ErrReadOnly)   // a group inside it
admin.Route("DELETE", "/admin/stats", resetStats).Use(rateLimit) // this route
```

- **Order.** A request goes through the middlewares of the groups around the route, outermost first, then the route's, then the handler.
- **Groups** share middlewares and declared errors, and can be nested. They do not change paths or the document.
- **`Use` and `Errors`** on a group come before its first route, so that every route gets them.
- **Middlewares wrap routes only**: the 404, 405 and `OPTIONS` answers and the document are not wrapped. For a middleware that sees every request, wrap the API itself: `http.ListenAndServe(addr, logging(api))`.

A middleware passes values to handlers through the request context (`r.WithContext`), and reports errors in the API's format with `api.WriteError`.

## Recipes

### CORS

Wrap the whole API: `http.ListenAndServe(addr, cors(api))`. A group's `Use` is not enough: rally answers `OPTIONS` itself, outside the routes' middlewares.

### Timeouts

rally limits body sizes but sets no deadlines: configure `ReadHeaderTimeout`, `ReadTimeout` and `WriteTimeout` on the `http.Server`.

### Routes outside the API

rally handles JSON only. Serve other routes next to the API on a mux of your own; they are not in the document:

```go
mux := http.NewServeMux()
mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNoContent)
})
mux.Handle("/", api)
```

Their handlers can call `api.WriteError` to keep their errors in the same format; outside a route, it does not check them.

### Several APIs or a mount prefix

Mount each API under its prefix, and put the prefix in `Config.Servers` so that the document's paths resolve:

```go
admin := rally.New(rally.Config{Title: "Admin API", Version: "1.0.0", Servers: []string{"/admin"}, Docs: true})

mux := http.NewServeMux()
mux.Handle("/admin/", http.StripPrefix("/admin", admin)) // the document is at /admin/openapi.json, the reference at /admin/docs
```

A middleware that calls `api.WriteError` goes inside the prefix, `http.StripPrefix("/admin", mw(admin))`: outside it, the path has no route, so its errors are sent without the check.

### Query strings in middlewares

Go's `r.URL.Query()` drops the pairs that contain a `;`, which rally reads as data (see [How values are read](#how-values-are-read)): a middleware reading the query that way can see less than the handler.

## What rally does not support

rally serves JSON APIs, and it checks and documents every value a handler reads or writes. What falls outside is listed here.

### Done another way

- **Files.** The storage should carry the bytes, not the API. A route returns a signed upload or download URL from your storage, or redirects to it with a `302` and a `Location` header: the [Valet Key pattern](https://learn.microsoft.com/azure/architecture/patterns/valet-key). For the redirect, return the URL in a header and set the status with `Status`:
  ```go
  type Redirect struct {
  	Location string `header:"Location"` // the signed URL
  }

  notes.Route("GET", "/attachments/{id}", getAttachment).Status(http.StatusFound)
  ```
- **Free-form JSON: `any`, `map[string]any`, `json.RawMessage`.** rally cannot check or document a value whose shape it cannot see. Use a struct, or a bounded map such as ``map[string]string `maxProperties:"20"` ``.
- **Custom `MarshalJSON`.** rally cannot see what it writes either. Use `MarshalText` for values written as strings, such as an amount `"12.50"`.
- **Nested objects in the query string.** OpenAPI does not define how to write them. Use flat parameters.
- **`format`.** JSON Schema validators do not check it by default, so clients would read a rule that nobody enforces. Use a type that carries its format (`time.Time`, `uuid.UUID`), or a `pattern`.
- **`nullable`.** It was removed from OpenAPI in 3.1. Use a pointer without `omitempty`.
- **`const`.** Use an `enum` with one value.
- **`readOnly`, `writeOnly`.** They only document, while a separate type is enforced. Use [one type per direction](#one-type-per-direction).
- **Authentication, CORS, rate limiting, compression, logging.** `net/http` middlewares already do this: see [Middlewares and groups](#middlewares-and-groups), and the [CORS](#cors) recipe.

### Left out

- **Forms, XML, CSV and other non-JSON bodies.** rally reads and writes JSON only: one format to check and document.
- **`[]byte`, arrays, maps with non-string keys, interfaces other than `any`.** The first three have no exact JSON form, and rally cannot see what an interface holds.
- **`*http.Request` in handlers.** Everything a handler reads is declared and checked.
- **Other HTTP methods.** `TRACE` echoes the request and `CONNECT` opens a tunnel: neither answers with JSON. WebDAV methods (`PROPFIND`, `MKCOL`...) carry XML, and `PURGE` or `BAN` are not standard.
- **Optional request bodies.** A route with body fields requires a body. Make the fields optional instead (`omitempty`), or add a second route.
- **Undocumented routes.** Every route of an API is in its document. Serve other routes next to the API: see [Routes outside the API](#routes-outside-the-api).
- **Error formats other than RFC 9457 problem details.** Every error has the same standard format.
- **YAML.** The document is JSON, and JSON is valid YAML.
- **OpenAPI 3.0 and 3.1.** rally produces OpenAPI 3.2 only.
