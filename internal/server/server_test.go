package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func record(h http.Handler, method, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.Host = "create.test.localhost"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func handlers() map[string]http.Handler {
	opt := testOptions(&fakeNotes{})
	return map[string]http.Handler{
		"public": Public(testAssets("public"), opt),
		"create": Create(testAssets("create"), opt),
	}
}

func TestBasePage(t *testing.T) {
	for name, h := range handlers() {
		w := record(h, "GET", "/")
		if w.Code != 200 || w.Body.String() != name+" page" {
			t.Errorf("%s: code %d, body %q", name, w.Code, w.Body)
		}
	}
}

func TestNotePages(t *testing.T) {
	h := handlers()
	// The same page for valid, unknown and malformed identifiers.
	for _, path := range []string{"/n/AAECAwQFBgcICQoLDA0ODw", "/m/AAECAwQFBgcICQoLDA0ODw", "/n/x", "/n/index.html"} {
		w := record(h["public"], "GET", path)
		if w.Code != 200 || w.Body.String() != "public page" || w.Header().Get("Content-Type") != "text/html; charset=utf-8" {
			t.Errorf("%s: code %d, body %q, headers %v", path, w.Code, w.Body, w.Header())
		}
		if w := record(h["create"], "GET", path); w.Code != 404 {
			t.Errorf("%s on the create listener: code %d", path, w.Code)
		}
		if w := record(h["public"], "POST", path); w.Code != 405 {
			t.Errorf("POST %s: code %d", path, w.Code)
		}
	}
	for _, path := range []string{"/n/", "/n", "/n/a/b", "/x/AAECAwQFBgcICQoLDA0ODw"} {
		if w := record(h["public"], "GET", path); w.Code != 404 {
			t.Errorf("%s: code %d", path, w.Code)
		}
	}
}

// Each API route exists on one listener and for one method only.
func TestRoutesAreSeparate(t *testing.T) {
	const note = "/api/notes/AAECAwQFBgcICQoLDA0ODw"
	for name, h := range handlers() {
		for _, method := range []string{"GET", "HEAD", "PUT", "POST", "DELETE", "PATCH", "OPTIONS"} {
			for _, path := range []string{note, note + "/status", note + "/read", note + "/revoke", "/api/config", "/api/", "/api/x"} {
				known := name == "create" && (method == "PUT" && path == note || path == "/api/config" && (method == "GET" || method == "HEAD"))
				w := record(h, method, path)
				if known {
					if w.Code == 404 {
						t.Errorf("%s: %s %s is missing", name, method, path)
					}
					continue
				}
				if w.Code != 404 || w.Body.String() != `{"error":"unavailable"}`+"\n" {
					t.Errorf("%s: %s %s: %d %s", name, method, path, w.Code, w.Body)
				}
			}
		}
		if w := record(h, "GET", "/missing"); w.Code != 404 {
			t.Errorf("%s: missing page code = %d, want 404", name, w.Code)
		}
		if w := record(h, "POST", "/"); w.Code != 405 {
			t.Errorf("%s: POST / code = %d, want 405", name, w.Code)
		}
	}
}

func TestSecurityHeaders(t *testing.T) {
	for name, h := range handlers() {
		for _, path := range []string{"/", "/app.js", "/missing", "/api/x", "/n/x", "/healthz", "/api/config"} {
			w := record(h, "GET", path)
			for header, want := range map[string]string{
				"Content-Security-Policy": "default-src 'none'",
				"Referrer-Policy":         "no-referrer",
				"X-Content-Type-Options":  "nosniff",
				"Cache-Control":           "no-store",
			} {
				if got := w.Header().Get(header); !strings.Contains(got, want) {
					t.Errorf("%s %s: %s = %q, want %q", name, path, header, got, want)
				}
			}
		}
	}
}

// Nothing may loosen the policy unnoticed: it stands between a hostile note and its key.
func TestContentSecurityPolicy(t *testing.T) {
	want := []string{
		"default-src 'none'", "script-src 'self'", "style-src 'self'", "img-src 'self'", "connect-src 'self'",
		"base-uri 'none'", "form-action 'none'", "frame-ancestors 'none'",
		"require-trusted-types-for 'script'", "trusted-types 'none'",
	}
	for name, h := range handlers() {
		got := record(h, "GET", "/").Header().Values("Content-Security-Policy")
		if len(got) != 1 || got[0] != strings.Join(want, "; ") {
			t.Errorf("%s: %q", name, got)
		}
	}
}
