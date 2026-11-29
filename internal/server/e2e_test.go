package server

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sweepy/internal/database/databasetest"
	"sweepy/internal/notes"
)

// e2e is the API over real connections with a real database and files.
type e2e struct {
	testServer
	dir     string
	service *notes.Service
}

func newE2E(t *testing.T, change ...func(*Options)) e2e {
	t.Helper()
	dir := t.TempDir()
	service, err := notes.New(databasetest.Open(t, databasetest.New(t)), notes.Options{ContentDir: dir, Quota: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	opt := testOptions(service)
	for _, f := range change {
		f(&opt)
	}
	return e2e{startServer(t, opt), dir, service}
}

// files lists the stored contents, complete and partial.
func (s e2e) files(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, dir := range []string{"notes", "tmp"} {
		list, err := filepath.Glob(filepath.Join(s.dir, dir, "*"))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, list...)
	}
	return out
}

func (s e2e) wantFiles(t *testing.T, want int) {
	t.Helper()
	if got := s.files(t); len(got) != want {
		t.Fatalf("%d files, want %d", len(got), want)
	}
}

func (s e2e) mustCreate(t *testing.T, size int, ttl string) testNote {
	t.Helper()
	n := newTestNote(size)
	n.ttl = ttl
	wantStatus(t, do(t, s.put(n)), 201, notes.Available)
	return n
}

func (s e2e) wantState(t *testing.T, n testNote, state notes.State) statusBody {
	t.Helper()
	a := wantStatus(t, do(t, s.post(n, "status", n.read)), 200, state)
	b := wantStatus(t, do(t, s.post(n, "status", n.manage)), 200, state)
	if a.ExpiresAt != b.ExpiresAt {
		t.Error("statuses differ")
	}
	return a
}

func wantContent(t *testing.T, got reply, n testNote) {
	t.Helper()
	if got.code != 200 || !bytes.Equal(got.body, n.body) {
		t.Fatalf("code %d, %d of %d bytes", got.code, len(got.body), len(n.body))
	}
	for name, want := range map[string]string{
		"Content-Type": contentType, "Content-Length": itoa(len(n.body)),
		"Cache-Control": "no-store", "X-Content-Type-Options": "nosniff", "Content-Encoding": "",
	} {
		if got.header.Get(name) != want {
			t.Errorf("%s = %q", name, got.header.Get(name))
		}
	}
}

func TestScenario(t *testing.T) {
	s := newE2E(t)
	n := newTestNote(5000)
	st := wantStatus(t, do(t, s.put(n)), 201, notes.Available)
	if ttl := st.ExpiresAt - st.ServerTime; ttl != 300 {
		t.Errorf("lifetime %d", ttl)
	}
	// A repeat changes nothing.
	again := wantStatus(t, do(t, s.put(n)), 200, notes.Available)
	if again.ExpiresAt != st.ExpiresAt {
		t.Error("the repeat changed the lifetime")
	}
	s.wantFiles(t, 1)

	// Opening the pages and asking for the status do not consume the note.
	for _, page := range []string{"/n/", "/m/"} {
		for _, method := range []string{"GET", "HEAD"} {
			r, _ := http.NewRequest(method, s.public+page+encode(n.id[:]), nil)
			r.Header.Set("Sec-Purpose", "prefetch")
			if got := do(t, r); got.code != 200 {
				t.Errorf("%s: %d", page, got.code)
			}
		}
	}
	for _, method := range []string{"GET", "HEAD", "OPTIONS"} {
		r := s.post(n, "read", n.read)
		r.Method = method
		if got := do(t, r); got.code != 404 {
			t.Errorf("%s read: %d", method, got.code)
		}
	}
	s.wantState(t, n, notes.Available)

	wantContent(t, do(t, s.post(n, "read", n.read)), n)
	s.wantFiles(t, 0)
	wantEnded(t, do(t, s.post(n, "read", n.read)), 410, notes.Issued)
	s.wantState(t, n, notes.Issued)
	wantEnded(t, do(t, s.post(n, "revoke", n.manage)), 409, notes.Issued)
	wantStatus(t, do(t, s.put(n)), 200, notes.Issued)
}

func TestCreateOnlyOnInternalListener(t *testing.T) {
	s := newE2E(t)
	n := newTestNote(100)
	r := s.put(n)
	r.URL.Host = strings.TrimPrefix(s.public, "http://")
	wantError(t, do(t, r), 404, "unavailable")
	s.wantFiles(t, 0)
	// And nothing can be read through the internal listener.
	n = s.mustCreate(t, 100, "300")
	for _, op := range []string{"status", "read", "revoke"} {
		r := s.post(n, op, n.read)
		r.URL.Host = strings.TrimPrefix(s.create, "http://")
		r.Host = "create.test.localhost"
		wantError(t, do(t, r), 404, "unavailable")
	}
	s.wantState(t, n, notes.Available)
}

func TestRevoke(t *testing.T) {
	s := newE2E(t)
	n := s.mustCreate(t, 5000, "300")
	wantStatus(t, do(t, s.post(n, "revoke", n.manage)), 200, notes.Revoked)
	wantStatus(t, do(t, s.post(n, "revoke", n.manage)), 200, notes.Revoked)
	wantEnded(t, do(t, s.post(n, "read", n.read)), 410, notes.Revoked)
	s.wantState(t, n, notes.Revoked)
	s.wantFiles(t, 0)
}

func TestExpiry(t *testing.T) {
	s := newE2E(t) // cleanup does not run
	n := s.mustCreate(t, 5000, "1")
	time.Sleep(1100 * time.Millisecond)
	wantEnded(t, do(t, s.post(n, "read", n.read)), 410, notes.Expired)
	wantEnded(t, do(t, s.post(n, "revoke", n.manage)), 409, notes.Expired)
	st := s.wantState(t, n, notes.Expired)
	if *st.EndedAt != st.ExpiresAt {
		t.Error("the end of an expired note is its expiry")
	}

	far := newTestNote(100)
	far.ttl = "252000000000" // after 9999
	wantError(t, do(t, s.put(far)), 422, "invalid_ttl")
	far.ttl = "200000000000" // above the range of time.Duration
	wantStatus(t, do(t, s.put(far)), 201, notes.Available)
}

func TestLinksHaveSeparatePowers(t *testing.T) {
	s := newE2E(t)
	n, other := s.mustCreate(t, 5000, "300"), s.mustCreate(t, 5000, "300")
	var zero, wrong notes.Token
	wrong = n.read
	wrong[31] ^= 1
	for _, tt := range []struct {
		op    string
		token notes.Token
	}{
		{"read", n.manage}, {"revoke", n.read},
		{"read", wrong}, {"revoke", wrong}, {"status", wrong},
		{"read", zero}, {"revoke", zero}, {"status", zero},
		{"read", other.read}, {"revoke", other.manage}, {"status", other.read}, {"status", other.manage},
		// The stored hashes are not tokens.
		{"read", notes.Token(n.read.Hash())}, {"revoke", notes.Token(n.manage.Hash())},
	} {
		wantError(t, do(t, s.post(n, tt.op, tt.token)), 404, "unavailable")
	}
	unknown := newTestNote(0)
	for _, op := range []string{"read", "revoke", "status"} {
		wantError(t, do(t, s.post(unknown, op, unknown.read)), 404, "unavailable")
		wantError(t, do(t, s.post(unknown, op, zero)), 404, "unavailable")
	}
	s.wantState(t, n, notes.Available)
	wantContent(t, do(t, s.post(n, "read", n.read)), n)
	s.wantState(t, other, notes.Available)
}

func TestCreateConflict(t *testing.T) {
	s := newE2E(t)
	n := s.mustCreate(t, 5000, "300")
	for _, change := range []func(*testNote){
		func(c *testNote) { c.read[0]++ },
		func(c *testNote) { c.manage[0]++ },
		func(c *testNote) { c.read, c.manage = c.manage, c.read },
	} {
		c := n
		change(&c)
		wantError(t, do(t, s.put(c)), 409, "conflict")
	}
	s.wantFiles(t, 1)
	wantContent(t, do(t, s.post(n, "read", n.read)), n)
}

func TestParallelCreation(t *testing.T) {
	s := newE2E(t)
	for range 20 {
		n := newTestNote(5000)
		var created, repeated atomic.Int32
		together(10, func() {
			switch got, err := tryDo(s.put(n)); {
			case err == nil && got.code == 201:
				created.Add(1)
			case err == nil && got.code == 200:
				repeated.Add(1)
			default:
				t.Errorf("%d %s, %v", got.code, got.body, err)
			}
		})
		if created.Load() != 1 || repeated.Load() != 9 {
			t.Fatalf("%d created, %d repeated", created.Load(), repeated.Load())
		}
		s.wantFiles(t, 1)
		wantContent(t, do(t, s.post(n, "read", n.read)), n)
	}
}

// together calls fn n times at the same moment.
func together(n int, fn func()) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			<-start
			fn()
		})
	}
	close(start)
	wg.Wait()
}

