# Guide

Everything rally does, feature by feature. The [README](../README.md) has the overview and a first example; the API reference and runnable examples are on [pkg.go.dev](https://pkg.go.dev/github.com/r-witz/rally).

- [Operations](#operations) · [Inputs](#inputs) · [Outputs](#outputs) · [One type per direction](#one-type-per-direction)
- [Validation tags](#validation-tags) · [Documentation tags](#documentation-tags)
- [What is rejected](#what-is-rejected) · [Errors](#errors)
- [The OpenAPI document](#the-openapi-document)
- [Middlewares and groups](#middlewares-and-groups) · [Files](#files) · [Recipes](#recipes) · [What rally leaves out](#what-rally-leaves-out)

## Operations

A handler is `func(context.Context, *Input) (*Output, error)`, and `rally.Register` is the only way to add one.

| `rally.Operation` field | |
|---|---|
| `Method`, `Path`, `OperationID` | Required. `Path` is an `http.ServeMux` pattern: `/notes/{id}`, `/files/{path...}`, `/{$}`. The operation ID is unique; generated clients name their methods after it. |
| `Summary`, `Description`, `Tags`, `Deprecated` | Documentation. |
| `DefaultStatus` | The success status: 200 with a body or for `HEAD`, 204 otherwise. |
| `Statuses` | Other success statuses the handler may set through `Status` (200 to 399). |
| `Errors` | Error statuses your handler or middlewares send (400 to 599), to document them. |
| `Security` | Security requirements, overriding `Config.Security`; an empty list documents an operation without authentication. rally documents them; checking credentials is a middleware's job. |
| `MaxBodyBytes` | Overrides `Config.MaxBodyBytes` (1 MiB by default). |
| `Hidden` | Served but not documented. |
| `Middlewares` | `func(http.Handler) http.Handler`, outermost first. |

## Inputs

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

- **Parameters** are strings, booleans, numbers, `time.Time`, `encoding.TextUnmarshaler` types (`uuid.UUID` from the standard library, `netip.Addr`...) and pointers to those (nil when absent). Query parameters can also be slices, sent as repeated keys (`style: form`, `explode: true`, the OpenAPI default). `required:"true"` makes a query, header or cookie parameter required.
- **Cookies** are read from the `Cookie` header exactly as sent: no percent-decoding, and double quotes around a value are part of it. A cookie sent twice is a 400; cookies that are not parameters are ignored.
- **Embedded structs** are searched for parameters too, e.g. a shared `Pagination`.
- **`Body T`** is a required JSON body. `Body *T` is optional: absent or `null`, it is nil. Tagged `required:"true"`, it must be present and not `null`.

```go
type CreateNoteInput struct {
	Body NoteInput // required JSON body
}
```
- **`PATCH`** bodies use pointers with `omitempty`: an absent property leaves its field nil.

## Outputs

```go
type GetNoteOutput struct {
	Status  int            // optional: DefaultStatus or one of Operation.Statuses
	ETag    string         `header:"ETag"`       // a response header, omitted when empty
	Cookies []*http.Cookie `header:"Set-Cookie"` // one Set-Cookie line per cookie
	Body    Note           // JSON body, never sent with 204, 205 and 304
}
```

A `Status` outside `DefaultStatus` and `Statuses` is logged and answered with a 500, and so is a `Set-Cookie` cookie that is nil, that `(*http.Cookie).Valid` rejects, or whose value has a space or a comma (it would be sent quoted, and come back with its quotes). A handler returns `nil, nil` only when the output has no `Body`.

Responses are not validated, with one exception: `enum`. A response field with an `enum` is checked when it is written, and a value outside the list is logged and answered with a 500, so that generated clients can rely on the list (TypeScript unions, Dart enums). Any other rule or a `default` in a response type panics at registration; rules that reach a response through a struct shared by embedding are left out of the response schema, except `enum`.

## One type per direction

A struct type, nested ones included, is used in request bodies or in response bodies, never both. A client can only send what the request type declares (no `id` or `role` sneaks in), and a response only contains what the response type declares (no `password` leaks).

Share fields by embedding a struct in both:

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

A field of struct type cannot be shared this way: give it a type per direction too (`Author`, `AuthorInput`).

## Validation tags

| Tag | On | |
|---|---|---|
| `json` | body fields | Name, `omitempty`, `omitzero`. A body field is required unless it has `omitempty`, `omitzero` or a `default`. |
| `default` | body fields, query, header and cookie parameters | Applies when the value is absent. Lists are comma-separated: `default:"a,b"`. |
| `required:"true"` | query, header and cookie parameters, `Body *T` | Path parameters are always required. |
| `enum:"a,b"` | strings, numbers, text types | Also checked on responses (see [Outputs](#outputs)). |
| `minimum`, `maximum`, `exclusiveMinimum`, `exclusiveMaximum` | numbers | JSON numbers, compared exactly. An integer must also fit its Go type. |
| `multipleOf` | numbers | Greater than 0, checked exactly: `0.1` divides `0.3`. |
| `minLength`, `maxLength` | strings | Counted in Unicode code points. |
| `pattern` | strings | ECMAScript regular expression, not anchored unless it says `^` and `$`. Write backslashes twice: `pattern:"^\\d{4}$"`. |
| `minItems`, `maxItems`, `uniqueItems:"true"` | lists | **Every list in a request body needs `maxItems`**: it bounds the memory a request can take. |
| `minProperties`, `maxProperties` | maps | **Every map in a request body needs `maxProperties`**, for the same reason. |

- On a list, the scalar tags (`enum`, `pattern`, `minLength`...) apply to its items.
- `uuid.UUID` and `time.Time` are checked by their type and take no string tag.
- Patterns are compiled at registration and matched in time proportional to the string. Not supported: lookaround, backreferences, named groups, Unicode properties other than a category or a script, repetition counts over 1000, and Go-only syntax such as `(?i)`.
- Anything else, such as rules across fields, belongs in the handler: `return nil, rally.Error422UnprocessableEntity("...")`.

## Documentation tags

| Tag | On | |
|---|---|---|
| `description` | body fields, parameters, response headers | Shown in the reference and in the comments of generated clients. |
| `example` | the same | One value, written like a `default` (lists comma-separated) and **checked against the field's rules at registration**, so an example can never be wrong. It becomes the JSON Schema `examples` of the value. |

```go
type NoteInput struct {
	Title    string `json:"title" maxLength:"100" description:"Shown in lists." example:"Groceries"`
	Priority string `json:"priority,omitempty" enum:"low,normal,high" default:"normal" description:"Sort order of the note."`
}
```

## What is rejected

**At registration**, with a panic that says how to fix it:

- misspelled tags (`minLenght`), unsupported ones (`format`, `nullable`, `readOnly`, `const`, `doc`, `examples`...), and tags placed where they have no effect. Tags of other libraries are left alone: `validate` and `binding` (Gin) do not validate;
- rules that no value can pass (`minimum:"10" maximum:"1"`, `minimum:"200"` on an `int8`, an enum value that breaks `maxLength`), and defaults or examples that break their rules;
- a list in a request body without `maxItems`, a map without `maxProperties`, a type used in both directions;
- exported fields of input and output structs that are not a parameter, `Body`, `Status` or a header; unexported fields with a parameter tag; invalid header and cookie names; the `Host` and `Cookie` headers (use `cookie:"name"`); a `Set-Cookie` header that is not a `[]*http.Cookie`;
- unsupported types: interfaces, `[]byte`, arrays, custom `MarshalJSON`, maps with non-string keys...;
- a path ending with `/` (unless hidden), two paths that differ only by parameter names, an unknown security scheme, statuses out of range, `Statuses` without a `Status` field and the reverse;
- in `rally.New`: a second API on the same mux.

**At request time**, with a problem that lists every error (up to 100):

| Status | When |
|---|---|
| `400` | A parameter is unknown, repeated (unless it is a list), malformed (`%zz`, invalid UTF-8) or breaks its type or rules; a header is sent twice; the JSON is malformed; the body is missing. |
| `406` | `Accept` excludes `application/json` on an operation that answers with a body. |
| `413` | The body is larger than `MaxBodyBytes`. |
| `415` | A body has no `Content-Type`, or one that is neither `application/json` nor `+json`. |
| `422` | The body breaks its schema (a `400` when a parameter is invalid too; all errors are listed). |

How values are read:

- **JSON** follows RFC 8259 and I-JSON (RFC 7493): unknown and duplicate properties and invalid UTF-8 are rejected, and names are case-sensitive. `null` is only accepted by a pointer without `omitempty`/`omitzero`.
- **Numbers** are compared by their exact decimal value. An integer is any number without a fractional part (`36`, `36.0`, `3.6e1`), as JSON Schema says.
- **Timestamps** are RFC 3339 (`t` and `z` may be lower case). A leap second, the offset `-00:00` and more than 9 fractional digits are rejected, as `time.Time` cannot hold them.
- **Query strings** follow the form-urlencoded rules OpenAPI requires: `+` is a space and `;` is data. `?name=` and an empty header are empty values, validated as such. Booleans are `true` or `false`; numbers use the JSON grammar (`2`, `2.0`, `2e0`; not `+2` or `02`).

## Errors

Every error is an [RFC 9457](https://www.rfc-editor.org/rfc/rfc9457) problem (`application/problem+json`). Each item of `errors` has a `code`: the JSON Schema keyword that failed, or `additionalProperties` (unknown property or query parameter), `duplicate`, `format` (a value its type rejects) or `syntax`. Problems in the body are located with a JSON Pointer, problems in a parameter with `in` and `parameter`. Rejected values are never echoed.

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

| Source | Behaviour |
|---|---|
| **Handlers** | Return a `*rally.ErrorModel` to choose the response: `rally.Error404NotFound("...")` and the other helpers, or `rally.NewError(status, msg, details...)`. Its `Headers` are sent too (`WWW-Authenticate`...). Any other error is logged with `slog` and answered with a generic 500. |
| **Middlewares** | `api.WriteError(w, r, err)` behaves the same way. |
| **Panics** | Logged with their stack and answered with a 500. |
| **Unknown routes** | A 404, or a 405 with `Allow`; `OPTIONS` on an existing path gets a 204 with `Allow`. `rally.New` registers the pattern `/` for this, so the mux belongs to one API. |

## The OpenAPI document

- Served at `Config.OpenAPIPath` (`/openapi.json`), with a [Scalar](https://github.com/scalar/scalar) reference at `Config.DocsPath` (`/docs`). Set `DocsPath` to `""` to drop the reference, `OpenAPIPath` to serve neither. `api.OpenAPIJSON()` returns the document, e.g. to commit it and diff it in CI.
- The reference page loads Scalar from jsDelivr (pinned version, subresource integrity), so the browser needs internet access.
- OpenAPI 3.2.1 (JSON Schema 2020-12), checked against the official schema. Every method is documented: `QUERY` under its own field, others such as `PURGE` under `additionalOperations`. Some tools do not read OpenAPI 3.2 yet: openapi-generator, swagger-parser and openapi-python-client refused it when tested on 2026-11-23 ([profile](PROFILE.md), row 10.1).
- Named structs become components (`Page[User]` becomes `PageUser`); anonymous bodies are named after their operation (`CreateNoteRequest`).
- Request schemas show `required`, rules and defaults as the decoder applies them. Response schemas mark as `required` what is always written and list `enum`s, which are enforced. A pointer without `omitempty` is nullable; nil slices and maps are sent as `[]` and `{}`.
- Every status rally sends is documented: 400 and 500 on every operation, 406 with a response body, 413, 415 and 422 with a request body, plus your `DefaultStatus`, `Statuses` and `Errors`.
- Info, servers, tags and security schemes come from `rally.Config`. Query keys of `apiKey` schemes are accepted on the operations that use them.

On 2026-11-24, openapi-typescript 7.13 generated strict-mode TypeScript from a rally document, with descriptions and examples as JSDoc and response enums as unions (`"dog" | "cat" | "bird"`, `"happy" | "sleepy" | null`); openapi-generator 7.27 (`dart-dio`) generated Dart that compiles, with response enums as enum classes (`PetKindEnum`, `PetMoodEnum?`).

## Middlewares and groups

Middlewares are plain `func(http.Handler) http.Handler`, so existing ones (logging, tracing, auth, compression) apply as they are.

```go
v1 := api.Group("/v1", authMiddleware) // prefix and middlewares, same document
rally.Register(v1, rally.Operation{Method: http.MethodPost, Path: "/items", OperationID: "create-item",
	Middlewares: []func(http.Handler) http.Handler{rateLimit}}, createItem)
```

A middleware passes values to handlers through the request context (`r.WithContext`), and reports errors in the API's format with `api.WriteError`.

## Files

rally does not carry files, in either direction, by design. The API authorizes, and the client moves the bytes directly to or from the storage (S3, Google Cloud Storage, Azure Blob Storage...) through a short-lived signed URL: the [Valet Key pattern](https://learn.microsoft.com/azure/architecture/patterns/valet-key). Your servers spend no CPU, memory or bandwidth on transfers, and files get what storages already handle: large sizes, resumable and parallel uploads, CDNs. The API keeps what it does well: validating requests and documenting them.

**Uploads** take two operations. The first validates what the client wants to send and returns a URL signed for that content type and size; the client sends the file to that URL; the second checks the stored object before the API uses it.

```go
type NewFile struct {
	Name        string `json:"name" maxLength:"255"`
	ContentType string `json:"contentType" enum:"image/png,image/jpeg"`
	Size        int64  `json:"size" minimum:"1" maximum:"10485760"`
}

type UploadTarget struct {
	ID        string    `json:"id"`
	UploadURL string    `json:"uploadUrl"` // signed for this content type and size
	ExpiresAt time.Time `json:"expiresAt"`
}

rally.Register(api, rally.Operation{Method: "POST", Path: "/files", OperationID: "create-file", DefaultStatus: http.StatusCreated},
	func(ctx context.Context, in *struct{ Body NewFile }) (*struct{ Body UploadTarget }, error) { ... })
rally.Register(api, rally.Operation{Method: "POST", Path: "/files/{id}/complete", OperationID: "complete-file"},
	func(ctx context.Context, in *struct{ ID string `path:"id"` }) (*struct{ Body FileInfo }, error) { ... })
```

**Downloads** return a signed URL, in a JSON body or as a redirect that browsers and `curl -L` follow:

```go
rally.Register(api, rally.Operation{Method: "GET", Path: "/files/{id}/content", OperationID: "get-file-content", DefaultStatus: http.StatusFound},
	func(ctx context.Context, in *struct{ ID string `path:"id"` }) (*struct {
		Location string `header:"Location"` // a signed URL, valid for a few minutes
	}, error) { ... })
```

A route that must receive or send the bytes itself is a plain handler on the same mux (see [Recipes](#recipes)).

## Recipes

**CORS.** rally answers `OPTIONS` itself from the pattern `/`, which group middlewares do not wrap: wrap the whole mux, `http.ListenAndServe(addr, cors(mux))`.

**Timeouts.** rally limits body sizes but sets no deadlines: configure `ReadHeaderTimeout`, `ReadTimeout` and `WriteTimeout` on the `http.Server`.

**Streaming and other bodies.** rally handles JSON only. Register other routes (Server-Sent Events, WebSockets, forms) on the same mux; they take precedence over rally's `/` fallback but are not in the document, and `api.WriteError` keeps their errors in the same format:

```go
mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) { /* text/event-stream */ })
```

**Several APIs or a mount prefix.** One mux holds one API. Mount each under a parent mux, and put the prefix in `Config.Servers` so that the document's paths resolve. The reference page reads the document at `OpenAPIPath` as written, so turn it off under a prefix:

```go
cfg := rally.DefaultConfig("Admin API", "1.0.0")
cfg.Servers = []*rally.Server{{URL: "/admin"}}
cfg.DocsPath = "" // the document stays at /admin/openapi.json
admin := http.NewServeMux()
rally.New(admin, cfg)
root.Handle("/admin/", http.StripPrefix("/admin", admin))
```

**Query strings in middlewares.** `;` is data for rally (`?a=1;b=2` is `a` = `1;b=2`), while Go's `r.URL.Query()` drops such pairs: a middleware reading the query that way can see less than the handler.

## What rally leaves out

Each choice below has one of three reasons: a standard or a provider's guidance points elsewhere; a rule of rally (every value a handler reads or writes is declared, validated and documented, in one way); or little demand so far. Each comes with a way to do it instead.

**Transport**

| Left out | Why | Instead |
|---|---|---|
| File uploads and downloads | The storage should carry the bytes, not the API ([Valet Key pattern](https://learn.microsoft.com/azure/architecture/patterns/valet-key)) | Signed URLs, or a `302` to one (see [Files](#files)) |
| Forms, XML, CSV and other non-JSON bodies | rally is a JSON API: one format to validate and document | A plain handler on the same mux (see [Recipes](#recipes)) |
| Server-Sent Events, streaming responses | Little demand so far | A plain handler on the same mux |
| WebSockets | Not request and response: OpenAPI cannot describe them | A WebSocket library in a plain handler on the same mux |

**Data**

| Left out | Why | Instead |
|---|---|---|
| `any`, `map[string]any`, `json.RawMessage` | Nothing to validate or document | A struct; for free keys, a bounded map: ``map[string]string `maxProperties:"20"` `` |
| Custom `MarshalJSON` and `UnmarshalJSON` | rally cannot see the JSON they produce, so it could neither document nor validate it | `MarshalText` and `UnmarshalText` for values written as strings (an amount `"12.50"`), documented as strings; a struct otherwise |
| `[]byte`, interfaces, arrays, maps with non-string keys | No exact JSON or schema (`encoding/json` writes `[]byte` in base64) | A string, a slice with `maxItems`, a map with string keys |
| `format` | JSON Schema 2020-12 does not check `format` by default (Validation §7.2.1), so clients would read a rule that nobody checks | Types that carry their format: `time.Time` (`date-time`), `uuid.UUID` (`uuid`); `pattern` for the rest |
| `nullable` | An OpenAPI 3.0 keyword, removed in 3.1 | A pointer without `omitempty` |
| `const` | An `enum` with one value says the same | `enum:"value"` |
| `readOnly`, `writeOnly` | A type per direction is enforced, not just documented (see [One type per direction](#one-type-per-direction)) | A request type and a response type that embed the shared fields |
| Other time formats, typed response headers | One format per type: RFC 3339 for `time.Time`, strings for headers | A string with a `pattern`, parsed in the handler; format response headers in the handler |
| Objects in the query string | OpenAPI's `deepObject` covers flat objects only and leaves nested ones undefined | Flat parameters, or a `QUERY` operation (RFC 10008) with a JSON body |

**HTTP and documentation**

| Left out | Why | Instead |
|---|---|---|
| Routers other than `http.ServeMux` | The standard router is fast, and its patterns map exactly to OpenAPI paths | Mount the mux in another router: it is an `http.Handler` |
| Several APIs on one mux | A mux serves one document and answers its own 404 and 405 | A mux per API, mounted under a parent mux (see [Recipes](#recipes)) |
| `*http.Request` in handlers | Everything a handler reads is a declared, validated parameter | Parameters and headers in the input; a middleware for the rest, through the request context |
| Custom error formats | RFC 9457 problem details are the standard | `rally.NewError` with `ErrorDetail`s, and `Type` and `Instance` for your own problem types |
| Repeated response headers other than `Set-Cookie` | Response headers are single strings | A middleware: `w.Header().Add("Link", ...)` |
| YAML output | JSON is valid YAML (YAML 1.2) | Read `/openapi.json` as YAML |
| OpenAPI 3.0 and 3.1 output | 3.2 describes what they cannot (`QUERY`, `style: cookie`) | None tested |
| Authentication, rate limiting, CORS, compression, logging, tracing | `net/http` middlewares already do it; rally documents security schemes without checking credentials | Middlewares on the API, a group or an operation (see [Middlewares and groups](#middlewares-and-groups)) |
