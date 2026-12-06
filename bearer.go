package rally

import (
	"context"
	"net/http"
	"reflect"
	"strings"
)

// Bearer returns a middleware that requires an Authorization header with a
// bearer token (RFC 6750) and gives it to check, which returns the user it
// identifies. A request without a token, or whose token check rejects, gets a
// 401; an error made by Error is sent as is (declare it in Errors). Handlers
// get the user in an input field of the same type tagged `auth:"bearer"`.
// The document lists the bearer scheme and the 401 on every route behind it.
// Put it on a group: api.Group().Use(rally.Bearer(check)).
func Bearer[U any](check func(ctx context.Context, token string) (U, error)) func(http.Handler) http.Handler {
	if check == nil {
		panic("rally: Bearer got a nil check")
	}
	return func(next http.Handler) http.Handler { return &bearer[U]{next: next, check: check} }
}

type userKey struct{}

type authenticator interface{ userType() reflect.Type }

func isAuthenticator(h http.Handler) bool {
	_, ok := h.(authenticator)
	return ok
}

type bearer[U any] struct {
	next  http.Handler
	check func(context.Context, string) (U, error)
}

func (b *bearer[U]) userType() reflect.Type { return reflect.TypeFor[U]() }

var (
	errMissingToken = &problem{Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized),
		Detail: "missing bearer token", header: http.Header{"Www-Authenticate": {"Bearer"}}}
	errInvalidToken = &problem{Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized),
		Detail: "invalid bearer token", header: http.Header{"Www-Authenticate": {`Bearer error="invalid_token"`}}}
)

func (b *bearer[U]) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, ok := bearerToken(r.Header["Authorization"])
	if !ok {
		writeProblem(w, errMissingToken)
		return
	}
	user, err := b.check(r.Context(), token)
	if err != nil {
		p := asProblem(err)
		if p == nil {
			p = errInvalidToken
		}
		writeProblem(w, p)
		return
	}
	b.next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey{}, user)))
}

func bearerToken(fields []string) (string, bool) {
	if len(fields) != 1 {
		return "", false
	}
	scheme, token, _ := strings.Cut(fields[0], " ")
	token = strings.TrimLeft(token, " ")
	if !strings.EqualFold(scheme, "Bearer") || token == "" {
		return "", false
	}
	return token, true
}