func (s e2e) reader(t *testing.T, n testNote, delivered *atomic.Int32, states ...notes.State) func() {
	return func() {
		got, err := tryDo(s.post(n, "read", n.read))
		switch {
		case err == nil && got.code == 200 && bytes.Equal(got.body, n.body):
			delivered.Add(1)
			return
		case err == nil && got.code == 410:
			for _, state := range states {
				if strings.Contains(string(got.body), `"state":"`+string(state)+`"`) {
					return
				}
			}
		}
		t.Errorf("read: %d, %d bytes, %v", got.code, len(got.body), err)
	}
}

func TestParallelReads(t *testing.T) {
	s := newE2E(t)
	for range 50 {
		n := s.mustCreate(t, 5000, "300")
		var delivered atomic.Int32
		together(100, s.reader(t, n, &delivered, notes.Issued))
		if got := delivered.Load(); got != 1 {
			t.Fatalf("%d deliveries", got)
		}
		s.wantState(t, n, notes.Issued)
	}
	s.wantFiles(t, 0)
}

func TestReadsAgainstRevocations(t *testing.T) {
	s := newE2E(t)
	won := map[notes.State]int{}
	for i := range 50 {
		n := s.mustCreate(t, 5000, "300")
		var delivered, revoked, turn atomic.Int32
		read := s.reader(t, n, &delivered, notes.Issued, notes.Revoked)
		together(40, func() {
			if turn.Add(1)%2 == 0 {
				read()
				return
			}
			// A read does more work before locking, so without a delay revocations always win.
			time.Sleep(time.Duration(i) * 500 * time.Microsecond)
			got, err := tryDo(s.post(n, "revoke", n.manage))
			switch {
			case err == nil && got.code == 200:
				revoked.Add(1)
			case err != nil || got.code != 409:
				t.Errorf("revoke: %d %s, %v", got.code, got.body, err)
			}
		})
		st := wantOneOf(t, do(t, s.post(n, "status", n.manage)))
		won[st]++
		switch {
		case st == notes.Issued && delivered.Load() == 1 && revoked.Load() == 0:
		case st == notes.Revoked && delivered.Load() == 0 && revoked.Load() == 20:
		default:
			t.Fatalf("state %s, %d deliveries, %d revocations", st, delivered.Load(), revoked.Load())
		}
	}
	t.Logf("winners: %v", won)
	if won[notes.Issued] == 0 || won[notes.Revoked] == 0 {
		t.Error("the race was not exercised")
	}
	s.wantFiles(t, 0)
}

