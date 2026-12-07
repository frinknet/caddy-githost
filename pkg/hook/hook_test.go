package hook

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"go.uber.org/zap"
)

func TestFire(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.URL.RequestURI())
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	Fire(context.Background(), zap.NewNop(), []string{srv.URL + "/one", srv.URL + "/two"}, "acme/app.git", []string{"main", "dev"})

	want := []string{
		"/one?branches=main%2Cdev&repo=acme%2Fapp.git",
		"/two?branches=main%2Cdev&repo=acme%2Fapp.git",
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("requests = %#v, want %#v", got, want)
	}
}

func TestFireNon2xxIsBestEffort(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	Fire(context.Background(), zap.NewNop(), []string{srv.URL}, "acme/app.git", []string{"main"})
}
