package rally_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"

	"github.com/r-witz/rally"
)

type NoteInput struct {
	Title    string `json:"title" minLength:"1" maxLength:"100" example:"Groceries"`
	Priority string `json:"priority,omitempty" enum:"low,normal,high" default:"normal" description:"Sort order in lists."`
}

type Note struct {
	ID int `json:"id"`
	NoteInput
}

type NoteID struct {
	ID int `path:"id" minimum:"1"`
}

type CreatedNote struct {
	Location string `header:"Location"`
	Note
}

var ErrNoteNotFound = rally.Error(404, "no such note")

type Notes struct {
	mu    sync.Mutex
	notes map[int]Note
}

func (s *Notes) CreateNote(ctx context.Context, in NoteInput) (CreatedNote, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := Note{ID: len(s.notes) + 1, NoteInput: in}
	s.notes[n.ID] = n
	return CreatedNote{fmt.Sprintf("/notes/%d", n.ID), n}, nil
}

func (s *Notes) GetNote(ctx context.Context, in NoteID) (Note, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.notes[in.ID]
	if !ok {
		return Note{}, fmt.Errorf("note %d: %w", in.ID, ErrNoteNotFound)
	}
	return n, nil
}

func call(h http.Handler, method, target, body string, headers ...string) {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	fmt.Println(w.Code, w.Header().Get("Location"), strings.TrimSpace(w.Body.String()))
}

// A small notes API: a validated request body, a 201 with a Location
// header, a path parameter and a 404.
func Example() {
	notes := &Notes{notes: map[int]Note{}}

	api := rally.New(rally.Config{Title: "Notes", Version: "1.0.0"})
	api.Route("POST", "/notes", notes.CreateNote)
	api.Route("GET", "/notes/{id}", notes.GetNote).Errors(ErrNoteNotFound)

	call(api, "POST", "/notes", `{"title":"Groceries"}`)
	call(api, "POST", "/notes", `{"title":"","color":"red"}`)
	call(api, "GET", "/notes/1", "")
	call(api, "GET", "/notes/2", "")
	// Output:
	// 201 /notes/1 {"id":1,"title":"Groceries","priority":"normal"}
	// 422  {"title":"Unprocessable Entity","status":422,"detail":"validation failed","errors":[{"detail":"expected length >= 1","code":"minLength","in":"body","pointer":"/title"},{"detail":"unexpected property","code":"additionalProperties","in":"body","pointer":"/color"}]}
	// 200  {"id":1,"title":"Groceries","priority":"normal"}
	// 404  {"title":"Not Found","status":404,"detail":"note 2: no such note"}
}

type User struct{ Name string }

func checkToken(ctx context.Context, token string) (User, error) {
	if token != "secret" {
		return User{}, errors.New("unknown token")
	}
	return User{Name: "Ada"}, nil
}

type Hello struct {
	Message string `json:"message"`
}

func SayHello(ctx context.Context, in struct {
	Me User `auth:"bearer"`
}) (Hello, error) {
	return Hello{"Hello, " + in.Me.Name}, nil
}

// Routes behind Bearer require a token; their handlers get the user it
// identifies.
func ExampleBearer() {
	api := rally.New(rally.Config{Title: "Hello", Version: "1.0.0"})
	private := api.Group().Use(rally.Bearer(checkToken))
	private.Route("GET", "/hello", SayHello)

	call(api, "GET", "/hello", "")
	call(api, "GET", "/hello", "", "Authorization", "Bearer secret")
	// Output:
	// 401  {"title":"Unauthorized","status":401,"detail":"missing bearer token"}
	// 200  {"message":"Hello, Ada"}
}

var ErrReadOnly = rally.Error(503, "the API is read-only for maintenance")

type Stats struct {
	Notes int `json:"notes"`
}

func GetStats(ctx context.Context, in struct{}) (Stats, error) { return Stats{42}, nil }

func ResetStats(ctx context.Context, in struct{}) (struct{}, error) { return struct{}{}, nil }

// A middleware answers in the API's error format with WriteError, and the
// group declares the error it sends.
func ExampleGroup_Use() {
	readOnly := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" {
				rally.WriteError(w, r, ErrReadOnly)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	api := rally.New(rally.Config{Title: "Admin", Version: "1.0.0"})
	admin := api.Group().Use(readOnly).Errors(ErrReadOnly)
	admin.Route("GET", "/admin/stats", GetStats)
	admin.Route("DELETE", "/admin/stats", ResetStats)

	call(api, "GET", "/admin/stats", "")
	call(api, "DELETE", "/admin/stats", "")
	// Output:
	// 200  {"notes":42}
	// 503  {"title":"Service Unavailable","status":503,"detail":"the API is read-only for maintenance"}
}