func wantOneOf(t *testing.T, got reply) notes.State {
	t.Helper()
	for _, state := range []notes.State{notes.Issued, notes.Revoked} {
		if strings.Contains(string(got.body), `"state":"`+string(state)+`"`) {
			return state
		}
	}
	t.Fatalf("%d %s", got.code, got.body)
	return ""
}

func TestLargestContainer(t *testing.T) {
	s := newE2E(t)
	n := s.mustCreate(t, notes.MaxContainerSize, "300")
	wantContent(t, do(t, s.post(n, "read", n.read)), n)
}

func TestStorageProblems(t *testing.T) {
	s := newE2E(t)
	n := s.mustCreate(t, 5000, "300")
	file := s.files(t)[0]
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data[:4999], 0o600); err != nil {
		t.Fatal(err)
	}
	wantError(t, do(t, s.post(n, "read", n.read)), 503, "temporarily_unavailable")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	wantError(t, do(t, s.post(n, "read", n.read)), 503, "temporarily_unavailable")
	s.wantState(t, n, notes.Available)
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	wantContent(t, do(t, s.post(n, "read", n.read)), n)
}

func TestStorageFull(t *testing.T) {
	s := newE2E(t)
	small, err := notes.New(databasetest.Open(t, databasetest.New(t)), notes.Options{ContentDir: t.TempDir(), Quota: 10_000})
	if err != nil {
		t.Fatal(err)
	}
	s.testServer = startServer(t, testOptions(small))
	n := newTestNote(9000)
	wantStatus(t, do(t, s.put(n)), 201, notes.Available)
	wantError(t, do(t, s.put(newTestNote(9000))), 507, "storage_full")
	wantContent(t, do(t, s.post(n, "read", n.read)), n)
	wantStatus(t, do(t, s.put(newTestNote(9000))), 201, notes.Available)
}

