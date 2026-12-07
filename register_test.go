package rally

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"uuid"
)

type pagination struct {
	Page int `query:"page" default:"1"`
}

func TestDocumentedErrors(t *testing.T) {
	api := New(Config{Title: "T", Version: "1", MaxBody: 32})
	api.Route(http.MethodPost, "/p/{id}", postPById).Errors(Error(404, "noP"))
	api.Route(http.MethodPost, "/b", postB)
	api.Route(http.MethodPost, "/n", noop).Errors(Error(422, "badN"), Error(422, "worseN"))
	api.Route(http.MethodPost, "/g", postG)
	for path, want := range map[string][]string{
		"/p/{id}": {"204", "400", "404", "413", "415", "422", "500"},
		"/b":      {"204", "400", "413", "415", "422", "500"},
		"/n":      {"204", "400", "422", "500"},
		"/g":      {"204", "400", "500"},
	} {
		responses := api.root.core.doc.Paths[path]["post"].Responses
		if got := slices.Sorted(maps.Keys(responses)); !slices.Equal(got, want) {
			t.Errorf("%s: responses %v, want %v", path, got, want)
		}
		if r := responses["500"]; r.Description != "Internal Server Error: internalError" || r.Content["application/problem+json"].Schema.Ref != schemaRefPrefix+"Problem" {
			t.Errorf("%s 500: %+v", path, r)
		}
	}
	if d := api.root.core.doc.Paths["/n"]["post"].Responses["422"].Description; d != "Unprocessable Entity: badN, worseN" {
		t.Errorf("422 description %q", d)
	}
	mux := api
	for _, c := range []struct {
		code             int
		target, body, ct string
	}{
		{400, "/p/x", `{"name":"a"}`, ""},
		{413, "/p/1", `{"name":"` + strings.Repeat("a", 40) + `"}`, ""},
		{415, "/p/1", `{"name":"a"}`, "text/plain"},
		{422, "/p/1", `{}`, ""},
		{500, "/p/1", `{"name":"a"}`, ""},
		{400, "/b", `{"name":`, ""},
		{400, "/b", ``, ""},
		{413, "/b", `{"name":"` + strings.Repeat("a", 40) + `"}`, ""},
		{204, "/b", `{"name":"a"}`, "application/merge-patch+json"},
	} {
		var headers []string
		if c.ct != "" {
			headers = []string{"Content-Type", c.ct}
		}
		if w := do(mux, http.MethodPost, c.target, c.body, headers...); w.Code != c.code {
			t.Errorf("%s %s: status %d, want %d", c.target, c.body, w.Code, c.code)
		}
	}
	if got := problems(do(mux, http.MethodPost, "/b", `{"name":`)); !slices.Equal(got, []string{"body: syntax"}) {
		t.Errorf("malformed body: %q", got)
	}
}

func routeBody[T any](h func(context.Context, T) (struct{}, error)) func(*API) {
	return func(api *API) { api.Route(http.MethodPost, "/x", h) }
}

func routeInput[I any](h func(context.Context, I) (struct{}, error)) func(*API) {
	return func(api *API) { api.Route(http.MethodGet, "/x", h) }
}

func routeOutput[O any](h func(context.Context, struct{}) (O, error)) func(*API) {
	return func(api *API) { api.Route(http.MethodGet, "/x", h) }
}

func getThing(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil }

type xParam struct {
	X string `path:"x"`
}

func one(context.Context, xParam) (struct{}, error) { return struct{}{}, nil }

func rest(context.Context, xParam) (struct{}, error) { return struct{}{}, nil }

func deleteByName(context.Context, struct {
	Name string `path:"name"`
}) (struct{}, error) {
	return struct{}{}, nil
}

type unmarshalOnly struct{ a, b int }

func (u *unmarshalOnly) UnmarshalText([]byte) error { return nil }

