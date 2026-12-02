# Guide

Everything rally does, feature by feature. The [README](../README.md) has the overview and a first example; the API reference and runnable examples are on [pkg.go.dev](https://pkg.go.dev/github.com/r-witz/rally).

- [Operations](#operations) · [Inputs](#inputs) · [Outputs](#outputs) · [One type per direction](#one-type-per-direction)
- [Validation tags](#validation-tags) · [Documentation tags](#documentation-tags)
- [What is rejected](#what-is-rejected) · [Errors](#errors)
- [The OpenAPI document](#the-openapi-document)
- [Middlewares and groups](#middlewares-and-groups) · [Recipes](#recipes) · [What rally does not support](#what-rally-does-not-support)

## Operations

`rally.Register` adds an operation, and is the only way to add one:

```go
rally.Register(api, rally.Operation{
	Method:      http.MethodGet,
	Path:        "/notes/{id}",
	OperationID: "get-note",
	Errors:      []int{http.StatusNotFound},
}, func(ctx context.Context, in *struct {
	ID int `path:"id" minimum:"1"`
}) (*struct{ Body Note }, error) {
	n, ok := notes[in.ID]
	if !ok {
		return nil, rally.Error404NotFound("no such note")
	}
	return &struct{ Body Note }{n}, nil
})
```

A handler is `func(context.Context, *Input) (*Output, error)`. Its **input struct** declares the parameters and the body it reads (see [Inputs](#inputs)), its **output struct** the status, the headers and the body it writes (see [Outputs](#outputs)). Both can be named or anonymous, and a handler that reads nothing takes `*struct{}`.

Fields of `rally.Operation`:

- **`Method`, `Path`, `OperationID`.** Required. `Path` is an `http.ServeMux` pattern: `/notes/{id}`, `/files/{path...}`, `/{$}`. The operation ID is unique; generated clients name their methods after it.
- **`Summary`, `Description`, `Tags`, `Deprecated`.** Documentation.
- **`DefaultStatus`.** The success status. By default, 200 with a body or for `HEAD`, 204 otherwise.
- **`Statuses`.** Other success statuses (200 to 399) the handler may set through the `Status` field of its output (see [Outputs](#outputs)).
- **`Errors`.** Error statuses (400 to 599) your handler or middlewares send, to document them.
- **`Security`.** Overrides `Config.Security`; an empty list documents an operation without authentication. rally only documents security requirements: checking credentials is a middleware's job.
- **`MaxBodyBytes`.** Overrides `Config.MaxBodyBytes` (1 MiB by default).
- **`Hidden`.** Served but not documented.
- **`Middlewares`.** `func(http.Handler) http.Handler`, outermost first.

## Inputs

### Parameters

```go
type ListNotesInput struct {
	Owner string    `path:"owner"`                             // path parameter, always required
	Tags  []string  `query:"tag" maxItems:"10"`                // a list: ?tag=a&tag=b
	Limit int       `query:"limit" default:"20" maximum:"100"` // 20 when absent
	Since time.Time `query:"since"`                            // RFC 3339
	Trace string    `header:"X-Trace-Id"`                      // a header
	Theme string    `cookie:"theme" enum:"light,dark"`         // a cookie
}
```

- **A parameter** is a string, a boolean, a number, a `time.Time` or an `encoding.TextUnmarshaler` type, such as `uuid.UUID` from the standard `uuid` package or `netip.Addr`. A pointer to one of those is nil when the parameter is absent.
- **Query parameters** can also be slices, sent as repeated keys.
- **`required:"true"`** makes a query, header or cookie parameter required.
- **Cookies** are read from the `Cookie` header exactly as sent, without percent-decoding. Cookies that are not parameters are ignored.
- **Embedded structs** are searched for parameters too, e.g. a shared `Pagination`.

### Body

```go
type CreateNoteInput struct {
	Body NoteInput // required JSON body
}
```

- **`Body T`** is a required JSON body.
- **`Body *T`** is optional: it is nil when the request has no body, or when the body is `null`. With `required:"true"`, the body must be present and not `null`.

A field of the body is required unless it has `omitempty`, `omitzero` or a `default`:

```go
type NoteInput struct {
	// required
	Title string `json:"title" minLength:"1" maxLength:"100"`
	// optional
	Tags []string `json:"tags,omitempty" maxItems:"5" uniqueItems:"true"`
	// optional, "normal" when absent
	Priority string `json:"priority,omitempty" enum:"low,normal,high" default:"normal"`
}
```

`PATCH` bodies use pointer fields with `omitempty`: an absent property leaves its field nil.

```go
type NotePatch struct {
	Title    *string `json:"title,omitempty" minLength:"1" maxLength:"100"`
	Priority *string `json:"priority,omitempty" enum:"low,normal,high"`
}
```

`{"title": "Milk"}` sets `Title` and leaves `Priority` nil.

## Outputs

```go
type GetNoteOutput struct {
	Status  int            // optional: DefaultStatus or one of Operation.Statuses
	ETag    string         `header:"ETag"`       // a response header, omitted when empty
	Cookies []*http.Cookie `header:"Set-Cookie"` // one Set-Cookie line per cookie
	Body    Note           // JSON body, never sent with 204, 205 and 304
}
```

When the output struct has no `Body`, the handler may return `nil, nil`.

These mistakes in an output are logged and answered with a 500:

- a nil output without an error, when the output struct has a `Body`;
- a `Status` outside `DefaultStatus` and `Statuses`;
- an invalid `Set-Cookie` cookie;
- a response field with an `enum` whose value is outside the list.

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
| `default` | body fields, query, header and cookie parameters | Applies when the value is absent. Lists are comma-separated: `default:"a,b"`. |
| `required:"true"` | query, header and cookie parameters, `Body *T` | Path parameters are always required. |
| `enum:"a,b"` | strings, numbers, text types such as `netip.Addr` | Also checked on responses (see [Outputs](#outputs)). |
| `minimum`, `maximum`, `exclusiveMinimum`, `exclusiveMaximum` | numbers | Compared exactly, without float rounding. An integer must also fit its Go type. |
| `multipleOf` | numbers | The tag value is greater than 0. The check is exact: `0.3` is a multiple of `0.1`. |
| `minLength`, `maxLength` | strings | Counted in Unicode code points. |
| `pattern` | strings | ECMAScript regular expression, not anchored unless it says `^` and `$`. Write backslashes twice: `pattern:"^\\d{4}$"`. |
| `minItems`, `maxItems`, `uniqueItems:"true"` | lists | `maxItems` is mandatory in request bodies (see below). |
| `minProperties`, `maxProperties` | maps | `maxProperties` is mandatory in request bodies (see below). |

- **Every list in a request body needs `maxItems`, and every map `maxProperties`**: they bound the memory a request can take.
- On a list, the scalar tags (such as `enum`, `pattern` or `minLength`) apply to its items.
- `uuid.UUID` and `time.Time` are checked by their type and take no string tag.
- Patterns are compiled at registration and matched in time proportional to the string. Not supported: lookaround, backreferences, named groups, Unicode properties other than a category or a script, repetition counts over 1000, and Go-only syntax such as `(?i)`.
- Anything else, such as rules across fields, belongs in the handler: `return nil, rally.Error422UnprocessableEntity("...")`.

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
rally: unknown tag "minLenght" on main.NoteInput.Title, did you mean "minLength"?
```

- **Tags.** Misspelled tags (`minLenght`), unsupported ones (such as `format`, `nullable`, `readOnly`, `const`, `doc` or `examples`), and tags placed where they have no effect. Tags of other libraries are ignored, not rejected: `validate` and `binding` (Gin) are accepted and check nothing.
- **Rules.** Rules that no value can pass (`minimum:"10" maximum:"1"`, `minimum:"200"` on an `int8`, an enum value that breaks `maxLength`), and defaults or examples that break their rules.
- **Bodies.** A list in a request body without `maxItems`, a map without `maxProperties`, a type used in both directions.
- **Fields.** Exported fields of input and output structs that are not a parameter, `Body`, `Status` or a header; unexported fields with a parameter tag.
- **Headers and cookies.** Invalid header and cookie names; the `Host` and `Cookie` headers (use `cookie:"name"`); a `Set-Cookie` header that is not a `[]*http.Cookie`.
- **Types.** Unsupported types, such as interfaces, `[]byte`, arrays, maps with non-string keys, or a type with a custom `MarshalJSON`.
- **Operations.** A path ending with `/` (unless hidden), two paths that differ only by parameter names, an unknown security scheme, statuses out of range, `Statuses` without a `Status` field and the reverse.
- **`rally.New`.** A second API on the same mux.

### At request time

Each of these is answered with a [problem](#errors) that lists every error (up to 100):

| Status | When |
|---|---|
| `400` | A query parameter is unknown. A parameter is repeated (unless it is a list), malformed, or breaks its type or rules. A header is sent twice. |
| `400` | The JSON is malformed, or the body is missing. |
| `406` | `Accept` excludes `application/json` on an operation that answers with a body. |
| `413` | The body is larger than `MaxBodyBytes`. |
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
  "detail": "validation failed",
  "errors": [
    {"detail": "expected length >= 3", "code": "minLength", "in": "body", "pointer": "/items/1/name"},
    {"detail": "expected required property email to be present", "code": "required", "in": "body", "pointer": "/email"}
  ]
}
```

Each item of `errors` says what failed and where:

- **`code`** is the JSON Schema keyword that failed, or `additionalProperties` (unknown property or query parameter), `duplicate`, `format` (a value its type rejects) or `syntax`.
- **In the body**, `pointer` locates the problem with a JSON Pointer.
- **In a parameter**, `in` and `parameter` name it:
  ```json
  {"detail": "expected number <= 100", "code": "maximum", "in": "query", "parameter": "limit"}
  ```

Rejected values are never echoed.

Where errors come from:

- **Handlers** return a `*rally.ErrorModel` to choose the response: `rally.Error404NotFound("...")` and the other helpers, or `rally.NewError(status, msg, details...)`. Its `Headers` are sent too (`WWW-Authenticate`, for example). Any other error is logged with `slog` and answered with a generic 500.
- **Middlewares** call `api.WriteError(w, r, err)`, which behaves the same way.
- **Panics** are logged with their stack and answered with a 500.
- **Unknown routes** get a 404, or a 405 with `Allow`; `OPTIONS` on an existing path gets a 204 with `Allow`. `rally.New` registers the pattern `/` for this, which is why one mux holds one API.

## The OpenAPI document

rally serves the document at `Config.OpenAPIPath` (`/openapi.json`), and a [Scalar](https://github.com/scalar/scalar) reference page at `Config.DocsPath` (`/docs`). Set `DocsPath` to `""` to drop the page, `OpenAPIPath` to `""` to serve neither. The page loads Scalar from jsDelivr (pinned version, subresource integrity), so the browser needs internet access. `api.OpenAPIJSON()` returns the document, e.g. to commit it and diff it in CI.

- **Version.** OpenAPI 3.2.1 (JSON Schema 2020-12), checked against the official schema. Every method is documented, `QUERY` included. Some tools do not read OpenAPI 3.2 yet: see the tests below.
- **Names.** Named structs become components (`Page[User]` becomes `PageUser`); anonymous bodies are named after their operation (`CreateNoteRequest`).
- **Schemas.** Request schemas show `required`, rules and defaults as the decoder applies them. Response schemas mark as `required` what is always written. A pointer without `omitempty` is nullable; nil slices and maps are sent as `[]` and `{}`.
- **Statuses.** Every status rally sends is documented: 400 and 500 on every operation; 406 on operations with a response body; 413, 415 and 422 on operations with a request body; plus your `DefaultStatus`, `Statuses` and `Errors`.
- **Configuration.** Info, servers, tags and security schemes come from `rally.Config`. A query parameter named by an `apiKey` scheme is accepted, not rejected as unknown, on the operations that require that scheme.

Tool tests:

- **On OpenAPI 3.1**, which rally produced until 2026-12-02. On 2026-11-24, from a rally document, openapi-typescript 7.13 generated strict-mode TypeScript, with descriptions and examples as JSDoc and response enums as unions (`"dog" | "cat" | "bird"`, `"happy" | "sleepy" | null`); openapi-generator 7.27 (`dart-dio`) generated Dart that compiles, with response enums as enum classes (`PetKindEnum`, `PetMoodEnum?`).
- **On OpenAPI 3.2.** On 2026-11-23, openapi-generator, swagger-parser and openapi-python-client refused any OpenAPI 3.2 document ([profile](PROFILE.md), row 10.1).

## Middlewares and groups

Middlewares are plain `func(http.Handler) http.Handler`, so existing ones (logging, tracing, auth, compression) apply as they are.

```go
v1 := api.Group("/v1", authMiddleware) // prefix and middlewares, same document

rally.Register(v1, rally.Operation{
	Method:      http.MethodPost,
	Path:        "/items", // served at /v1/items
	OperationID: "create-item",
	Middlewares: []func(http.Handler) http.Handler{rateLimit},
}, createItem)
```

A middleware passes values to handlers through the request context (`r.WithContext`), and reports errors in the API's format with `api.WriteError`.

## Recipes

### CORS

Wrap the whole mux: `http.ListenAndServe(addr, cors(mux))`. A group middleware is not enough: rally answers `OPTIONS` itself from the pattern `/`, which group middlewares do not wrap.

### Timeouts

rally limits body sizes but sets no deadlines: configure `ReadHeaderTimeout`, `ReadTimeout` and `WriteTimeout` on the `http.Server`.

### Routes outside the API

rally handles JSON only. Other routes registered on the same mux take precedence over rally's `/` fallback, and are not in the document:

```go
mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNoContent)
})
```

Their handlers can call `api.WriteError` to keep their errors in the same format.

### Several APIs or a mount prefix

One mux holds one API: give each API its own mux, and mount it under a parent mux. Put the prefix in `Config.Servers` so that the document's paths resolve, and turn the reference page off: it reads the document at `OpenAPIPath` as written, without the prefix.

```go
cfg := rally.DefaultConfig("Admin API", "1.0.0")
cfg.Servers = []*rally.Server{{URL: "/admin"}}
cfg.DocsPath = "" // the document stays at /admin/openapi.json

admin := http.NewServeMux()
rally.New(admin, cfg)

root := http.NewServeMux()
root.Handle("/admin/", http.StripPrefix("/admin", admin))
```

### Query strings in middlewares

Go's `r.URL.Query()` drops the pairs that contain a `;`, which rally reads as data (see [How values are read](#how-values-are-read)): a middleware reading the query that way can see less than the handler.

## What rally does not support

rally serves JSON APIs, and it checks and documents every value a handler reads or writes. What falls outside is listed here.

### Done another way

- **Files.** The storage should carry the bytes, not the API. An operation returns a signed upload or download URL from your storage, or redirects to it with a `302` and a `Location` header: the [Valet Key pattern](https://learn.microsoft.com/azure/architecture/patterns/valet-key). For the redirect, set `DefaultStatus: http.StatusFound` on the operation and return the URL in a header:
  ```go
  type GetAttachmentOutput struct {
  	Location string `header:"Location"` // the signed URL
  }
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
- **Error formats other than RFC 9457 problem details.** Every error has the same standard format.
- **YAML.** The document is JSON, and JSON is valid YAML.
- **OpenAPI 3.0 and 3.1.** rally produces OpenAPI 3.2 only.