// readHead sends the read request over conn and returns the body reader after the headers.
func readHead(t *testing.T, conn io.ReadWriter, n testNote) *bufio.Reader {
	t.Helper()
	fmt.Fprintf(conn, "POST /api/notes/%s/read HTTP/1.1\r\nHost: x\r\nContent-Length: 0\r\nAuthorization: Bearer %s\r\n\r\n",
		encode(n.id[:]), encode(n.read[:]))
	br := bufio.NewReaderSize(conn, 1<<10)
	line, err := br.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "HTTP/1.1 200 ") {
		t.Fatalf("%q, %v", line, err)
	}
	for line != "\r\n" {
		if line, err = br.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
	}
	return br
}

func TestDroppedDelivery(t *testing.T) {
	logs := captureLog(t)
	s := newE2E(t)
	n := s.mustCreate(t, notes.MaxContainerSize, "300")
	conn := rawConn(t, s.public)
	_ = conn.SetReadBuffer(16 << 10)
	if _, err := io.ReadFull(readHead(t, conn, n), make([]byte, 1000)); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	eventually(t, "the server did not notice", func() bool { return strings.Contains(logs(), "delivery aborted") })
	wantEnded(t, do(t, s.post(n, "read", n.read)), 410, notes.Issued)
	s.wantState(t, n, notes.Issued)
	s.wantFiles(t, 0)
}

func shortTimeouts(opt *Options) {
	opt.timeouts = defaultTimeouts
	opt.timeouts.request = 300 * time.Millisecond
	opt.timeouts.uploadStall = 500 * time.Millisecond
	opt.timeouts.deliveryStall = 500 * time.Millisecond
}

// A slow client gets everything, although it needs much longer than any single limit.
func TestSlowDelivery(t *testing.T) {
	s := newE2E(t, shortTimeouts)
	n := s.mustCreate(t, notes.MaxContainerSize, "300")
	conn := rawConn(t, s.public)
	start := time.Now()
	body := readHead(t, conn, n)
	// With a write buffer that grows, single writes would wait longer than the stall limit.
	got, err := io.ReadAll(&slowReader{io.LimitReader(body, int64(len(n.body))), 16 << 10, 10 * time.Millisecond})
	if err != nil || !bytes.Equal(got, n.body) {
		t.Fatalf("%d of %d bytes, %v", len(got), len(n.body), err)
	}
	if took := time.Since(start); took < 5*time.Second {
		t.Errorf("only %v: the limits were not exceeded", took)
	}
	// The limits of the delivery do not stay on the connection.
	time.Sleep(time.Second)
	fmt.Fprintf(conn, "GET /healthz HTTP/1.1\r\nHost: x\r\n\r\n")
	if line, err := body.ReadString('\n'); err != nil || line != "HTTP/1.1 200 OK\r\n" {
		t.Errorf("next request: %q, %v", line, err)
	}
}