func TestRegistrationPanics(t *testing.T) {
	for _, c := range []struct {
		name, want string
		register   func(api *API)
	}{
		{"multipleOf of 0", "expected a number greater than 0", routeBody(bodyHandler[struct {
			N int `json:"n" multipleOf:"0"`
		}])},
		{"no integer between exclusive bounds", "no value can pass them", routeBody(bodyHandler[struct {
			N int `json:"n" exclusiveMinimum:"1" exclusiveMaximum:"2"`
		}])},
		{"no integer between a minimum and an exclusive maximum", "no value can pass them", routeBody(bodyHandler[struct {
			N int `json:"n" minimum:"5.2" exclusiveMaximum:"6"`
		}])},
		{"exclusive minimum at the top of int64", "no value can pass them", routeBody(bodyHandler[struct {
			N int64 `json:"n" exclusiveMinimum:"9223372036854775807"`
		}])},
		{"exclusive maximum at the bottom of int64", "no value can pass them", routeBody(bodyHandler[struct {
			N int64 `json:"n" exclusiveMaximum:"-9223372036854775808"`
		}])},
		{"exclusive minimum at the top of uint8", "no value can pass them", routeBody(bodyHandler[struct {
			U uint8 `json:"u" exclusiveMinimum:"255"`
		}])},
		{"exclusive maximum of 0 on uint", "no value can pass them", routeBody(bodyHandler[struct {
			U uint `json:"u" exclusiveMaximum:"0"`
		}])},
		{"exclusive bounds equal", "no value can pass them", routeBody(bodyHandler[struct {
			F float64 `json:"f" exclusiveMinimum:"1" maximum:"1"`
		}])},
		{"enum at an exclusive maximum", "does not pass its other rules", routeBody(bodyHandler[struct {
			N int `json:"n" exclusiveMaximum:"3" enum:"2,3"`
		}])},
		{"enum at an exclusive minimum", "does not pass its other rules", routeBody(bodyHandler[struct {
			F float64 `json:"f" exclusiveMinimum:"0.5" enum:"0.5,1"`
		}])},
		{"enum not a multiple", "does not pass its other rules", routeBody(bodyHandler[struct {
			N int `json:"n" multipleOf:"2" enum:"2,3"`
		}])},
		{"map without maxProperties", "without maxProperties", routeBody(bodyHandler[struct {
			M map[string]int `json:"m"`
		}])},
		{"nullable", "a pointer accepts null, unless omitempty", routeBody(bodyHandler[struct {
			N *int `json:"n" nullable:"true"`
		}])},
		{"hidden", "the hidden tag is not supported", routeBody(bodyHandler[struct {
			N int `json:"n" hidden:"true"`
		}])},
		{"additionalProperties", "unknown properties are always rejected", routeBody(bodyHandler[struct {
			_ struct{} `additionalProperties:"true"`
		}])},
		{"maxProperties on a number", "tag maxProperties is not valid", routeBody(bodyHandler[struct {
			N int `json:"n" maxProperties:"2"`
		}])},
		{"minProperties above maxProperties", "no value can pass them", routeBody(bodyHandler[struct {
			M map[string]int `json:"m" minProperties:"3" maxProperties:"2"`
		}])},
		{"cookie list", "only query parameters can be lists", routeInput(inputHandler[struct {
			S []string `cookie:"s"`
		}])},
		{"invalid cookie name", `"a=b" is not a valid cookie name`, routeInput(inputHandler[struct {
			S string `cookie:"a=b"`
		}])},
		{"Cookie header", "read each cookie with a cookie parameter", routeInput(inputHandler[struct {
			H string `header:"cookie"`
		}])},
		{"cookie tag on a body field", "the json tag has no effect on cookie parameter", routeBody(bodyHandler[struct {
			S string `json:"s" cookie:"s"`
		}])},
		{"Set-Cookie as a string", "must be a []*http.Cookie", routeOutput(outputHandler[struct {
			C string `header:"Set-Cookie"`
		}])},
		{"Set-Cookie declared twice", "is declared twice", routeOutput(outputHandler[struct {
			A []*http.Cookie `header:"Set-Cookie"`
			B []*http.Cookie `header:"set-cookie"`
		}])},
		{"cookies in another header", "must be a string", routeOutput(outputHandler[struct {
			C []*http.Cookie `header:"X-Cookies"`
		}])},
		{"pattern on a time", "tag pattern is not valid", routeBody(bodyHandler[struct {
			T time.Time `json:"t" pattern:"^2"`
		}])},
		{"enum on a time parameter", "tag enum is not valid", routeInput(inputHandler[struct {
			T time.Time `query:"t" enum:"x"`
		}])},
		{"interface", "interface types", routeBody(bodyHandler[struct {
			A any `json:"a"`
		}])},
		{"bytes", "base64", routeBody(bodyHandler[struct {
			B []byte `json:"b"`
		}])},
		{"array", "use a slice", routeBody(bodyHandler[struct {
			A [2]int `json:"a"`
		}])},
		{"custom JSON", "custom JSON methods", routeBody(bodyHandler[struct {
			J json.Number     `json:"j"`
			R json.RawMessage `json:"r"`
		}])},
		{"map key", "map keys must be strings", routeBody(bodyHandler[struct {
			M map[int]string `json:"m"`
		}])},
		{"pointer to pointer", "pointers to pointers", routeBody(bodyHandler[struct {
			P **int `json:"p"`
		}])},
		{"default on an object", "default is not supported", routeBody(bodyHandler[struct {
			S struct{ A int } `json:"s,omitempty" default:"{}"`
		}])},
		{"header list", "only query parameters can be lists", routeInput(inputHandler[struct {
			H []string `header:"h"`
		}])},
		{"response header list", "must be a string", routeOutput(outputHandler[struct {
			L []string `header:"Link"`
		}])},
		{"typed response header", "must be a string", routeOutput(outputHandler[struct {
			Count int `header:"X-Count"`
		}])},
		{"text response header", "must be a string", routeOutput(outputHandler[struct {
			H unmarshalOnly `header:"X-H"`
		}])},
		{"timeFormat on a parameter", "timeFormat tag is not supported", routeInput(inputHandler[struct {
			Since time.Time `query:"since" timeFormat:"2006-01-02"`
		}])},
		{"lookahead in a pattern", "(?: is the only supported group", routeBody(bodyHandler[struct {
			S string `json:"s" pattern:"^(?=.*[0-9]).+$"`
		}])},
		{"backreference in a pattern", "backreferences are not supported", routeBody(bodyHandler[struct {
			S string `json:"s" pattern:"^(a|b)\\1$"`
		}])},
		{"Go syntax in a pattern", "(?: is the only supported group", routeBody(bodyHandler[struct {
			S string `json:"s" pattern:"(?i)^[a-z]+$"`
		}])},
		{"Unicode property that is not a category or a script", "unsupported Unicode property Emoji", routeBody(bodyHandler[struct {
			S string `json:"s" pattern:"^\\p{Emoji}$"`
		}])},
		{"typo in a parameter tag", `did you mean "query"`, routeBody(bodyHandler[struct {
			Limit int `qeury:"limit"`
		}])},
		{"body in a GET", "is tagged json, so it is in the request body, which GET requests do not have", routeInput(inputHandler[struct {
			Limit int `json:"limit"`
		}])},
		{"parameter tag in a nested type", "whose parameter and header tags only work on a handler's input or output", routeBody(bodyHandler[struct {
			P pagination `json:"p"`
		}])},
		{"parameter tag in a response", "the query tag has no effect on", routeOutput(outputHandler[struct {
			pagination
		}])},
		{"unknown parameter option", `unknown option "form"`, routeInput(inputHandler[struct {
			S []string `query:"s,form"`
		}])},
		{"parameter not in the path", "is not in the path", routeInput(inputHandler[struct {
			ID string `path:"id"`
		}])},
		{"parameter declared twice", `query parameter "q" of GET /x is declared twice`, routeInput(inputHandler[struct {
			A string `query:"q"`
			B string `query:"q"`
		}])},
		{"header declared twice", `header parameter "X-Token" of GET /x is declared twice`, routeInput(inputHandler[struct {
			A string `header:"x-token"`
			B string `header:"X-Token"`
		}])},
		{"rule on the wrong type", "tag minLength is not valid", routeBody(bodyHandler[struct {
			N int `json:"n" minLength:"1"`
		}])},
		{"invalid default", `invalid default "many"`, routeInput(inputHandler[struct {
			N int `query:"n" default:"many"`
		}])},
		{"required on a body field", "the required tag is not supported", routeBody(bodyHandler[struct {
			N string `json:"n" required:"true"`
		}])},
		{"required on a parameter", "the required tag is not supported", routeInput(inputHandler[struct {
			N string `query:"n" required:"true"`
		}])},
		{"json string option", `the json ",string" option is not supported`, routeBody(bodyHandler[struct {
			N int `json:"n,string"`
		}])},
		{"operation ID taken", `its operation ID "getUserGroups", made from the method and the path, is already the one of GET /user-groups`, func(api *API) {
			api.Route(http.MethodGet, "/user-groups", getThing)
			api.Route(http.MethodGet, "/user_groups", getThing)
		}},
		{"method missing", "Route needs a method and a path", func(api *API) {
			api.Route("", "/x", noop)
		}},
		{"nil handler", "Route got a nil handler", func(api *API) {
			api.Route(http.MethodGet, "/x", (func(context.Context, struct{}) (struct{}, error))(nil))
		}},
		{"method outside the list", `PURGE /x: unsupported method "PURGE": use GET, HEAD, POST, PUT, PATCH, DELETE, QUERY or OPTIONS`, func(api *API) {
			api.Route("PURGE", "/x", noop)
		}},
		{"lower-case method", `unsupported method "get"`, func(api *API) {
			api.Route("get", "/x", noop)
		}},
		{"input that is not a struct", "the handler's input and output must be structs", func(api *API) {
			api.Route(http.MethodGet, "/x", getX5)
		}},
		{"embedded pointer", "embed the struct by value", routeBody(bodyHandler[struct{ *Embedded }])},
		{"duplicate JSON property", `duplicate JSON property "e"`, func(*API) {
			fieldsOf(reflect.StructOf([]reflect.StructField{
				{Name: "A", Type: reflect.TypeFor[int](), Tag: `json:"e"`},
				{Name: "B", Type: reflect.TypeFor[int](), Tag: `json:"e"`},
			}))
		}},
		{"explode option", `unknown option "explode"`, routeInput(inputHandler[struct {
			Q []string `query:"q,explode"`
		}])},
		{"JSON list default", "list values are comma-separated", routeBody(bodyHandler[struct {
			L []string `json:"l,omitempty" default:"[\"a\"]"`
		}])},
		{"schema name used twice", `schema name "item" is used by both`, func(api *API) {
			{
				type item struct {
					A int `json:"a"`
				}
				routeBody(bodyHandler[struct {
					I item `json:"i"`
				}])(api)
			}
			api.Route(http.MethodGet, "/b", getB)
		}},
		{"readOnly", "the readOnly tag is not supported (query parameter", routeInput(inputHandler[struct {
			Q string `query:"q" readOnly:"true"`
		}])},
		{"parameter tag in a body", "the json tag has no effect on query parameter", routeBody(bodyHandler[struct {
			Q string `json:"q" query:"q"`
		}])},
		{"untagged input field", "needs a tag that says where it goes", routeBody(bodyHandler[struct{ N int }])},
		{"untagged output field", "needs a tag that says where it goes", routeOutput(outputHandler[struct{ N int }])},
		{"json tag without a name", "needs a tag that says where it goes", routeBody(bodyHandler[struct {
			N int `json:",omitempty"`
		}])},
		{"untagged nested field", "needs a tag that says where it goes", routeBody(bodyHandler[struct {
			P struct{ N int } `json:"p"`
		}])},
		{"foreign tag", `unknown tag "db"`, routeBody(bodyHandler[struct {
			N int `json:"n" db:"n"`
		}])},
		{"path wildcard without a field", `the input has no field tagged path:"id"`, func(api *API) {
			api.Route(http.MethodGet, "/x/{id}", noop)
		}},
		{"Config without a Title", "Config needs a Title and a Version", func(*API) { New(Config{Version: "1"}) }},
		{"Config without a Version", "Config needs a Title and a Version", func(*API) { New(Config{Title: "T"}) }},
		{"negative MaxBody", "Config.MaxBody must be positive", func(*API) { New(Config{Title: "T", Version: "1", MaxBody: -1}) }},
		{"writeOnly", "the writeOnly tag is not supported", routeBody(bodyHandler[struct {
			S string `json:"s" writeOnly:"true"`
		}])},
		{"typo of an unsupported tag", "the readOnly tag is not supported", routeBody(bodyHandler[struct {
			S string `json:"s" readonly:"true"`
		}])},
		{"rule on a response header", "the pattern tag has no effect on", routeOutput(outputHandler[struct {
			ETag string `header:"ETag" pattern:"^a"`
		}])},
		{"unexported response header", "is the unexported field loc", routeOutput(outputHandler[struct {
			loc string `header:"Location"`
		}])},
		{"query tag in a response, through an embed with json options", "the query tag has no effect on", routeOutput(outputHandler[struct {
			pagination `json:",omitempty"`
		}])},
		{"rule on an ignored field", "the minLength tag has no effect on", routeBody(bodyHandler[struct {
			S string `json:"-" minLength:"1"`
		}])},
		{"recursive type without a struct", "recursive without a struct", func(api *API) {
			type tree map[string][]tree
			routeBody(bodyHandler[struct {
				T tree `json:"t" maxProperties:"1"`
			}])(api)
		}},
		{"schema name OpenAPI rejects", "is not valid in OpenAPI", func(api *API) {
			type café struct {
				N int `json:"n"`
			}
			routeBody(bodyHandler[café])(api)
		}},
		{"success status outside 200-399", "the success status must be between 200 and 399", func(api *API) {
			api.Route(http.MethodGet, "/x", noop).Status(404)
		}},
		{"error code with spaces", `Error code "no such note" is not camelCase`, func(api *API) {
			api.Errors(Error(404, "no such note"))
		}},
		{"error code in PascalCase", `Error code "NoteNotFound" is not camelCase`, func(api *API) {
			api.Errors(Error(404, "NoteNotFound"))
		}},
		{"empty error code", `Error code "" is not camelCase`, func(api *API) {
			api.Errors(Error(404, ""))
		}},
		{"error status outside 400-599", "Error needs a status between 400 and 599", func(api *API) {
			api.Route(http.MethodGet, "/x", noop).Errors(Error(201, "created"))
		}},
		{"error not made by Error", "boom was not made by rally.Error", func(api *API) {
			api.Route(http.MethodGet, "/x", noop).Errors(errors.New("boom"))
		}},
		{"group error not made by Error", "<nil> was not made by rally.Error", func(api *API) {
			api.Errors(nil)
		}},
		{"default status without a body", "a 204 response has no body", func(api *API) {
			api.Route(http.MethodGet, "/x", getX6).Status(204)
		}},
		{"Use after a route", "call Use before adding routes to the group", func(api *API) {
			api.Route(http.MethodGet, "/x", noop)
			api.Use(func(h http.Handler) http.Handler { return h })
		}},
		{"Errors after a route of a subgroup", "call Errors before adding routes to the group", func(api *API) {
			api.Group().Group().Route(http.MethodGet, "/x", noop)
			api.Errors(Error(404, "x"))
		}},
		{"nil middleware", "Use got a nil middleware", func(api *API) {
			api.Use(nil)
		}},
		{"nil route middleware", "GET /x: Use got a nil middleware", func(api *API) {
			api.Route(http.MethodGet, "/x", noop).Use(nil)
		}},
		{"auth tag", "the auth tag is not supported", routeInput(inputHandler[struct {
			U string `auth:"bearer"`
		}])},
		{"unexported parameter", "is the unexported field limit", routeInput(inputHandler[struct {
			limit int `query:"limit"`
		}])},
		{"embedded pointer with parameters", "embed the struct by value", routeInput(inputHandler[struct{ *pagination }])},
		{"NaN bound", "expected a JSON number", routeBody(bodyHandler[struct {
			F float64 `json:"f" maximum:"NaN"`
		}])},
		{"infinite enum", `invalid enum value "Inf"`, routeBody(bodyHandler[struct {
			F float64 `json:"f" enum:"1,Inf"`
		}])},
		{"minimum above maximum", "contradict each other", routeBody(bodyHandler[struct {
			N int `json:"n" minimum:"10" maximum:"1"`
		}])},
		{"minimum above the type", "contradict each other or its type", routeInput(inputHandler[struct {
			N int8 `query:"n" minimum:"200"`
		}])},
		{"minLength above maxLength", "contradict each other", routeBody(bodyHandler[struct {
			S string `json:"s" minLength:"5" maxLength:"2"`
		}])},
		{"minItems above maxItems", "contradict each other", routeBody(bodyHandler[struct {
			L []int `json:"l" minItems:"3" maxItems:"2"`
		}])},
		{"enum outside the type", "the enum value 300", routeBody(bodyHandler[struct {
			N int8 `json:"n" enum:"1,300"`
		}])},
		{"enum breaking another rule", "the enum value abc", routeBody(bodyHandler[struct {
			S string `json:"s" enum:"ab,abc" maxLength:"2"`
		}])},
		{"embedded text type", "give the embedded field a name", routeBody(bodyHandler[struct {
			textType
			Name string `json:"name"`
		}])},
		{"text map key", "map keys must be plain strings", routeBody(bodyHandler[struct {
			M map[textKey]int `json:"m"`
		}])},
		{"invalid header name", `"X Id" is not a valid header name`, routeInput(inputHandler[struct {
			H string `header:"X Id"`
		}])},
		{"Host header", "read Request.Host", routeInput(inputHandler[struct {
			H string `header:"host"`
		}])},
		{"response header declared twice", "is declared twice", routeOutput(outputHandler[struct {
			A string `header:"ETag"`
			B string `header:"etag"`
		}])},
		{"path ending with a slash", "matches every path below it", func(api *API) {
			api.Route(http.MethodGet, "/items/", noop)
		}},
		{"paths differing by parameter names", "differ only by parameter names", func(api *API) {
			api.Route(http.MethodGet, "/a/{id}", getItem)
			api.Route(http.MethodDelete, "/a/{name}", deleteByName)
		}},
		{"unbounded request list", "rally.listBody.Tags is a list in a request body without maxItems", routeBody(bodyHandler[listBody])},
		{"list of lists", "without maxItems", routeBody(bodyHandler[struct {
			L [][]int `json:"l" maxItems:"2"`
		}])},
		{"channel", "is not supported", routeBody(bodyHandler[struct {
			C chan int `json:"c"`
		}])},
		{"struct parameter", "unsupported type", routeInput(inputHandler[struct {
			S struct {
				X int `json:"x"`
			} `query:"s"`
		}])},
		{"default of the wrong type", "invalid default", routeBody(bodyHandler[struct {
			N int `json:"n" default:"x"`
		}])},
		{"default breaking a rule", "invalid default", routeBody(bodyHandler[struct {
			N int `json:"n" default:"0" minimum:"1"`
		}])},
		{"no unsigned integer between fractional bounds", "no value can pass them", routeBody(bodyHandler[struct {
			U uint8 `json:"u" minimum:"1.2" maximum:"1.8"`
		}])},
		{"response text type without MarshalText", "no MarshalText", routeOutput(outputHandler[struct {
			Body unmarshalOnly `json:"body"`
		}])},
		{"map of lists", "without maxItems", routeBody(bodyHandler[struct {
			M map[string][]int `json:"m" maxProperties:"2"`
		}])},
		{"rule in a response type", "only used in responses, where only enum is checked", routeOutput(outputHandler[struct {
			Body ruleBody `json:"body"`
		}])},
		{"example breaking a rule", "invalid example", routeBody(bodyHandler[struct {
			N int `json:"n" example:"0" minimum:"1"`
		}])},
		{"parameter example of the wrong type", `invalid example "x"`, routeInput(inputHandler[struct {
			N int `query:"n" example:"x"`
		}])},
		{"example on a struct", "example is not supported on", routeBody(bodyHandler[struct {
			S struct{} `json:"s" example:"x"`
		}])},
		{"default in an anonymous response body", "has no effect", routeOutput(outputHandler[struct {
			S string `json:"s,omitempty" default:"x"`
		}])},
		{"bound outside int64", "contradict each other or its type", routeBody(bodyHandler[struct {
			N int64 `json:"n" minimum:"1e19"`
		}])},
		{"bound outside float32", "contradict each other or its type", routeBody(bodyHandler[struct {
			F float32 `json:"f" maximum:"-1e39"`
		}])},
		{"string rule on a UUID", "tag maxLength is not valid", routeBody(bodyHandler[struct {
			ID uuid.UUID `json:"id" maxLength:"10"`
		}])},
		{"enum value a text type rejects", "the enum value nope", routeBody(bodyHandler[struct {
			A netip.Addr `json:"a" enum:"10.0.0.1,nope"`
		}])},
		{"Transfer-Encoding header", "read Request.TransferEncoding", routeInput(inputHandler[struct {
			H string `header:"Transfer-Encoding"`
		}])},
		{"default status 205 with a body", "a 205 response has no body", func(api *API) {
			api.Route(http.MethodPost, "/x", postX3).Status(205)
		}},
		{"tag on an embedded struct", "the minimum tag has no effect on", routeInput(inputHandler[struct {
			pagination `minimum:"5"`
		}])},
		{"path without a leading slash", "the path must start with /", func(api *API) {
			api.Route(http.MethodGet, "api.example.com/x", noop)
		}},
		{"routes OpenAPI cannot tell apart", `its operation ID "getAByX", made from the method and the path, is already the one of GET /a/{x}`, func(api *API) {
			api.Route(http.MethodGet, "/a/{x}", one)
			api.Route(http.MethodGet, "/a/{x...}", rest)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				if v := recover(); v == nil || !strings.Contains(fmt.Sprint(v), c.want) {
					t.Errorf("panic %q, want it to contain %q", v, c.want)
				}
			}()
			c.register(newAPI())
		})
	}
}

