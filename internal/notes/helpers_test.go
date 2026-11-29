package notes

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sweepy/internal/database/databasetest"
)

func openService(t *testing.T, url, dir string) *Service {
	t.Helper()
	s, err := New(databasetest.Open(t, url), Options{ContentDir: dir, Quota: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newService(t *testing.T) *Service {
	t.Helper()
	return openService(t, databasetest.New(t), t.TempDir())
}

// testNote is a note together with the secrets of its author.
type testNote struct {
	id           ID
	read, manage Token
	body         []byte
	ttl          int64
}

func newTestNote(ttl int64) testNote {
	n := testNote{ttl: ttl, body: make([]byte, 5000)}
	for _, b := range [][]byte{n.id[:], n.read[:], n.manage[:], n.body} {
		rand.Read(b)
	}
	return n
}

func (n testNote) params() NewNote {
	return NewNote{
		ID: n.id, ReadHash: n.read.Hash(), ManageHash: n.manage.Hash(),
		TTL: n.ttl, Size: int64(len(n.body)), Body: bytes.NewReader(n.body),
	}
}

func create(t *testing.T, s *Service, ttl int64) testNote {
	t.Helper()
	n := newTestNote(ttl)
	st, created, err := s.Create(context.Background(), n.params())
	if err != nil || !created || st.State != Available {
		t.Fatalf("create: %+v, %v, %v", st, created, err)
	}
	return n
}

// mustRead expects a complete delivery.
func mustRead(t *testing.T, s *Service, n testNote) {
	t.Helper()
	d, err := s.Read(context.Background(), n.id, n.read)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	checkDelivery(t, d, n)
}

func checkDelivery(t *testing.T, d Delivery, n testNote) {
	t.Helper()
	defer d.Content.Close()
	got, err := io.ReadAll(d.Content)
	if err != nil || d.Size != int64(len(n.body)) || !bytes.Equal(got, n.body) {
		t.Errorf("delivered %d of %d bytes, equal %v, error %v", len(got), d.Size, bytes.Equal(got, n.body), err)
	}
}

// wantEnded expects the operation to be refused because of the state.
func wantEnded(t *testing.T, err error, want State) {
	t.Helper()
	var ended *EndedError
	if !errors.As(err, &ended) || ended.Status.State != want {
		t.Fatalf("error = %v, want ended with state %s", err, want)
	}
}

func wantState(t *testing.T, s *Service, n testNote, want State) Status {
	t.Helper()
	st, err := s.Status(context.Background(), n.id, n.manage)
	if err != nil || st.State != want {
		t.Fatalf("status = %+v, %v; want %s", st, err, want)
	}
	return st
}

func wantUnavailable(t *testing.T, s *Service, n testNote) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.Status(ctx, n.id, n.manage); !errors.Is(err, ErrUnavailable) {
		t.Errorf("status error = %v, want unavailable", err)
	}
	if _, err := s.Read(ctx, n.id, n.read); !errors.Is(err, ErrUnavailable) {
		t.Errorf("read error = %v, want unavailable", err)
	}
	if _, err := s.Revoke(ctx, n.id, n.manage); !errors.Is(err, ErrUnavailable) {
		t.Errorf("revoke error = %v, want unavailable", err)
	}
}

// wantFiles checks the number of files and the accounted space.
func wantFiles(t *testing.T, s *Service, want int) {
	t.Helper()
	count, size := 0, int64(0)
	for _, dir := range []string{noteDir, tempDir} {
		entries, err := os.ReadDir(filepath.Join(s.content.root, dir))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			info, err := e.Info()
			if err != nil {
				t.Fatal(err)
			}
			count++
			size += info.Size()
		}
	}
	s.content.mu.Lock()
	defer s.content.mu.Unlock()
	if count != want || s.content.stored != size || len(s.content.inFlight) != 0 {
		t.Fatalf("%d files (want %d), %d bytes (accounted %d), %d in flight",
			count, want, size, s.content.stored, len(s.content.inFlight))
	}
}

func cleanup(t *testing.T, s *Service) {
	t.Helper()
	if err := s.Cleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// shift moves a note into the past, as if the given time had passed.
func shift(t *testing.T, s *Service, n testNote, by time.Duration) {
	t.Helper()
	tag, err := s.pool.Exec(context.Background(), `
		UPDATE notes SET created_at = created_at - $2::interval, expires_at = expires_at - $2::interval,
			ended_at = ended_at - $2::interval WHERE id = $1`, n.id[:], by)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatal(tag, err)
	}
}

func contentKey(t *testing.T, s *Service, n testNote) string {
	t.Helper()
	r, _, err := lookup(context.Background(), s.pool, n.id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hex.DecodeString(r.contentKey); err != nil {
		t.Fatal(err)
	}
	return r.contentKey
}

func failAt(step string, err error) func(string) error {
	return func(name string) error {
		if name == step {
			return err
		}
		return nil
	}
}