func TestStalledDelivery(t *testing.T) {
	logs := captureLog(t)
	s := newE2E(t, shortTimeouts)
	n := s.mustCreate(t, notes.MaxContainerSize, "300")
	conn := rawConn(t, s.public)
	_ = conn.SetReadBuffer(16 << 10)
	body := readHead(t, conn, n)
	eventually(t, "the stalled client was not dropped", func() bool { return strings.Contains(logs(), "delivery aborted") })
	if got, err := io.Copy(io.Discard, body); err == nil && got >= int64(len(n.body)) {
		t.Error("the client got everything")
	}
	wantEnded(t, do(t, s.post(n, "read", n.read)), 410, notes.Issued)
}

func TestTotalTimeouts(t *testing.T) {
	logs := captureLog(t)
	s := newE2E(t, func(opt *Options) {
		opt.timeouts = defaultTimeouts
		opt.timeouts.upload = time.Second
		opt.timeouts.delivery = time.Second
	})
	// Steady progress does not extend the total limits.
	n := newTestNote(1000)
	start := time.Now()
	got, err := tryDo(s.putRequest(n, &slowReader{bytes.NewReader(n.body), 1, 20 * time.Millisecond}))
	if err == nil && got.code != 408 || time.Since(start) > 5*time.Second {
		t.Errorf("upload: %d, %v", got.code, err)
	}
	n = s.mustCreate(t, notes.MaxContainerSize, "300")
	conn := rawConn(t, s.public)
	_ = conn.SetReadBuffer(16 << 10)
	_, _ = io.Copy(io.Discard, &slowReader{readHead(t, conn, n), 64 << 10, 10 * time.Millisecond})
	eventually(t, "delivery was not stopped", func() bool { return strings.Contains(logs(), "delivery aborted") })
}

func TestSlowUpload(t *testing.T) {
	s := newE2E(t, shortTimeouts)
	n := newTestNote(60)
	if got := do(t, s.putRequest(n, &slowReader{bytes.NewReader(n.body), 1, 30 * time.Millisecond})); got.code != 201 {
		t.Fatalf("%d %s", got.code, got.body)
	}
	wantContent(t, do(t, s.post(n, "read", n.read)), n)
}

func TestInterruptedUploads(t *testing.T) {
	s := newE2E(t, shortTimeouts, func(opt *Options) { opt.MaxUploads = 1 })
	n := newTestNote(100_000)
	for name, end := range map[string]func(conn interface{ CloseWrite() error }){
		"stalled": func(interface{ CloseWrite() error }) {},
		"closed":  func(conn interface{ CloseWrite() error }) { _ = conn.CloseWrite() },
	} {
		t.Run(name, func(t *testing.T) {
			conn := rawConn(t, s.create)
			if _, err := conn.Write(append([]byte(s.putHead(n)), n.body[:50_000]...)); err != nil {
				t.Fatal(err)
			}
			end(conn)
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if want := map[string]int{"stalled": 408, "closed": 400}[name]; err != nil || resp.StatusCode != want {
				t.Fatalf("%+v, %v; want %d", resp, err, want)
			}
			s.wantFiles(t, 0)
			wantError(t, do(t, s.post(n, "status", n.read)), 404, "unavailable")
		})
	}
	// The slot is free, and the author may repeat the request.
	wantStatus(t, do(t, s.put(n)), 201, notes.Available)
	wantContent(t, do(t, s.post(n, "read", n.read)), n)
}

// A client that leaves right after asking for a revocation does not cancel it.
func TestRevocationOutlivesClient(t *testing.T) {
	s := newE2E(t)
	for range 20 {
		n := s.mustCreate(t, 100, "300")
		conn := rawConn(t, s.public)
		fmt.Fprintf(conn, "POST /api/notes/%s/revoke HTTP/1.1\r\nHost: x\r\nContent-Length: 0\r\nAuthorization: Bearer %s\r\n\r\n",
			encode(n.id[:]), encode(n.manage[:]))
		conn.Close()
		eventually(t, "not revoked", func() bool {
			return strings.Contains(string(do(t, s.post(n, "status", n.manage)).body), `"revoked"`)
		})
	}
}

