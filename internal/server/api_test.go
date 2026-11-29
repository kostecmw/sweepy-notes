package server

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sweepy/internal/notes"
)

func TestConfigRoute(t *testing.T) {
	s := startServer(t, testOptions(&fakeNotes{}))
	r, _ := http.NewRequest("GET", s.create+"/api/config", nil)
	r.Host = "create.test.localhost"
	got := do(t, r)
	if got.code != 200 || string(got.body) != `{"public_base_url":"https://public.example","default_ttl":300}`+"\n" {
		t.Errorf("%d %s", got.code, got.body)
	}
}

func TestCreateDeniedByDefault(t *testing.T) {
	opt := testOptions(&fakeNotes{})
	opt.CreateNetworks = nil
	s := startServer(t, opt)
	wantError(t, do(t, s.put(newTestNote(100))), 403, "forbidden")
	for _, path := range []string{"/", "/app.js", "/api/config", "/api/x"} {
		r, _ := http.NewRequest("GET", s.create+path, nil)
		r.Host = "create.test.localhost"
		wantError(t, do(t, r), 403, "forbidden")
	}
	r, _ := http.NewRequest("GET", s.create+"/healthz", nil)
	if got := do(t, r); got.code != 200 {
		t.Errorf("health: %d", got.code)
	}
}

func TestCreateNetwork(t *testing.T) {
	// The tests connect from 127.0.0.1.
	direct, behindProxy := testOptions(&fakeNotes{}), testOptions(&fakeNotes{})
	direct.CreateNetworks = prefixes("10.0.0.0/8")
	behindProxy.CreateNetworks = prefixes("10.0.0.0/8", "127.0.0.0/8")
	behindProxy.TrustedProxies = prefixes("127.0.0.1/32")
	for _, tt := range []struct {
		name      string
		opt       Options
		forwarded string
		want      int
	}{
		{"forged header without a proxy", direct, "10.0.0.1", 403},
		{"client of the proxy", behindProxy, "10.0.0.1", 201},
		{"outside client of the proxy", behindProxy, "192.0.2.1", 403},
		{"outside client forges an inside address", behindProxy, "10.0.0.1, 192.0.2.1", 403},
		{"proxy does not name the client", behindProxy, "", 403},
		{"IPv6 client", behindProxy, "2001:db8::1", 403},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := startServer(t, tt.opt).put(newTestNote(100))
			if tt.forwarded != "" {
				r.Header.Set("X-Forwarded-For", tt.forwarded)
			}
			if got := do(t, r); got.code != tt.want {
				t.Errorf("got %d %s, want %d", got.code, got.body, tt.want)
			}
		})
	}
}

