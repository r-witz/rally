package rally

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestGenericSchemaNames(t *testing.T) {
	type page[T any] struct {
		Items []T `json:"items"`
	}
	if got := schemaName(reflect.TypeFor[page[time.Time]]()); got != "pageTime" {
		t.Errorf("got %q", got)
	}
	if got := pascal("list_notesRequest"); got != "ListNotesRequest" {
		t.Errorf("got %q", got)
	}
}

func TestRequestResponseSchemas(t *testing.T) {
	api := newAPI()
	api.Group().Route(http.MethodPost, "/pets", postPets).Status(http.StatusCreated)
	if w := do(api, http.MethodPost, "/pets", `{"name":"Rex","secret":"s","owner":null}`); w.Code != http.StatusCreated || w.Body.String() != `{"id":"1","name":"Rex","status":"available","owner":null,"stats":{"visits":0}}` {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
	if w := do(api, http.MethodPost, "/pets", `{"id":"9","name":"Rex","secret":"s","owner":null}`); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("a request field missing from the request type must be rejected: %d %s", w.Code, w.Body.String())
	}
	if got := slices.Sorted(maps.Keys(api.core.registry.schemas)); !slices.Equal(got, []string{"ErrorDetail", "Problem", "owner", "ownerInput", "pet", "petInput"}) {
		t.Errorf("components %v", got)
	}
	want := map[string]string{
		"petInput": `{"type":"object","additionalProperties":false,"required":["name","secret","owner"],"properties":{` +
			`"name":{"type":"string","minLength":1},"status":{"type":"string","default":"available"},"tags":{"type":"array","items":{"type":"string"},"maxItems":10},` +
			`"secret":{"type":"string"},"owner":{"anyOf":[{"$ref":"#/components/schemas/ownerInput"},{"type":"null"}]}}}`,
		"pet": `{"type":"object","additionalProperties":false,"required":["id","name","owner","stats"],"properties":{` +
			`"id":{"type":"string"},"name":{"type":"string"},"status":{"type":"string"},"tags":{"type":"array","items":{"type":"string"}},` +
			`"owner":{"anyOf":[{"$ref":"#/components/schemas/owner"},{"type":"null"}]},"parent":{"$ref":"#/components/schemas/pet"},` +
			`"stats":{"type":"object","additionalProperties":false,"required":["visits"],"properties":{"visits":{"type":"integer","format":"int64","minimum":-9223372036854775808,"maximum":9223372036854775807}}}}}`,
	}
	for name, w := range want {
		b, err := json.Marshal(api.core.registry.schemas[name])
		if err != nil || string(b) != w {
			t.Errorf("%s:\n got %s\nwant %s", name, b, w)
		}
	}
}