// wantNoSecrets looks for the secrets of a note in all forms they could be logged in.
func wantNoSecrets(t *testing.T, logs string, n testNote) {
	t.Helper()
	readHash, manageHash := n.read.Hash(), n.manage.Hash()
	secrets := map[string][]byte{"read token": n.read[:], "manage token": n.manage[:], "read hash": readHash[:], "manage hash": manageHash[:]}
	if len(n.body) >= 40 {
		secrets["content"] = n.body[8:40]
	}
	for name, b := range secrets {
		for form, text := range map[string]string{
			"base64url": encode(b)[:20], "hex": hex.EncodeToString(b[:8]), "bytes": strings.Trim(fmt.Sprint(b[:6]), "[]"),
			"words": fmt.Sprintf("%#x, %#x, %#x", b[0], b[1], b[2]),
		} {
			if strings.Contains(strings.ToLower(logs), strings.ToLower(text)) {
				t.Errorf("the log contains the %s as %s", name, form)
			}
		}
	}
	for _, text := range []string{"Bearer", "Authorization", "Sweepy-", "#v1.", "127.0.0.1"} {
		if strings.Contains(logs, text) {
			t.Errorf("the log contains %q", text)
		}
	}
}

func TestLogsHaveNoSecrets(t *testing.T) {
	logs := captureLog(t)
	s := newE2E(t, shortTimeouts, func(opt *Options) { opt.PublicRate = 60 })
	slog.Info("log is captured")
	n := s.mustCreate(t, 5000, "300")
	do(t, s.put(n)) // repeat
	conflict := n
	conflict.read, conflict.manage = n.manage, n.read
	do(t, s.put(conflict))
	forbidden := s.put(n)
	forbidden.Header.Set("Origin", "https://evil.example/"+encode(n.read[:]))
	do(t, forbidden)
	for _, op := range []string{"status", "read", "read", "revoke", "unknown"} {
		do(t, s.post(n, op, n.read))
		do(t, s.post(n, op, n.manage))
	}
	// Secrets in the wrong places.
	for _, path := range []string{
		"/n/" + encode(n.read[:]), "/n/" + encode(n.id[:]) + "?" + encode(n.read[:]), "/" + encode(n.read[:]),
		"/api/notes/" + encode(n.read[:]) + "/read", "/api/" + encode(n.manage[:]), "/n/" + encode(n.id[:]) + "//" + encode(n.read[:]),
	} {
		for _, method := range []string{"GET", "POST", encode(n.read[:])} {
			r, err := http.NewRequest(method, s.public+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			r.Header.Set("Authorization", "Bearer "+encode(n.read[:]))
			do(t, r)
		}
	}
	// Malformed requests, interrupted transfers, storage failures, the rate limit.
	conn := rawConn(t, s.public)
	fmt.Fprintf(conn, "POST /%s HTTP/9.9\r\n%s\r\n\r\n", encode(n.read[:]), encode(n.read[:]))
	_, _ = io.Copy(io.Discard, conn)
	m := newTestNote(5000)
	_, _ = tryDo(s.putRequest(m, io.MultiReader(bytes.NewReader(m.body[:2000]), &slowReader{bytes.NewReader(m.body[2000:]), 1, time.Second})))
	m = s.mustCreate(t, 5000, "300")
	for _, file := range s.files(t) {
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
	do(t, s.post(m, "read", m.read))
	for range 100 {
		do(t, s.post(m, "status", m.read))
	}
	text := logs()
	for _, want := range []string{
		"log is captured", `"route":"POST /api/notes/{id}/read"`, `"id":"` + encode(n.id[:]) + `"`,
		`"code":201`, `"code":200`, `"code":403`, `"code":404`, `"code":409`, `"code":410`, `"code":429`, `"code":503`,
		`"method":"OTHER"`, "content cannot be opened",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the log does not contain %s", want)
		}
	}
	wantNoSecrets(t, text, n)
	wantNoSecrets(t, text, m)
}
