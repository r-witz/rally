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
	api.Group().Route(http.MethodPost, "/p/{id}", postPById).Errors(Error(404, "noP"))
	api.Group().Route(http.MethodPost, "/b", handle[body, struct{}])
	api.Group().Route(http.MethodPost, "/n", noop).Errors(Error(422, "badN"), Error(422, "worseN"))
	api.Group().Route(http.MethodPost, "/g", noop)
	for path, want := range map[string][]string{
		"/p/{id}": {"204", "400", "404", "413", "415", "422", "500"},
		"/b":      {"204", "400", "413", "415", "422", "500"},
		"/n":      {"204", "400", "422", "500"},
		"/g":      {"204", "400", "500"},
	} {
		responses := api.core.doc.Paths[path]["post"].Responses
		if got := slices.Sorted(maps.Keys(responses)); !slices.Equal(got, want) {
			t.Errorf("%s: responses %v, want %v", path, got, want)
		}
		if r := responses["500"]; r.Description != "Internal Server Error: internalError" || r.Content["application/problem+json"].Schema.Ref != schemaRefPrefix+"Problem" {
			t.Errorf("%s 500: %+v", path, r)
		}
	}
	if d := api.core.doc.Paths["/n"]["post"].Responses["422"].Description; d != "Unprocessable Entity: badN, worseN" {
		t.Errorf("422 description %q", d)
	}
	mux := api
	for _, c := range []struct {
		code             int
		target, body, ct string
	}{
		{400, "/p/x", `{"name":"a"}`, ""},
		{413, "/p/1", `{"name":"` + strings.Repeat("a", 40) + `"}`, ""},
		{422, "/p/1", `{}`, ""},
		{500, "/p/1", `{"name":"a"}`, ""},
		{400, "/b", `{"name":`, ""},
		{400, "/b", ``, ""},
		{413, "/b", `{"name":"` + strings.Repeat("a", 40) + `"}`, ""},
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

func routeBody[T any](api *API) { api.Group().Route(http.MethodPost, "/x", handle[T, struct{}]) }

func routeInput[I any](api *API) { api.Group().Route(http.MethodGet, "/x", handle[I, struct{}]) }

func routeOutput[O any](api *API) { api.Group().Route(http.MethodGet, "/x", handle[struct{}, O]) }

type unmarshalOnly struct{ a, b int }

func (u *unmarshalOnly) UnmarshalText([]byte) error { return nil }

func TestRegistrationPanics(t *testing.T) {
	for _, c := range []struct {
		name, want string
		register   func(api *API)
	}{
		{"multipleOf of 0", "expected a number greater than 0", routeBody[struct {
			N int `json:"n" multipleOf:"0"`
		}]},
		{"multipleOf above the type", "the multipleOf tag 200 of", routeBody[struct {
			N int8 `json:"n" multipleOf:"200"`
		}]},
		{"multipleOf with a huge exponent", "leaves only 0 in its type", routeInput[struct {
			N uint64 `query:"n" multipleOf:"1e99999999999999999999"`
		}]},
		{"fractional multipleOf leaving only 0", "leaves only 0 in its type", routeBody[struct {
			N int `json:"n" multipleOf:"0.123456789012345678901"`
		}]},
		{"no integer between exclusive bounds", "no value can pass them", routeBody[struct {
			N int `json:"n" exclusiveMinimum:"1" exclusiveMaximum:"2"`
		}]},
		{"exclusive bounds equal", "no value can pass them", routeBody[struct {
			F float64 `json:"f" exclusiveMinimum:"1" maximum:"1"`
		}]},
		{"enum at an exclusive maximum", "does not pass its other rules", routeBody[struct {
			N int `json:"n" exclusiveMaximum:"3" enum:"2,3"`
		}]},
		{"map without maxProperties", "without maxProperties", routeBody[struct {
			M map[string]int `json:"m"`
		}]},
		{"tag on a blank field", "the additionalProperties tag is not supported", routeBody[struct {
			_ struct{} `additionalProperties:"true"`
		}]},
		{"maxProperties on a number", "tag maxProperties is not valid", routeBody[struct {
			N int `json:"n" maxProperties:"2"`
		}]},
		{"minProperties above maxProperties", "no value can pass them", routeBody[struct {
			M map[string]int `json:"m" minProperties:"3" maxProperties:"2"`
		}]},
		{"cookie list", "only query parameters can be lists", routeInput[struct {
			S []string `cookie:"s"`
		}]},
		{"invalid cookie name", `"a=b" is not a valid cookie name`, routeInput[struct {
			S string `cookie:"a=b"`
		}]},
		{"Cookie header", "read each cookie with a cookie parameter", routeInput[struct {
			H string `header:"cookie"`
		}]},
		{"cookie tag on a body field", "the json tag has no effect on cookie parameter", routeBody[struct {
			S string `json:"s" cookie:"s"`
		}]},
		{"Set-Cookie as a string", "must be a []*http.Cookie", routeOutput[struct {
			C string `header:"Set-Cookie"`
		}]},
		{"Set-Cookie declared twice", "is declared twice", routeOutput[struct {
			A []*http.Cookie `header:"Set-Cookie"`
			B []*http.Cookie `header:"set-cookie"`
		}]},
		{"cookies in another header", "must be a string", routeOutput[struct {
			C []*http.Cookie `header:"X-Cookies"`
		}]},
		{"pattern on a time", "tag pattern is not valid", routeBody[struct {
			T time.Time `json:"t" pattern:"^2"`
		}]},
		{"enum on a time parameter", "tag enum is not valid", routeInput[struct {
			T time.Time `query:"t" enum:"x"`
		}]},
		{"interface", "interface types", routeBody[struct {
			A any `json:"a"`
		}]},
		{"bytes", "base64", routeBody[struct {
			B []byte `json:"b"`
		}]},
		{"array", "use a slice", routeBody[struct {
			A [2]int `json:"a"`
		}]},
		{"custom JSON", "custom JSON methods", routeBody[struct {
			R json.RawMessage `json:"r"`
		}]},
		{"map key", "map keys must be strings", routeBody[struct {
			M map[int]string `json:"m"`
		}]},
		{"pointer to pointer", "pointers to pointers", routeBody[struct {
			P **int `json:"p"`
		}]},
		{"default on an object", "default is not supported", routeBody[struct {
			S struct{ A int } `json:"s,omitempty" default:"{}"`
		}]},
		{"lookahead in a pattern", "(?: is the only supported group", routeBody[struct {
			S string `json:"s" pattern:"^(?=.*[0-9]).+$"`
		}]},
		{"backreference in a pattern", "backreferences are not supported", routeBody[struct {
			S string `json:"s" pattern:"^(a|b)\\1$"`
		}]},
		{"Unicode property that is not a category or a script", "unsupported Unicode property Emoji", routeBody[struct {
			S string `json:"s" pattern:"^\\p{Emoji}$"`
		}]},
		{"typo in a parameter tag", "the qeury tag is not supported", routeBody[struct {
			Limit int `qeury:"limit"`
		}]},
		{"body in a GET", "is tagged json, so it is in the request body, which GET requests do not have", routeInput[struct {
			Limit int `json:"limit"`
		}]},
		{"parameter tag in a nested type", "whose parameter and header tags only work on a handler's input or output", routeBody[struct {
			P pagination `json:"p"`
		}]},
		{"parameter tag in a response", "the query tag has no effect on", routeOutput[struct {
			pagination
		}]},
		{"parameter not in the path", "is not in the path", routeInput[struct {
			ID string `path:"id"`
		}]},
		{"parameter declared twice", `query parameter "q" of GET /x is declared twice`, routeInput[struct {
			A string `query:"q"`
			B string `query:"q"`
		}]},
		{"header declared twice", `header parameter "X-Token" of GET /x is declared twice`, routeInput[struct {
			A string `header:"x-token"`
			B string `header:"X-Token"`
		}]},
		{"rule on the wrong type", "tag minLength is not valid", routeBody[struct {
			N int `json:"n" minLength:"1"`
		}]},
		{"invalid default", `invalid default "many"`, routeInput[struct {
			N int `query:"n" default:"many"`
		}]},
		{"json string option", `the json ",string" option is not supported`, routeBody[struct {
			N int `json:"n,string"`
		}]},
		{"operation ID taken", `its operation ID "getUserGroups", made from the method and the path, is already the one of GET /user-groups`, func(api *API) {
			api.Group().Route(http.MethodGet, "/user-groups", noop)
			api.Group().Route(http.MethodGet, "/user_groups", noop)
		}},
		{"nil handler", "Route got a nil handler", func(api *API) {
			api.Group().Route(http.MethodGet, "/x", (func(context.Context, struct{}) (struct{}, error))(nil))
		}},
		{"method outside the list", `PURGE /x: unsupported method "PURGE": use one of GET, HEAD, POST, PUT, PATCH, DELETE, QUERY, OPTIONS`, func(api *API) {
			api.Group().Route("PURGE", "/x", noop)
		}},
		{"lower-case method", `unsupported method "get"`, func(api *API) {
			api.Group().Route("get", "/x", noop)
		}},
		{"input that is not a struct", "the handler's input and output must be structs", func(api *API) {
			api.Group().Route(http.MethodGet, "/x", handle[*int, struct{}])
		}},
		{"embedded pointer", "embed the struct by value", routeBody[struct{ *Embedded }]},
		{"duplicate JSON property", `JSON property "e" is declared twice`, func(*API) {
			fieldsOf(reflect.StructOf([]reflect.StructField{
				{Name: "A", Type: reflect.TypeFor[int](), Tag: `json:"e"`},
				{Name: "B", Type: reflect.TypeFor[int](), Tag: `json:"e"`},
			}))
		}},
		{"explode option", `unknown option "explode"`, routeInput[struct {
			Q []string `query:"q,explode"`
		}]},
		{"JSON list default", "list values are comma-separated", routeBody[struct {
			L []string `json:"l,omitempty" default:"[\"a\"]"`
		}]},
		{"schema name used twice", `schema name "item" is used by both`, func(api *API) {
			{
				type item struct {
					A int `json:"a"`
				}
				routeBody[struct {
					I item `json:"i"`
				}](api)
			}
			routeOutput[struct {
				I item `json:"i"`
			}](api)
		}},
		{"readOnly", "the readOnly tag is not supported (query parameter", routeInput[struct {
			Q string `query:"q" readOnly:"true"`
		}]},
		{"untagged input field", "needs a tag that says where it goes", routeBody[struct{ N int }]},
		{"untagged output field", "needs a tag that says where it goes", routeOutput[struct{ N int }]},
		{"json tag without a name", "needs a tag that says where it goes", routeBody[struct {
			N int `json:",omitempty"`
		}]},
		{"untagged nested field", "needs a tag that says where it goes", routeBody[struct {
			P struct{ N int } `json:"p"`
		}]},
		{"foreign tag", "the db tag is not supported", routeBody[struct {
			N int `json:"n" db:"n"`
		}]},
		{"path wildcard without a field", `the input has no field tagged path:"id"`, func(api *API) {
			api.Group().Route(http.MethodGet, "/x/{id}", noop)
		}},
		{"Config without a Title", "Config needs a Title and a Version", func(*API) { New(Config{Version: "1"}) }},
		{"Config without a Version", "Config needs a Title and a Version", func(*API) { New(Config{Title: "T"}) }},
		{"negative MaxBody", "Config.MaxBody must be positive", func(*API) { New(Config{Title: "T", Version: "1", MaxBody: -1}) }},
		{"rule on a response header", "the pattern tag has no effect on", routeOutput[struct {
			ETag string `header:"ETag" pattern:"^a"`
		}]},
		{"unexported response header", "is the unexported field loc", routeOutput[struct {
			loc string `header:"Location"`
		}]},
		{"rule on an ignored field", "the minLength tag has no effect on", routeBody[struct {
			S string `json:"-" minLength:"1"`
		}]},
		{"recursive type without a struct", "recursive without a struct", func(api *API) {
			type tree map[string][]tree
			routeBody[struct {
				T tree `json:"t" maxProperties:"1"`
			}](api)
		}},
		{"schema name OpenAPI rejects", "is not valid in OpenAPI", func(api *API) {
			type café struct {
				N int `json:"n"`
			}
			routeBody[café](api)
		}},
		{"success status outside 200-399", "the success status must be between 200 and 399", func(api *API) {
			api.Group().Route(http.MethodGet, "/x", noop).Status(404)
		}},
		{"error code with spaces", `Error code "no such note" is not camelCase`, func(api *API) {
			api.Group().Errors(Error(404, "no such note"))
		}},
		{"error code in PascalCase", `Error code "NoteNotFound" is not camelCase`, func(api *API) {
			api.Group().Errors(Error(404, "NoteNotFound"))
		}},
		{"empty error code", `Error code "" is not camelCase`, func(api *API) {
			api.Group().Errors(Error(404, ""))
		}},
		{"error status outside 400-599", "Error needs a status between 400 and 599", func(api *API) {
			api.Group().Route(http.MethodGet, "/x", noop).Errors(Error(201, "created"))
		}},
		{"error not made by Error", "boom was not made by rally.Error", func(api *API) {
			api.Group().Route(http.MethodGet, "/x", noop).Errors(errors.New("boom"))
		}},
		{"group error not made by Error", "<nil> was not made by rally.Error", func(api *API) {
			api.Group().Errors(nil)
		}},
		{"default status without a body", "a 204 response has no body", func(api *API) {
			api.Group().Route(http.MethodGet, "/x", handle[struct{}, sBody]).Status(204)
		}},
		{"Errors after a route", "call Errors before adding routes", func(api *API) {
			g := api.Group()
			g.Route(http.MethodGet, "/x", noop)
			g.Errors(Error(404, "x"))
		}},
		{"Errors after a route of a subgroup", "call Errors before adding routes", func(api *API) {
			g := api.Group()
			g.Group().Route(http.MethodGet, "/x", noop)
			g.Errors(Error(404, "x"))
		}},
		{"unexported parameter", "is the unexported field limit", routeInput[struct {
			limit int `query:"limit"`
		}]},
		{"NaN bound", "expected a JSON number", routeBody[struct {
			F float64 `json:"f" maximum:"NaN"`
		}]},
		{"infinite enum", `invalid enum value "Inf"`, routeBody[struct {
			F float64 `json:"f" enum:"1,Inf"`
		}]},
		{"minimum above the type", "contradict each other or its type", routeInput[struct {
			N int8 `query:"n" minimum:"200"`
		}]},
		{"minLength above maxLength", "contradict each other", routeBody[struct {
			S string `json:"s" minLength:"5" maxLength:"2"`
		}]},
		{"minItems above maxItems", "contradict each other", routeBody[struct {
			L []int `json:"l" minItems:"3" maxItems:"2"`
		}]},
		{"enum outside the type", "the enum value 300", routeBody[struct {
			N int8 `json:"n" enum:"1,300"`
		}]},
		{"embedded text type", "give the embedded field a name", routeBody[struct {
			textType
			Name string `json:"name"`
		}]},
		{"text map key", "map keys must be plain strings", routeBody[struct {
			M map[textKey]int `json:"m"`
		}]},
		{"invalid header name", `"X Id" is not a valid header name`, routeInput[struct {
			H string `header:"X Id"`
		}]},
		{"Host header", "into Request.Host, which rally does not read", routeInput[struct {
			H string `header:"host"`
		}]},
		{"response header declared twice", "is declared twice", routeOutput[struct {
			A string `header:"ETag"`
			B string `header:"etag"`
		}]},
		{"path ending with a slash", "matches every path below it", func(api *API) {
			api.Group().Route(http.MethodGet, "/items/", noop)
		}},
		{"paths differing by parameter names", "differ only by parameter names", func(api *API) {
			api.Group().Route(http.MethodGet, "/a/{id}", getItem)
			api.Group().Route(http.MethodDelete, "/a/{name}", handle[struct {
				Name string `path:"name"`
			}, struct{}])
		}},
		{"unbounded request list", "rally.listBody.Tags is a list in a request body without maxItems", routeBody[listBody]},
		{"channel", "is not supported", routeBody[struct {
			C chan int `json:"c"`
		}]},
		{"struct parameter", "unsupported type", routeInput[struct {
			S struct {
				X int `json:"x"`
			} `query:"s"`
		}]},
		{"default of the wrong type", "invalid default", routeBody[struct {
			N int `json:"n" default:"x"`
		}]},
		{"no unsigned integer between fractional bounds", "no value can pass them", routeBody[struct {
			U uint8 `json:"u" minimum:"1.2" maximum:"1.8"`
		}]},
		{"response text type without MarshalText", "no MarshalText", routeOutput[struct {
			Body unmarshalOnly `json:"body"`
		}]},
		{"map of lists", "without maxItems", routeBody[struct {
			M map[string][]int `json:"m" maxProperties:"2"`
		}]},
		{"rule in a response type", "only used in responses, where only enum is checked", routeOutput[struct {
			Body ruleBody `json:"body"`
		}]},
		{"example breaking a rule", "invalid example", routeBody[struct {
			N int `json:"n" example:"0" minimum:"1"`
		}]},
		{"parameter example of the wrong type", `invalid example "x"`, routeInput[struct {
			N int `query:"n" example:"x"`
		}]},
		{"example on a struct", "example is not supported on", routeBody[struct {
			S struct{} `json:"s" example:"x"`
		}]},
		{"default in an anonymous response body", "has no effect", routeOutput[struct {
			S string `json:"s,omitempty" default:"x"`
		}]},
		{"bound outside float32", "contradict each other or its type", routeBody[struct {
			F float32 `json:"f" maximum:"-1e39"`
		}]},
		{"string rule on a UUID", "tag maxLength is not valid", routeBody[struct {
			ID uuid.UUID `json:"id" maxLength:"10"`
		}]},
		{"enum value a text type rejects", "the enum value nope", routeBody[struct {
			A netip.Addr `json:"a" enum:"10.0.0.1,nope"`
		}]},
		{"Transfer-Encoding header", "into Request.TransferEncoding", routeInput[struct {
			H string `header:"Transfer-Encoding"`
		}]},
		{"default status 205 with a body", "a 205 response has no body", func(api *API) {
			api.Group().Route(http.MethodPost, "/x", handle[struct{}, sBody]).Status(205)
		}},
		{"tag on an embedded struct", "the minimum tag has no effect on", routeInput[struct {
			pagination `minimum:"5"`
		}]},
		{"malformed tag", "malformed struct tag", func(*API) {
			checkTags("T.F", reflect.StructTag("json:\"s\" maxLength: \"5\""), fieldTags)
		}},
		{"unquoted tag value", "malformed struct tag", func(*API) {
			checkTags("T.F", reflect.StructTag("json:\"s\" maxLength:5"), fieldTags)
		}},
		{"option outside the json tag", "malformed struct tag", func(*API) {
			checkTags("T.F", reflect.StructTag("json:\"s\",omitempty"), fieldTags)
		}},
		{"unclosed tag value", "malformed struct tag", func(*API) {
			checkTags("T.F", reflect.StructTag("json:\"s\" maxLength:\"5"), fieldTags)
		}},
		{"tag written twice", "the maxLength tag is written twice", routeBody[struct {
			S string `json:"s" maxLength:"5" maxLength:"50"`
		}]},
		{"misspelled json option", "unknown json option \"omitempy\"", routeBody[struct {
			S string `json:"s,omitempy"`
		}]},
		{"json/v2 option", "unknown json option \"nocase\"", routeBody[struct {
			S string `json:"s,nocase"`
		}]},
		{"enum value with a space", "enum value \" b\" of", routeBody[struct {
			S string `json:"s" enum:"a, b"`
		}]},
		{"empty enum value", "enum value \"\" of", routeBody[struct {
			S string `json:"s" enum:"a,b,"`
		}]},
		{"enum value twice", "is listed twice", routeBody[struct {
			S string `json:"s" enum:"a,a"`
		}]},
		{"number enum value twice", "is listed twice", routeBody[struct {
			N int `json:"n" enum:"1,1.0"`
		}]},
		{"list default with a space", "list item \" b\" of", routeInput[struct {
			L []string `query:"l" default:"a, b"`
		}]},
		{"Content-Type response header", "rally or net/http sets it", routeOutput[struct {
			C string `header:"Content-Type"`
		}]},
		{"Content-Length response header", "rally or net/http sets it", routeOutput[struct {
			C string `header:"content-length"`
		}]},
		{"Trailer header parameter", "into Request.Trailer", routeInput[struct {
			H string `header:"Trailer"`
		}]},
		{"query parameter without a name", "needs a name", routeInput[struct {
			Q string `query:","`
		}]},
		{"shadowed embedded field", "JSON property \"a\" is declared twice in", func(*API) {
			fieldsOf(reflect.StructOf([]reflect.StructField{{Name: "ShadowA", Type: reflect.TypeFor[ShadowA](), Tag: "", Anonymous: true}, {Name: "A", Type: reflect.TypeFor[int](), Tag: "json:\"a\""}}))
		}},
		{"two embedded fields with one name", "JSON property \"a\" is declared twice in", func(*API) {
			fieldsOf(reflect.StructOf([]reflect.StructField{{Name: "ShadowA", Type: reflect.TypeFor[ShadowA](), Tag: "", Anonymous: true}, {Name: "ShadowB", Type: reflect.TypeFor[ShadowB](), Tag: "", Anonymous: true}}))
		}},
		{"optional int", "is optional (omitempty) but a int cannot say it is absent", routeBody[struct {
			N int `json:"n,omitempty"`
		}]},
		{"optional struct value", "is optional (omitzero) but a", routeBody[struct {
			S sBody `json:"s,omitzero"`
		}]},
		{"json.Number", "json.Number is not supported", routeBody[struct {
			N json.Number `json:"n"`
		}]},
		{"unexported json field", "is unexported, so its json tag has no effect", func(*API) {
			fieldsOf(reflect.StructOf([]reflect.StructField{{Name: "n", PkgPath: "rally", Type: reflect.TypeFor[int](), Tag: `json:"n"`}}))
		}},
		{"omitempty on a time in a response", "omitempty never omits a time.Time", routeOutput[struct {
			T time.Time `json:"t,omitempty"`
		}]},
		{"query list of pointers", "is a list of pointers", routeInput[struct {
			L []*int `query:"l" default:""`
		}]},
		{"enum not written as its type writes it", "is not how its type writes it", routeBody[struct {
			A netip.Addr `json:"a" enum:"2001:DB8::1"`
		}]},
		{"float32 enum it cannot hold", "is not how its type writes it", routeBody[struct {
			F float32 `json:"f" enum:"16777217"`
		}]},
		{"pattern without a table", "cells", routeBody[struct {
			S string `json:"s" pattern:"^(\\w+ ?){300}$"`
		}]},
		{"HEAD with a body", "a HEAD response has no body", func(api *API) {
			api.Group().Route(http.MethodHead, "/x", handle[struct{}, sBody])
		}},
		{"Error with a code of rally", "is sent by rally itself", func(*API) { _ = Error(404, "notFound") }},
		{"Error without a reason phrase", "has no standard reason phrase", func(*API) { _ = Error(499, "clientGone") }},
		{"minLength 0 on a text type", "minLength 0 has no effect on", routeBody[struct {
			A netip.Addr `json:"a" minLength:"0"`
		}]},
		{"empty list default item", "list item \"\" of", routeInput[struct {
			L []string `query:"l" default:"a,,b"`
		}]},
		{"trailing comma in json tag", "empty json option", routeBody[struct {
			A int `json:"a,"`
		}]},
		{"exclusive bound a float64 cannot hold", "is not a value its type can hold", routeBody[struct {
			F float64 `json:"f" exclusiveMaximum:"9007199254740993"`
		}]},
		{"path without a leading slash", "the path must start with /", func(api *API) {
			api.Group().Route(http.MethodGet, "api.example.com/x", noop)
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

type ShadowA struct {
	A int `json:"a" minimum:"1"`
}

type ShadowB struct {
	A int `json:"a"`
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
	routeBody[struct {
		L []textList          `json:"l" maxItems:"1"`
		M map[string]textList `json:"m" maxProperties:"1"`
	}](api)
	routeInput[struct {
		ID prefixedID `query:"id"`
	}](api)
	api.Group().Route(http.MethodPut, "/shared", handle[sharedInput, sharedOutput])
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
			routeBody[unreadable](newAPI())
		}()
	}
}

func postPById(ctx context.Context, in struct {
	ID int `path:"id"`
	body
}) (struct{}, error) {
	return struct{}{}, errors.New("boom")
}

type body struct {
	Name string  `json:"name"`
	Note *string `json:"note,omitempty"`
}

type sBody struct {
	S string `json:"s"`
}

func TestFailedRegistrationLeavesNoTrace(t *testing.T) {
	api := newAPI()
	g := api.Group()
	before := string(api.OpenAPI())
	func() {
		defer func() { _ = recover() }()
		g.Route(http.MethodPost, "/leftover", handle[leftoverIn, struct {
			C string `header:"Content-Type"`
		}])
	}()
	if after := string(api.OpenAPI()); after != before {
		t.Errorf("document changed: %s", after)
	}
	g.Errors(Error(http.StatusConflict, "taken"))
}

type leftoverIn struct {
	N int `json:"n"`
}

func TestFailedRegistrationKeepsEarlierRoutes(t *testing.T) {
	api := newAPI()
	g := api.Group()
	type kept struct {
		K int `json:"k"`
	}
	g.Route(http.MethodPost, "/kept", handle[kept, struct{}])
	func() {
		defer func() { _ = recover() }()
		g.Route(http.MethodPost, "/leftover", handle[leftoverIn, struct {
			C string `header:"Content-Type"`
		}])
	}()
	type leftoverIn struct {
		Other string `json:"other"`
	}
	g.Route(http.MethodPost, "/again", handle[leftoverIn, struct{}])
	doc := string(api.OpenAPI())
	if !strings.Contains(doc, `"kept":{`) || !strings.Contains(doc, `"other"`) {
		t.Errorf("schemas lost: %s", doc)
	}
}

func TestEmptyJSONOption(t *testing.T) {
	defer func() {
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "empty json option") {
			t.Errorf("panic %v", r)
		}
	}()
	routeBody[struct {
		A *int `json:"a,omitempty,"`
	}](newAPI())
}

func TestOmitEmptyOnResponseKinds(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodGet, "/o", returns(struct {
		B bool           `json:"b,omitempty"`
		I int8           `json:"i,omitempty"`
		F float64        `json:"f,omitempty"`
		S string         `json:"s,omitempty"`
		L []int          `json:"l,omitempty"`
		M map[string]int `json:"m,omitempty"`
		P *int           `json:"p,omitempty"`
	}{}, nil))
	if w := do(api, http.MethodGet, "/o", ""); w.Body.String() != "{}" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestFloat32Bounds(t *testing.T) {
	api := newAPI()
	routeBody[struct {
		F *float32    `json:"f,omitzero" exclusiveMaximum:"0.1"`
		G *float32    `json:"g,omitzero" exclusiveMaximum:"16777216"`
		E *float32    `json:"e,omitzero" enum:"1.5,16777216"`
		D *float64    `json:"d,omitzero"`
		P *prefixedID `json:"p,omitzero"`
	}](api)
	for body, want := range map[string]string{
		`{"f":0.1000000001}`:  "body/f: exclusiveMaximum",
		`{"f":0.09999999999}`: "body/f: exclusiveMaximum",
		`{"f":0.09}`:          "",
		`{"g":16777215}`:      "",
		`{"e":16777216}`:      "",
		`{"d":1e309}`:         "body/d: format",
		`{"p":""}`:            "body/p: minLength",
	} {
		got := problems(do(api, http.MethodPost, "/x", body))
		if want == "" && len(got) != 0 || want != "" && (len(got) != 1 || !strings.HasPrefix(got[0], want)) {
			t.Errorf("%s: %q, want %q", body, got, want)
		}
	}
}