type listBody struct {
	Tags []string `json:"tags"`
}

type ruleBody struct {
	S string `json:"s" maxLength:"3"`
}

type textKey string

func (k *textKey) UnmarshalText(b []byte) error { *k = textKey(b); return nil }

type textList []textList

func (l textList) MarshalText() ([]byte, error) { return nil, nil }

func (l *textList) UnmarshalText([]byte) error { return nil }

func TestRegistrationAccepts(t *testing.T) {
	api := newAPI()
	routeBody(bodyHandler[struct {
		L []textList          `json:"l" maxItems:"1"`
		M map[string]textList `json:"m" maxProperties:"1"`
	}])(api)
	routeInput(inputHandler[struct {
		ID prefixedID `query:"id"`
	}])(api)
	api.Route(http.MethodPut, "/shared", putShared)
}

type sharedFields struct {
	Stats struct {
		N int `json:"n" minimum:"0"`
	} `json:"stats"`
}

type sharedInput struct{ sharedFields }

type sharedOutput struct {
	ID int `json:"id"`
	sharedFields
}

type prefixedID struct{ uuid.UUID }

func (p prefixedID) MarshalText() ([]byte, error) { return []byte("id-" + p.String()), nil }

func (p *prefixedID) UnmarshalText(b []byte) error {
	return p.UUID.UnmarshalText(bytes.TrimPrefix(b, []byte("id-")))
}

