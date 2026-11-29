package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
	"time"

	"sweepy/internal/notes"
)

func openOptions(n Notes) Options {
	opt := testOptions(n)
	opt.PublicBaseURL = opt.CreateBaseURL
	opt.CreateNetworks = nil // must not matter
	return opt
}

func openHandler(n Notes) http.Handler {
	return Open(
		fstest.MapFS{"index.html": {Data: []byte("public page")}, "app.js": {Data: []byte("public")}, "style.css": {Data: []byte("css")}},
		fstest.MapFS{"index.html": {Data: []byte("create page")}, "create.js": {Data: []byte("create")}, "style.css": {Data: []byte("css")}},
		openOptions(n),
	)
}

func TestOpenPages(t *testing.T) {
	h := openHandler(&fakeNotes{})
	for path, want := range map[string]string{
		"/": "create page", "/n/AAECAwQFBgcICQoLDA0ODw": "public page", "/m/x": "public page",
		"/app.js": "public", "/create.js": "create", "/style.css": "css",
	} {
		w := record(h, "GET", path)
		if w.Code != 200 || w.Body.String() != want {
			t.Errorf("%s: code %d, body %q, want %q", path, w.Code, w.Body, want)
		}
		if w.Header().Get("Content-Security-Policy") == "" || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: headers %v", path, w.Header())
		}
	}
	for _, path := range []string{"/missing", "/n/", "/x/y"} {
		if w := record(h, "GET", path); w.Code != 404 {
			t.Errorf("%s: code %d", path, w.Code)
		}
	}
	if w := record(h, "POST", "/"); w.Code != 405 {
		t.Errorf("POST /: code %d", w.Code)
	}
}

// The open listener has the routes of both others, and no more.
func TestOpenRoutes(t *testing.T) {
	h := openHandler(&fakeNotes{})
	const note = "/api/notes/AAECAwQFBgcICQoLDA0ODw"
	for _, method := range []string{"GET", "HEAD", "PUT", "POST", "DELETE", "PATCH", "OPTIONS"} {
		for _, path := range []string{note, note + "/status", note + "/read", note + "/revoke", "/api/config", "/api/", "/api/x"} {
			if method == "POST" && len(path) > len(note) {
				continue // the reading routes answer like unknown notes without a token
			}
			known := method == "PUT" && path == note || path == "/api/config" && (method == "GET" || method == "HEAD")
			w := record(h, method, path)
			if known {
				if w.Code == 404 {
					t.Errorf("%s %s is missing", method, path)
				}
				continue
			}
			if w.Code != 404 || w.Body.String() != `{"error":"unavailable"}`+"\n" {
				t.Errorf("%s %s: %d %s", method, path, w.Code, w.Body)
			}
		}
	}
}

// Anyone may create, but only from the page of the service itself.
func TestOpenCreate(t *testing.T) {
	var created int
	fake := &fakeNotes{create: func(_ context.Context, n notes.NewNote) (notes.Status, bool, error) {
		created++
		return notes.Status{State: notes.Available, ServerTime: time.Now(), ExpiresAt: time.Now().Add(time.Minute)}, true, nil
	}}
	srv := httptest.NewUnstartedServer(nil)
	srv.Config = New("", openHandler(fake))
	srv.Start()
	t.Cleanup(srv.Close)
	s := testServer{public: srv.URL, create: srv.URL}

	n := newTestNote(1000)
	if got := do(t, s.put(n)); got.code != http.StatusCreated {
		t.Fatalf("creation: %d %s", got.code, got.body)
	}
	r := s.put(newTestNote(1000))
	r.Header.Set("Origin", "https://evil.example")
	wantError(t, do(t, r), http.StatusForbidden, "forbidden")
	if created != 1 {
		t.Errorf("created %d notes, want 1", created)
	}

	r, err := http.NewRequest("GET", s.public+"/api/config", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := do(t, r); got.code != 200 || string(got.body) != `{"public_base_url":"`+testOrigin+`","default_ttl":300}`+"\n" {
		t.Errorf("config: %d %s", got.code, got.body)
	}
}