func TestCreateBrowserChecks(t *testing.T) {
	s := startServer(t, testOptions(&fakeNotes{}))
	for _, tt := range []struct {
		name, host, origin, site string
		want                     int
	}{
		{"own page", "create.test.localhost", testOrigin, "same-origin", 201},
		{"default port", "Create.test.localhost:80", testOrigin, "same-origin", 201},
		{"no Fetch Metadata", "create.test.localhost", testOrigin, "", 201},
		{"no-referrer page", "create.test.localhost", "null", "same-origin", 201},
		{"null origin alone", "create.test.localhost", "null", "", 403},
		{"sandboxed frame", "create.test.localhost", "null", "cross-site", 403},
		{"no origin", "create.test.localhost", "", "", 403},
		{"no origin but Fetch Metadata", "create.test.localhost", "", "same-origin", 403},
		{"other site", "create.test.localhost", "https://evil.example", "cross-site", 403},
		{"public site", "create.test.localhost", "http://test.localhost", "same-site", 403},
		{"other port", "create.test.localhost", testOrigin + ":8080", "", 403},
		{"other scheme", "create.test.localhost", "https://create.test.localhost", "", 403},
		{"origin forged, metadata not", "create.test.localhost", testOrigin, "cross-site", 403},
		{"typed address", "create.test.localhost", testOrigin, "none", 403},
		{"rebinding", "evil.example", testOrigin, "same-origin", 403},
		{"host by address", "127.0.0.1", testOrigin, "same-origin", 403},
		{"host with other port", "create.test.localhost:8081", testOrigin, "same-origin", 403},
		{"host prefix", "create.test.localhost.evil.example", testOrigin, "same-origin", 403},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := s.put(newTestNote(100))
			r.Host = tt.host
			for name, value := range map[string]string{"Origin": tt.origin, "Sec-Fetch-Site": tt.site} {
				r.Header.Del(name)
				if value != "" {
					r.Header.Set(name, value)
				}
			}
			if got := do(t, r); got.code != tt.want {
				t.Errorf("got %d %s, want %d", got.code, got.body, tt.want)
			}
		})
	}
	for _, header := range []string{"Origin", "Sec-Fetch-Site"} {
		r := s.put(newTestNote(100))
		r.Header.Add(header, "https://evil.example")
		wantError(t, do(t, r), 403, "forbidden")
	}
	// A preflight gets no permission.
	r, _ := http.NewRequest("OPTIONS", s.create+"/api/notes/AAECAwQFBgcICQoLDA0ODw", nil)
	r.Host = "create.test.localhost"
	r.Header.Set("Origin", "https://evil.example")
	r.Header.Set("Access-Control-Request-Method", "PUT")
	wantError(t, do(t, r), 404, "unavailable")
}

