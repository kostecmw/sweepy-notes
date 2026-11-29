package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"sweepy/internal/notes"
)

// Request logs of the tests would hide the failures.
func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const testOrigin = "http://create.test.localhost"

// fakeNotes answers with the functions that are set.
type fakeNotes struct {
	create func(context.Context, notes.NewNote) (notes.Status, bool, error)
	status func(context.Context, notes.ID, notes.Token) (notes.Status, error)
	read   func(context.Context, notes.ID, notes.Token) (notes.Delivery, error)
	revoke func(context.Context, notes.ID, notes.Token) (notes.Status, error)
	check  func(context.Context) error
}

func (f *fakeNotes) Create(ctx context.Context, n notes.NewNote) (notes.Status, bool, error) {
	if f.create == nil {
		if _, err := io.Copy(io.Discard, n.Body); err != nil {
			return notes.Status{}, false, err
		}
		return notes.Status{State: notes.Available}, true, nil
	}
	return f.create(ctx, n)
}

func (f *fakeNotes) Status(ctx context.Context, id notes.ID, t notes.Token) (notes.Status, error) {
	if f.status == nil {
		return notes.Status{}, notes.ErrUnavailable
	}
	return f.status(ctx, id, t)
}

func (f *fakeNotes) Read(ctx context.Context, id notes.ID, t notes.Token) (notes.Delivery, error) {
	if f.read == nil {
		return notes.Delivery{}, notes.ErrUnavailable
	}
	return f.read(ctx, id, t)
}

func (f *fakeNotes) Revoke(ctx context.Context, id notes.ID, t notes.Token) (notes.Status, error) {
	if f.revoke == nil {
		return notes.Status{}, notes.ErrUnavailable
	}
	return f.revoke(ctx, id, t)
}

func (f *fakeNotes) Check(ctx context.Context) error {
	if f.check == nil {
		return nil
	}
	return f.check(ctx)
}

func testAssets(s string) fstest.MapFS {
	return fstest.MapFS{"index.html": {Data: []byte(s + " page")}, "app.js": {Data: []byte("1")}}
}

func testOptions(n Notes) Options {
	parse := func(s string) *url.URL {
		u, err := url.Parse(s)
		if err != nil {
			panic(err)
		}
		return u
	}
	return Options{
		Notes:          n,
		PublicBaseURL:  parse("https://public.example"),
		CreateBaseURL:  parse(testOrigin),
		DefaultTTL:     300,
		CreateNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		CreateRate:     100_000,
		PublicRate:     100_000,
		MaxUploads:     16,
	}
}

// testServer runs both listeners over real connections.
type testServer struct {
	public, create string // base URLs
}

func startServer(t *testing.T, opt Options) testServer {
	t.Helper()
	start := func(h http.Handler) string {
		s := httptest.NewUnstartedServer(nil)
		s.Config = New("", h)
		s.Start()
		t.Cleanup(s.Close)
		return s.URL
	}
	return testServer{start(Public(testAssets("public"), opt)), start(Create(testAssets("create"), opt))}
}

// testNote is a note together with the secrets of its author.
type testNote struct {
	id           notes.ID
	read, manage notes.Token
	body         []byte
	ttl          string
}

func newTestNote(size int) testNote {
	n := testNote{ttl: "300", body: make([]byte, size)}
	for _, b := range [][]byte{n.id[:], n.read[:], n.manage[:], n.body} {
		rand.Read(b)
	}
	copy(n.body, containerHeader)
	return n
}

func hash(t notes.Token) string {
	h := sha256.Sum256(t[:])
	return encode(h[:])
}

func (s testServer) putRequest(n testNote, body io.Reader) *http.Request {
	r, err := http.NewRequest("PUT", s.create+"/api/notes/"+encode(n.id[:]), body)
	if err != nil {
		panic(err)
	}
	r.Host = "create.test.localhost"
	r.ContentLength = int64(len(n.body))
	r.Header.Set("Origin", testOrigin)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Content-Type", contentType)
	r.Header.Set("Sweepy-Read-Hash", hash(n.read))
	r.Header.Set("Sweepy-Manage-Hash", hash(n.manage))
	r.Header.Set("Sweepy-TTL", n.ttl)
	return r
}

func (s testServer) put(n testNote) *http.Request { return s.putRequest(n, bytes.NewReader(n.body)) }

// putHead is the request up to the body, for raw connections.
func (s testServer) putHead(n testNote) string {
	r := s.put(n)
	var b strings.Builder
	fmt.Fprintf(&b, "PUT %s HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\n", r.URL.Path, r.Host, len(n.body))
	_ = r.Header.Write(&b)
	return b.String() + "\r\n"
}

func (s testServer) post(n testNote, op string, token notes.Token) *http.Request {
	r, err := http.NewRequest("POST", s.public+"/api/notes/"+encode(n.id[:])+"/"+op, nil)
	if err != nil {
		panic(err)
	}
	r.Header.Set("Authorization", "Bearer "+encode(token[:]))
	return r
}

type reply struct {
	code   int
	header http.Header
	body   []byte
}

var client = &http.Client{
	Transport: &http.Transport{MaxIdleConnsPerHost: 200, DisableCompression: true},
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
	Timeout: time.Minute,
}

func tryDo(r *http.Request) (reply, error) {
	resp, err := client.Do(r)
	if err != nil {
		return reply{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return reply{resp.StatusCode, resp.Header, body}, err
}

func do(t *testing.T, r *http.Request) reply {
	t.Helper()
	got, err := tryDo(r)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// wantError checks an error response completely.
func wantError(t *testing.T, got reply, code int, name string) {
	t.Helper()
	if want := `{"error":"` + name + `"}` + "\n"; got.code != code || string(got.body) != want {
		t.Fatalf("got %d %s, want %d %s", got.code, got.body, code, want)
	}
	if got.header.Get("Cache-Control") != "no-store" || got.header.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("headers %v", got.header)
	}
}

// wantEnded checks the response of an operation on a note that has ended.
func wantEnded(t *testing.T, got reply, code int, state notes.State) {
	t.Helper()
	var body errorBody
	if err := json.Unmarshal(got.body, &body); err != nil || got.code != code || body.Error != "ended" ||
		body.Status == nil || body.Status.State != state || body.Status.EndedAt == nil {
		t.Fatalf("got %d %s, want %d ended %s", got.code, got.body, code, state)
	}
}

func wantStatus(t *testing.T, got reply, code int, state notes.State) statusBody {
	t.Helper()
	var body statusBody
	if err := json.Unmarshal(got.body, &body); err != nil || got.code != code || body.State != state {
		t.Fatalf("got %d %s, want %d %s", got.code, got.body, code, state)
	}
	if (body.EndedAt == nil) != (state == notes.Available) {
		t.Fatalf("ended_at does not fit the state: %s", got.body)
	}
	return body
}

// rawConn opens a connection to a base URL.
func rawConn(t *testing.T, base string) *net.TCPConn {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn.(*net.TCPConn)
}

// captureLog collects everything the process logs.
func captureLog(t *testing.T) func() string {
	t.Helper()
	var mu sync.Mutex
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}), &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

func itoa(n int) string { return strconv.Itoa(n) }