func TestIntegerBounds(t *testing.T) {
	r := newRegistry()
	r.input = true
	r.schema(reflect.TypeFor[struct {
		I8  int8   `json:"i8"`
		I32 int32  `json:"i32"`
		U16 uint16 `json:"u16"`
		U32 uint32 `json:"u32"`
		U64 uint64 `json:"u64"`
		Lim int8   `json:"lim" minimum:"-500" maximum:"10"`
	}](), "Ints")
	b, _ := json.Marshal(&schema{Properties: r.schemas["Ints"].Properties})
	want := `{"properties":{"i8":{"type":"integer","format":"int32","minimum":-128,"maximum":127},` +
		`"i32":{"type":"integer","format":"int32","minimum":-2147483648,"maximum":2147483647},` +
		`"u16":{"type":"integer","format":"int32","minimum":0,"maximum":65535},` +
		`"u32":{"type":"integer","format":"int64","minimum":0,"maximum":4294967295},` +
		`"u64":{"type":"integer","minimum":0,"maximum":18446744073709551615},` +
		`"lim":{"type":"integer","format":"int32","minimum":-128,"maximum":10}}}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

func TestOneDirectionPerType(t *testing.T) {
	panicOf := func(register func(api *API)) (msg string) {
		defer func() {
			if r := recover(); r != nil {
				msg = fmt.Sprint(r)
			}
		}()
		register(newAPI())
		return ""
	}
	request := func(api *API, path string) {
		api.Group().Route(http.MethodPost, path, postSignup)
	}
	response := func(api *API, path string) {
		api.Group().Route(http.MethodPost, path, postUsers)
	}
	for name, c := range map[string]struct {
		register func(api *API)
		want     string
	}{
		"same body": {func(api *API) {
			api.Group().Route(http.MethodPut, "/users", putUsers)
		}, "rally.user is used in the request body of PUT /users and in the response body of PUT /users: requests and responses need their own types"},
		"nested type": {func(api *API) {
			request(api, "/signup")
			response(api, "/list")
		}, "rally.address is used in the request body of POST /signup and in the response body of POST /list"},
		"struct field of an embedded struct": {func(api *API) {
			api.Group().Route(http.MethodPost, "/a", postA)
		}, "rally.address is used in the request body of POST /a and in the response body of POST /a"},
		"self reference": {func(api *API) {
			api.Group().Route(http.MethodPost, "/a", postA2)
			api.Group().Route(http.MethodGet, "/b", getB2)
		}, "rally.node is used in the request body of POST /a and in the response body of GET /b"},
		"groups": {func(api *API) {
			request(api, "/signup")
			api.Group().Route(http.MethodPost, "/list", postList)
		}, "rally.address is used in the request body of POST /signup and in the response body of POST /list"},
		"default in a response": {func(api *API) {
			api.Group().Route(http.MethodGet, "/x", getX7)
		}, "the default of rally.withDefault.Lang has no effect: rally.withDefault is only used in responses"},
	} {
		if got := panicOf(c.register); !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
	got := panicOf(func(api *API) {
		_ = panicOf(func(*API) {
			api.Group().Route(http.MethodPost, "/bad", postBad)
		})
		response(api, "/list")
	})
	if got != "" {
		t.Errorf("a failed registration must not claim its types: %s", got)
	}
}

func postPets(ctx context.Context, in petInput) (pet, error) {
	return pet{ID: "1", petFields: in.petFields}, nil
}

func putUsers(ctx context.Context, in user) (user, error) {
	return user{}, nil
}

func postA(ctx context.Context, in struct{ shared }) (struct {
	ID int `json:"id"`
	shared
}, error) {
	return struct {
		ID int `json:"id"`
		shared
	}{}, nil
}

func postA2(ctx context.Context, in node) (struct{}, error) {
	return struct{}{}, nil
}

func getB2(ctx context.Context, in struct{}) (struct {
	Nodes []node `json:"nodes"`
}, error) {
	return struct {
		Nodes []node `json:"nodes"`
	}{}, nil
}

func postList(ctx context.Context, in struct{}) (struct {
	Users []user `json:"users"`
}, error) {
	return struct {
		Users []user `json:"users"`
	}{}, nil
}

func getX7(ctx context.Context, in struct{}) (withDefault, error) {
	return withDefault{}, nil
}

func postBad(ctx context.Context, in signup) (struct {
	Users []user `json:"users" maxItems:"1"`
}, error) {
	return struct {
		Users []user `json:"users" maxItems:"1"`
	}{}, nil
}

type petInput struct {
	petFields
	Secret string      `json:"secret"`
	Owner  *ownerInput `json:"owner"`
}

type pet struct {
	ID string `json:"id"`
	petFields
	Owner  *owner `json:"owner"`
	Parent *pet   `json:"parent,omitempty"`
	Stats  struct {
		Visits int `json:"visits"`
	} `json:"stats"`
}

type user struct {
	ID   int      `json:"id"`
	Home *address `json:"home"`
}

type signup struct {
	Name string   `json:"name"`
	Home *address `json:"home"`
}

type withDefault struct {
	Lang string `json:"lang,omitempty" default:"fr"`
}

type shared struct {
	Name string   `json:"name"`
	Home *address `json:"home"`
}

type node struct {
	Next *node `json:"next"`
}

type petFields struct {
	Name   string   `json:"name" minLength:"1"`
	Status string   `json:"status,omitempty" default:"available"`
	Tags   []string `json:"tags,omitempty" maxItems:"10"`
}

type ownerInput struct {
	Name string `json:"name" minLength:"1"`
}

type owner struct {
	Name string `json:"name"`
}

type address struct {
	City string `json:"city"`
}

func postSignup(context.Context, signup) (struct{}, error) { return struct{}{}, nil }

type userList struct {
	Users []user `json:"users"`
}

func postUsers(context.Context, struct{}) (userList, error) { return userList{}, nil }