func TestCreateValidation(t *testing.T) {
	stored := atomic.Int32{}
	s := startServer(t, testOptions(&fakeNotes{create: func(_ context.Context, n notes.NewNote) (notes.Status, bool, error) {
		if _, err := io.Copy(io.Discard, n.Body); err != nil {
			return notes.Status{}, false, fmt.Errorf("store: %w", err)
		}
		stored.Add(1)
		return notes.Status{State: notes.Available}, true, nil
	}}))
	header := func(name, value string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set(name, value) }
	}
	twice := func(name string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Add(name, r.Header.Get(name)) }
	}
	without := func(name string) func(*http.Request) { return func(r *http.Request) { r.Header.Del(name) } }
	id := func(s string) func(*http.Request) {
		return func(r *http.Request) { r.URL.Path = "/api/notes/" + s }
	}
	for name, tt := range map[string]struct {
		change func(*http.Request)
		code   int
		error  string
	}{
		"short id":              {id("AAECAwQFBgcICQoLDA0OD"), 400, "invalid_request"},
		"unused id bits":        {id("AAECAwQFBgcICQoLDA0ODx"), 400, "invalid_request"},
		"padded id":             {id("AAECAwQFBgcICQoLDA0ODw=="), 400, "invalid_request"},
		"standard alphabet":     {id("AAECAwQFBgcICQoLDA0O+w"), 400, "invalid_request"},
		"line break in id":      {id("AAECAwQFBgcICQoLDA0O\nw"), 400, "invalid_request"},
		"no read hash":          {without("Sweepy-Read-Hash"), 400, "invalid_request"},
		"no manage hash":        {without("Sweepy-Manage-Hash"), 400, "invalid_request"},
		"two read hashes":       {twice("Sweepy-Read-Hash"), 400, "invalid_request"},
		"long hash":             {header("Sweepy-Read-Hash", strings.Repeat("A", 44)), 400, "invalid_request"},
		"unused hash bits":      {header("Sweepy-Read-Hash", strings.Repeat("A", 42)+"B"), 400, "invalid_request"},
		"equal hashes":          {func(r *http.Request) { r.Header.Set("Sweepy-Read-Hash", r.Header.Get("Sweepy-Manage-Hash")) }, 400, "invalid_request"},
		"no TTL":                {without("Sweepy-TTL"), 422, "invalid_ttl"},
		"two TTLs":              {twice("Sweepy-TTL"), 422, "invalid_ttl"},
		"zero TTL":              {header("Sweepy-TTL", "0"), 422, "invalid_ttl"},
		"leading zero":          {header("Sweepy-TTL", "0300"), 422, "invalid_ttl"},
		"negative TTL":          {header("Sweepy-TTL", "-1"), 422, "invalid_ttl"},
		"signed TTL":            {header("Sweepy-TTL", "+1"), 422, "invalid_ttl"},
		"fractional TTL":        {header("Sweepy-TTL", "1.5"), 422, "invalid_ttl"},
		"13 digits":             {header("Sweepy-TTL", "1000000000000"), 422, "invalid_ttl"},
		"other digits":          {header("Sweepy-TTL", "٣٠٠"), 422, "invalid_ttl"},
		"no content type":       {without("Content-Type"), 415, "unsupported_media_type"},
		"form":                  {header("Content-Type", "text/plain"), 415, "unsupported_media_type"},
		"content type argument": {header("Content-Type", contentType+"; a=b"), 415, "unsupported_media_type"},
		"chunked":               {func(r *http.Request) { r.ContentLength = -1 }, 411, "length_required"},
	} {
		t.Run(name, func(t *testing.T) {
			r := s.put(newTestNote(100))
			tt.change(r)
			wantError(t, do(t, r), tt.code, tt.error)
		})
	}
	for size, want := range map[int]int{
		0: 400, notes.MinContainerSize - 1: 400, notes.MinContainerSize: 201,
		notes.MaxContainerSize: 201, notes.MaxContainerSize + 1: 413,
	} {
		t.Run(fmt.Sprintf("%d bytes", size), func(t *testing.T) {
			stored.Store(0)
			n := newTestNote(size)
			got, err := tryDo(s.put(n))
			if size > notes.MaxContainerSize && err != nil {
				return // the server may close the connection before the client has sent everything
			}
			if err != nil || got.code != want || (stored.Load() == 1) != (want == 201) {
				t.Errorf("got %d %s, %v; want %d", got.code, got.body, err, want)
			}
		})
	}
	for name, start := range map[string]string{"magic": "SWPX\x01", "version": "SWPY\x02", "zeros": "\x00\x00\x00\x00\x00"} {
		t.Run("bad "+name, func(t *testing.T) {
			stored.Store(0)
			n := newTestNote(100)
			copy(n.body, start)
			wantError(t, do(t, s.put(n)), 400, "invalid_request")
			if stored.Load() != 0 {
				t.Error("stored")
			}
		})
	}
}

// The header check must not depend on how the body is split into packets.
func TestContainerHeaderInPieces(t *testing.T) {
	var got []byte
	s := startServer(t, testOptions(&fakeNotes{create: func(_ context.Context, n notes.NewNote) (notes.Status, bool, error) {
		var err error
		got, err = io.ReadAll(n.Body)
		return notes.Status{State: notes.Available}, true, err
	}}))
	n := newTestNote(60)
	if r := do(t, s.putRequest(n, &slowReader{bytes.NewReader(n.body), 1, time.Millisecond})); r.code != 201 || !bytes.Equal(got, n.body) {
		t.Errorf("%d %s", r.code, r.body)
	}
	n.body[4] = 2
	wantError(t, do(t, s.putRequest(n, &slowReader{bytes.NewReader(n.body), 1, time.Millisecond})), 400, "invalid_request")
}

func TestCreateErrors(t *testing.T) {
	for _, tt := range []struct {
		err  error
		code int
		name string
	}{
		{notes.ErrConflict, 409, "conflict"},
		{notes.ErrInvalid, 400, "invalid_request"},
		{notes.ErrIncomplete, 400, "invalid_request"},
		{notes.ErrInvalidTTL, 422, "invalid_ttl"},
		{notes.ErrStorageFull, 507, "storage_full"},
		{errors.New("secret detail"), 500, "internal"},
	} {
		// The body is not read, but the client can send it all and gets the answer.
		s := startServer(t, testOptions(&fakeNotes{create: func(context.Context, notes.NewNote) (notes.Status, bool, error) {
			return notes.Status{}, false, tt.err
		}}))
		wantError(t, do(t, s.put(newTestNote(notes.MaxContainerSize))), tt.code, tt.name)
	}
}