type marshalOnly struct{ n int }

func (m marshalOnly) MarshalText() ([]byte, error) {
	return strconv.AppendInt(nil, int64(m.n), 10), nil
}

func TestFailedRegistrationIsNotCached(t *testing.T) {
	type unreadable struct {
		Name string      `json:"name"`
		M    marshalOnly `json:"m"`
		Last string      `json:"last"`
	}
	for attempt := range 2 {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("attempt %d: expected a panic", attempt)
				}
			}()
			routeBody(bodyHandler[unreadable])(newAPI())
		}()
	}
}

func postPById(ctx context.Context, in struct {
	ID int `path:"id"`
	body
}) (struct{}, error) {
	return struct{}{}, errors.New("boom")
}

func postB(ctx context.Context, in body) (struct{}, error) {
	return struct{}{}, nil
}

func bodyHandler[T any](ctx context.Context, in T) (struct{}, error) { return struct{}{}, nil }

func inputHandler[I any](ctx context.Context, in I) (struct{}, error) { return struct{}{}, nil }

func outputHandler[O any](ctx context.Context, in struct{}) (O, error) { var o O; return o, nil }

func getX5(context.Context, *int) (struct{}, error) { return struct{}{}, nil }

func getB(ctx context.Context, in struct{}) (struct {
	I item `json:"i"`
}, error) {
	return struct {
		I item `json:"i"`
	}{}, nil
}

func getX6(ctx context.Context, in struct{}) (sBody, error) {
	return sBody{}, nil
}

func postX3(ctx context.Context, in struct{}) (sBody, error) {
	return sBody{}, nil
}

func putShared(ctx context.Context, in sharedInput) (sharedOutput, error) {
	return sharedOutput{}, nil
}

type body struct {
	Name string `json:"name"`
	Note string `json:"note,omitempty"`
}

func postG(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil }

type sBody struct {
	S string `json:"s"`
}
