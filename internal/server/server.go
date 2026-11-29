// Package server builds the HTTP handlers of the two listeners.
//
// The create handler serves the internal network, the public handler serves everyone.
// A route must never be available on both, except for the health check. When anyone may
// create notes, the open handler serves both on one listener and one origin.
package server

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"sweepy/internal/notes"
)

// Notes is the part of notes.Service the handlers need.
type Notes interface {
	Create(ctx context.Context, n notes.NewNote) (st notes.Status, created bool, err error)
	Status(ctx context.Context, id notes.ID, token notes.Token) (notes.Status, error)
	Read(ctx context.Context, id notes.ID, token notes.Token) (notes.Delivery, error)
	Revoke(ctx context.Context, id notes.ID, token notes.Token) (notes.Status, error)
	Check(ctx context.Context) error
}

// Options configure the handlers.
type Options struct {
	Notes          Notes
	PublicBaseURL  *url.URL
	CreateBaseURL  *url.URL
	DefaultTTL     int64          // seconds
	CreateNetworks []netip.Prefix // may use the internal listener; empty means nobody
	TrustedProxies []netip.Prefix
	CreateRate     int // requests per minute and client
	PublicRate     int // requests per minute and client
	MaxUploads     int // at the same time

	timeouts timeouts // tests shorten them
}

// timeouts bound the time a client may take. Stall limits are restarted by progress,
// so a slow client is served and a dead one is dropped.
type timeouts struct {
	request       time.Duration // everything but contents
	storage       time.Duration // work that does not depend on the client
	uploadStall   time.Duration
	upload        time.Duration // must be below notes.UploadTimeout
	deliveryStall time.Duration
	delivery      time.Duration // the largest note at 7.5 kB/s
}

var defaultTimeouts = timeouts{
	request:     time.Minute,
	storage:     20 * time.Second,
	uploadStall: 30 * time.Second,
	upload:      notes.UploadTimeout - time.Minute,
	// Behind a proxy the service sees progress only when the buffers of the proxy and the kernel
	// drain, up to some megabytes at once: minutes for a client with 7.5 kB/s.
	deliveryStall: 10 * time.Minute,
	delivery:      time.Hour,
}

// Public returns the handler for the public listener.
func Public(assets fs.FS, opt Options) http.Handler {
	a := newAPI(opt)
	mux := site(assets, a)
	publicRoutes(mux, assets, a)
	return observe(securityHeaders(mux), a.timeouts)
}

// Open returns the handler of the only listener when anyone may create notes: the reading
// site with the creation page at "/". CreateBaseURL must equal PublicBaseURL.
func Open(publicAssets, createAssets fs.FS, opt Options) http.Handler {
	a := newAPI(opt)
	mux := site(overlay{publicAssets, createAssets}, a)
	publicRoutes(mux, publicAssets, a)
	mux.Handle("GET /{$}", page(createAssets, "index.html"))
	createRoutes(mux, a)
	return observe(securityHeaders(mux), a.timeouts)
}

func publicRoutes(mux *http.ServeMux, assets fs.FS, a *api) {
	limit := newLimiter(a.PublicRate)
	mux.HandleFunc("POST /api/notes/{id}/status", a.public(limit, a.status))
	mux.HandleFunc("POST /api/notes/{id}/read", a.public(limit, a.read))
	mux.HandleFunc("POST /api/notes/{id}/revoke", a.public(limit, a.revoke))
	// The pages are the same for every identifier: opening a link tells and changes nothing.
	mux.Handle("/n/{id}", page(assets, "index.html"))
	mux.Handle("/m/{id}", page(assets, "index.html"))
}

// Create returns the handler for the internal listener.
func Create(assets fs.FS, opt Options) http.Handler {
	a := newAPI(opt)
	mux := site(assets, a)
	createRoutes(mux, a)
	return observe(securityHeaders(a.internalOnly(mux)), a.timeouts)
}

func createRoutes(mux *http.ServeMux, a *api) {
	mux.HandleFunc("GET /api/config", a.config)
	mux.HandleFunc("PUT /api/notes/{id}", a.create(newLimiter(a.CreateRate)))
}

// overlay serves a file from the first site that has it. The sites do not share names
// but the page, which the open handler routes itself, and identical common files.
type overlay []fs.FS

func (o overlay) Open(name string) (fs.File, error) {
	for _, site := range o {
		f, err := site.Open(name)
		if !errors.Is(err, fs.ErrNotExist) {
			return f, err
		}
	}
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

// writeBuffer is fixed, because Linux lets the buffer grow to megabytes and accepts more data
// only when a third of it is free. A slow client would seem stalled for minutes.
const writeBuffer = 128 << 10

// New wraps a handler in an HTTP server. The handlers set the deadlines for bodies and
// responses, because a short global timeout would break the only delivery of a note.
func New(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if tcp, ok := c.(*net.TCPConn); ok {
				_ = tcp.SetWriteBuffer(writeBuffer)
			}
			return ctx
		},
	}
}

const healthRoute = "GET /healthz"

// site holds what both listeners have in common.
func site(assets fs.FS, a *api) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc(healthRoute, a.health)
	// Routes of the other listener, unknown routes and wrong methods look like unknown notes.
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "unavailable")
	})
	mux.Handle("/", staticFiles(assets))
	return mux
}

// staticFiles checks the method itself, because the pattern "GET /" conflicts with
// "/api/" in ServeMux, and missing files, because http.FileServer drops Cache-Control
// from its error responses.
func staticFiles(assets fs.FS) http.Handler {
	files := http.FileServerFS(assets)
	return getOnly(func(w http.ResponseWriter, r *http.Request) {
		if name := strings.TrimPrefix(r.URL.Path, "/"); name != "" {
			if info, err := fs.Stat(assets, name); err != nil || info.IsDir() {
				http.NotFound(w, r)
				return
			}
		}
		files.ServeHTTP(w, r)
	})
}

// page serves one HTML file at any path.
func page(assets fs.FS, name string) http.Handler {
	return getOnly(func(w http.ResponseWriter, r *http.Request) {
		data, err := fs.ReadFile(assets, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(data)
	})
}

func getOnly(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		next(w, r)
	})
}