// A client that is still sending gets the answer, although the server closes the connection.
func TestErrorReachesSendingClient(t *testing.T) {
	s := startServer(t, testOptions(&fakeNotes{create: func(context.Context, notes.NewNote) (notes.Status, bool, error) {
		return notes.Status{}, false, notes.ErrStorageFull
	}}))
	n := newTestNote(1 << 20)
	conn := rawConn(t, s.create)
	if _, err := conn.Write([]byte(s.putHead(n))); err != nil {
		t.Fatal(err)
	}
	for part := range 8 {
		size := len(n.body) / 8
		if _, err := conn.Write(n.body[part*size : (part+1)*size]); err != nil {
			t.Fatalf("part %d: %v", part, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil || resp.StatusCode != 507 {
		t.Errorf("%+v, %v", resp, err)
	}
}

// Storing the received content may take longer than the client is allowed to be silent.
func TestStoringOutlivesUploadLimits(t *testing.T) {
	opt := testOptions(&fakeNotes{create: func(ctx context.Context, n notes.NewNote) (notes.Status, bool, error) {
		if _, err := io.Copy(io.Discard, n.Body); err != nil {
			return notes.Status{}, false, err
		}
		time.Sleep(time.Second)
		return notes.Status{State: notes.Available}, true, ctx.Err()
	}})
	shortTimeouts(&opt)
	s := startServer(t, opt)
	if got := do(t, s.put(newTestNote(1000))); got.code != 201 {
		t.Errorf("%d %s", got.code, got.body)
	}
}

// The server waits for the body of any request before it answers, but not forever.
func TestStalledBodyOfAnyRequest(t *testing.T) {
	opt := testOptions(&fakeNotes{})
	shortTimeouts(&opt)
	s := startServer(t, opt)
	for _, path := range []string{"/", "/n/x", "/api/x"} {
		conn := rawConn(t, s.public)
		fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\n", path)
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.Copy(io.Discard, conn); err != nil {
			t.Errorf("%s: the connection stays open: %v", path, err)
		}
	}
}

func TestUploadLimit(t *testing.T) {
	opt := testOptions(&fakeNotes{})
	opt.MaxUploads = 2
	s := startServer(t, opt)
	var pipes []*io.PipeWriter
	results := make(chan int, 2)
	for range 2 {
		n := newTestNote(100)
		pr, pw := io.Pipe()
		pipes = append(pipes, pw)
		go func() {
			got, _ := tryDo(s.putRequest(n, pr))
			results <- got.code
		}()
		if _, err := pw.Write(n.body[:50]); err != nil {
			t.Fatal(err)
		}
	}
	var got reply
	eventually(t, "a third upload must be refused", func() bool {
		got = do(t, s.put(newTestNote(100)))
		return got.code == 429
	})
	wantError(t, got, 429, "rate_limited")
	if got.header.Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	// Reading does not depend on uploads.
	n := newTestNote(100)
	wantError(t, do(t, s.post(n, "read", n.read)), 404, "unavailable")
	for _, pw := range pipes {
		if _, err := pw.Write(make([]byte, 50)); err != nil {
			t.Fatal(err)
		}
		pw.Close()
	}
	for range 2 {
		if code := <-results; code != 201 {
			t.Errorf("running upload: %d", code)
		}
	}
	if got := do(t, s.put(newTestNote(100))); got.code != 201 {
		t.Errorf("after the uploads: %d", got.code)
	}
}

func TestRateLimits(t *testing.T) {
	opt := testOptions(&fakeNotes{})
	opt.CreateRate, opt.PublicRate = 5, 3
	opt.CreateNetworks = prefixes("10.0.0.0/8")
	opt.TrustedProxies = prefixes("127.0.0.1/32")
	s := startServer(t, opt)
	from := func(r *http.Request, addr string) *http.Request {
		r.Header.Set("X-Forwarded-For", addr)
		return r
	}
	n := newTestNote(100)
	for i := range 7 {
		got := do(t, from(s.put(newTestNote(100)), "10.0.0.1"))
		if want := []int{201, 429}[min(1, i/5)]; got.code != want {
			t.Errorf("create %d: %d", i, got.code)
		}
	}
	if got := do(t, from(s.put(newTestNote(100)), "10.0.0.2")); got.code != 201 {
		t.Errorf("other author: %d", got.code)
	}
	// All public methods share one allowance, and malformed requests count.
	for _, op := range []string{"status", "read", "revoke"} {
		r := s.post(n, op, n.read)
		r.Header.Del("Authorization")
		wantError(t, do(t, from(r, "192.0.2.1")), 404, "unavailable")
	}
	for _, op := range []string{"status", "read", "revoke"} {
		wantError(t, do(t, from(s.post(n, op, n.read), "192.0.2.1")), 429, "rate_limited")
	}
	wantError(t, do(t, from(s.post(n, "status", n.read), "192.0.2.2")), 404, "unavailable")
	// Pages are not limited.
	r, _ := http.NewRequest("GET", s.public+"/", nil)
	if got := do(t, from(r, "192.0.2.1")); got.code != 200 {
		t.Errorf("page: %d", got.code)
	}
}

// A malformed or unknown link gets one and the same answer.
func TestUnavailableIsUniform(t *testing.T) {
	called := atomic.Int32{}
	s := startServer(t, testOptions(&fakeNotes{read: func(context.Context, notes.ID, notes.Token) (notes.Delivery, error) {
		called.Add(1)
		return notes.Delivery{}, notes.ErrUnavailable
	}}))
	n := newTestNote(0)
	want := do(t, s.post(n, "read", n.read)) // unknown note
	wantError(t, want, 404, "unavailable")
	token := encode(n.read[:])
	auth := func(values ...string) func(*http.Request) {
		return func(r *http.Request) { r.Header["Authorization"] = values }
	}
	for name, change := range map[string]func(*http.Request){
		"no token":      auth(),
		"empty":         auth(""),
		"no scheme":     auth(token),
		"basic":         auth("Basic " + token),
		"short token":   auth("Bearer " + token[:42]),
		"long token":    auth("Bearer " + token + "A"),
		"padded token":  auth("Bearer " + token + "="),
		"unused bits":   auth("Bearer " + strings.Repeat("A", 42) + "B"),
		"two tokens":    auth("Bearer "+token, "Bearer "+token),
		"other letters": auth("Bearer " + strings.Repeat("+", 43)),
		"short id":      func(r *http.Request) { r.URL.Path = "/api/notes/AAAA/read" },
		"long id":       func(r *http.Request) { r.URL.Path = "/api/notes/" + token + "/read" },
		"missing id":    func(r *http.Request) { r.URL.Path = "/api/notes/read" },
		"unused id bit": func(r *http.Request) { r.URL.Path = "/api/notes/AAECAwQFBgcICQoLDA0ODx/read" },
		"GET":           func(r *http.Request) { r.Method = "GET" },
	} {
		t.Run(name, func(t *testing.T) {
			for _, op := range []string{"read", "status", "revoke"} {
				r := s.post(n, op, n.read)
				change(r)
				got := do(t, r)
				for _, header := range []string{"Date", "Connection"} {
					got.header.Del(header)
					want.header.Del(header)
				}
				if got.code != want.code || !bytes.Equal(got.body, want.body) || fmt.Sprint(got.header) != fmt.Sprint(want.header) {
					t.Errorf("%s differs: %d %s %v", op, got.code, got.body, got.header)
				}
			}
		})
	}
	if called.Load() != 1 {
		t.Errorf("malformed requests reached the storage: %d calls", called.Load())
	}
}

// A body that never arrives must not delay a delivery that has already been counted.
func TestPublicBodyIsRefusedBeforeReading(t *testing.T) {
	s := startServer(t, testOptions(&fakeNotes{read: func(context.Context, notes.ID, notes.Token) (notes.Delivery, error) {
		t.Error("the note was read")
		return notes.Delivery{}, notes.ErrUnavailable
	}}))
	n := newTestNote(0)
	for _, length := range []string{"Content-Length: 1000", "Transfer-Encoding: chunked"} {
		conn := rawConn(t, s.public)
		fmt.Fprintf(conn, "POST /api/notes/%s/read HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\n%s\r\n\r\n",
			encode(n.id[:]), encode(n.read[:]), length)
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil || resp.StatusCode != 400 {
			t.Errorf("%s: %v, %v", length, resp, err)
		}
	}
}

func TestHealth(t *testing.T) {
	var calls atomic.Int32
	var fail atomic.Bool
	s := startServer(t, testOptions(&fakeNotes{check: func(context.Context) error {
		calls.Add(1)
		if fail.Load() {
			return errors.New("database is down")
		}
		return nil
	}}))
	for _, base := range []string{s.public, s.create} {
		calls.Store(0)
		get := func() reply {
			r, _ := http.NewRequest("GET", base+"/healthz", nil)
			return do(t, r)
		}
		fail.Store(false)
		for range 20 {
			if got := get(); got.code != 200 || string(got.body) != `{"status":"ok"}`+"\n" {
				t.Fatalf("%d %s", got.code, got.body)
			}
		}
		if n := calls.Load(); n > 3 {
			t.Errorf("%d checks for 20 requests", n)
		}
		fail.Store(true)
		time.Sleep(healthInterval)
		wantError(t, get(), 503, "temporarily_unavailable")
	}
}

func TestPanicIsContained(t *testing.T) {
	logs := captureLog(t)
	n := newTestNote(0)
	s := startServer(t, testOptions(&fakeNotes{
		status: func(_ context.Context, _ notes.ID, token notes.Token) (notes.Status, error) {
			panic("value " + encode(token[:]))
		},
		revoke: func(_ context.Context, _ notes.ID, token notes.Token) (notes.Status, error) {
			var empty []byte
			return notes.Status{State: notes.State(empty[token[0]:])}, nil //nolint:gosec // intended
		},
	}))
	wantError(t, do(t, s.post(n, "status", n.read)), 500, "internal")
	other := newTestNote(0)
	other.read[0] = 7 // out of range
	wantError(t, do(t, s.post(other, "revoke", other.read)), 500, "internal")
	eventually(t, "panics are not logged", func() bool { return strings.Count(logs(), `"msg":"panic"`) == 2 })
	wantNoSecrets(t, logs(), n)
	wantNoSecrets(t, logs(), other)
	if !strings.Contains(logs(), "TestPanicIsContained") {
		t.Errorf("no location in %s", logs())
	}
}

func TestDeliveryErrorCutsConnection(t *testing.T) {
	s := startServer(t, testOptions(&fakeNotes{read: func(context.Context, notes.ID, notes.Token) (notes.Delivery, error) {
		content := io.MultiReader(bytes.NewReader(make([]byte, 100_000)), failingReader{})
		return notes.Delivery{Size: 200_000, Content: io.NopCloser(content)}, nil
	}}))
	n := newTestNote(0)
	if got, err := tryDo(s.post(n, "read", n.read)); err == nil || len(got.body) > 100_000 {
		t.Errorf("%d bytes, error %v", len(got.body), err)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("disk failure") }

// slowReader returns a few bytes at a time.
type slowReader struct {
	r    io.Reader
	size int
	wait time.Duration
}

func (s *slowReader) Read(p []byte) (int, error) {
	time.Sleep(s.wait)
	return s.r.Read(p[:min(len(p), s.size)])
}
