package chain

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOrder(t *testing.T) {
	var got string
	mark := func(s string) Wrapper {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got += s; next.ServeHTTP(w, r) })
		}
	}
	Register(mark("a"))
	Register(mark("b"))
	Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { got += "!" })).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if got != "ab!" {
		t.Fatalf("got %q", got)
	}
}
