package notes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"sweepy/internal/database/databasetest"
)

var ctx = context.Background()

func TestReadOnce(t *testing.T) {
	s := newService(t)
	n := create(t, s, 300)
	wantFiles(t, s, 1)
	st := wantState(t, s, n, Available)
	if st.EndedAt != nil || st.ExpiresAt.Sub(st.ServerTime) > 300*time.Second || st.ExpiresAt.Sub(st.ServerTime) < 290*time.Second {
		t.Errorf("status %+v", st)
	}
	mustRead(t, s, n)
	wantFiles(t, s, 0)
	_, err := s.Read(ctx, n.id, n.read)
	wantEnded(t, err, Issued)
	_, err = s.Revoke(ctx, n.id, n.manage)
	wantEnded(t, err, Issued)
	if st := wantState(t, s, n, Issued); st.EndedAt == nil || st.EndedAt.After(st.ServerTime) {
		t.Errorf("status %+v", st)
	}
}

func TestRevoke(t *testing.T) {
	s := newService(t)
	n := create(t, s, 300)
	for range 2 {
		if st, err := s.Revoke(ctx, n.id, n.manage); err != nil || st.State != Revoked || st.EndedAt == nil {
			t.Fatalf("revoke: %+v, %v", st, err)
		}
	}
	wantFiles(t, s, 0)
	_, err := s.Read(ctx, n.id, n.read)
	wantEnded(t, err, Revoked)
}

func TestTokensAreSeparate(t *testing.T) {
	s := newService(t)
	n, other := create(t, s, 300), create(t, s, 300)
	if _, err := s.Read(ctx, n.id, n.manage); !errors.Is(err, ErrUnavailable) {
		t.Errorf("read with the management token: %v", err)
	}
	if _, err := s.Revoke(ctx, n.id, n.read); !errors.Is(err, ErrUnavailable) {
		t.Errorf("revoke with the read token: %v", err)
	}
	for _, token := range []Token{{}, other.read, other.manage} {
		if _, err := s.Status(ctx, n.id, token); !errors.Is(err, ErrUnavailable) {
			t.Errorf("status with a wrong token: %v", err)
		}
		if _, err := s.Read(ctx, n.id, token); !errors.Is(err, ErrUnavailable) {
			t.Errorf("read with a wrong token: %v", err)
		}
		if _, err := s.Revoke(ctx, n.id, token); !errors.Is(err, ErrUnavailable) {
			t.Errorf("revoke with a wrong token: %v", err)
		}
	}
	for _, token := range []Token{n.read, n.manage} {
		if st, err := s.Status(ctx, n.id, token); err != nil || st.State != Available {
			t.Errorf("status: %+v, %v", st, err)
		}
	}
	wantUnavailable(t, s, newTestNote(1))
	mustRead(t, s, n)
}

func TestTokenIsNotPrinted(t *testing.T) {
	token := newTestNote(1).read
	for _, s := range []string{fmt.Sprint(token), fmt.Sprintf("%v %+v %#v %s", token, token, token, token)} {
		if strings.Contains(s, fmt.Sprint(token[0])+" ") || !strings.Contains(s, "[token]") {
			t.Errorf("token printed as %q", s)
		}
	}
}

func TestExpiryWithoutCleanup(t *testing.T) {
	s := newService(t)
	n := create(t, s, 1)
	time.Sleep(1100 * time.Millisecond)
	_, err := s.Read(ctx, n.id, n.read)
	wantEnded(t, err, Expired)
	_, err = s.Revoke(ctx, n.id, n.manage)
	wantEnded(t, err, Expired)
	st := wantState(t, s, n, Expired)
	if !st.EndedAt.Equal(st.ExpiresAt) {
		t.Errorf("ended at %v, expired at %v", st.EndedAt, st.ExpiresAt)
	}
	wantFiles(t, s, 1)

	time.Sleep(200 * time.Millisecond)
	cleanup(t, s)
	wantFiles(t, s, 0)
	if after := wantState(t, s, n, Expired); !after.EndedAt.Equal(*st.EndedAt) {
		t.Errorf("cleanup changed the end from %v to %v", st.EndedAt, after.EndedAt)
	}
}

// A delivery that started in time completes after the expiry and the cleanup.
func TestDeliverySurvivesExpiry(t *testing.T) {
	s := newService(t)
	n := create(t, s, 1)
	d, err := s.Read(ctx, n.id, n.read)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	cleanup(t, s)
	checkDelivery(t, d, n)
	wantState(t, s, n, Issued)
}

func TestLifetimeLimits(t *testing.T) {
	s := newService(t)
	var left int64
	if err := s.pool.QueryRow(ctx, "SELECT extract(epoch FROM $1 - clock_timestamp())::bigint", maxExpiry).Scan(&left); err != nil {
		t.Fatal(err)
	}
	for _, ttl := range []int64{0, -1, math.MinInt64, math.MaxInt64, MaxTTL, MaxTTL + 1, left + 5} {
		if _, _, err := s.Create(ctx, newTestNote(ttl).params()); !errors.Is(err, ErrInvalidTTL) {
			t.Errorf("TTL %d: %v", ttl, err)
		}
	}
	wantFiles(t, s, 0)
	for _, ttl := range []int64{1, 400 * 365 * 86400, left - 5} {
		n := create(t, s, ttl)
		st, err := s.Status(ctx, n.id, n.read)
		if err != nil {
			t.Fatal(err)
		}
		if got := st.ExpiresAt.Unix() - st.ServerTime.Unix(); got < ttl-2 || got > ttl {
			t.Errorf("TTL %d became %d", ttl, got)
		}
	}
}

func TestRepeatedCreate(t *testing.T) {
	s := newService(t)
	n := create(t, s, 300)
	first := wantState(t, s, n, Available)

	again := n.params()
	again.TTL = 9999
	again.Body = strings.NewReader("must not be read")
	st, created, err := s.Create(ctx, again)
	if err != nil || created || !st.ExpiresAt.Equal(first.ExpiresAt) {
		t.Fatalf("repeat: %+v, %v, %v", st, created, err)
	}
	for _, change := range []func(*NewNote){
		func(p *NewNote) { p.ReadHash[0] ^= 1 },
		func(p *NewNote) { p.ManageHash[0] ^= 1 },
	} {
		p := n.params()
		change(&p)
		if _, _, err := s.Create(ctx, p); !errors.Is(err, ErrConflict) {
			t.Errorf("changed hash: %v", err)
		}
	}
	wantFiles(t, s, 1)
	mustRead(t, s, n)
	if st, created, err := s.Create(ctx, n.params()); err != nil || created || st.State != Issued {
		t.Errorf("repeat after issue: %+v, %v, %v", st, created, err)
	}
	wantFiles(t, s, 0)
}

func TestInvalidCreate(t *testing.T) {
	s := newService(t)
	for name, tt := range map[string]struct {
		change func(*NewNote)
		want   error
	}{
		"same hashes": {func(p *NewNote) { p.ManageHash = p.ReadHash }, ErrInvalid},
		"too small":   {func(p *NewNote) { p.Size = MinContainerSize - 1 }, ErrInvalid},
		"too large":   {func(p *NewNote) { p.Size = MaxContainerSize + 1 }, ErrInvalid},
		"short body":  {func(p *NewNote) { p.Size++ }, ErrIncomplete},
		"long body":   {func(p *NewNote) { p.Size-- }, ErrIncomplete},
	} {
		p := newTestNote(300).params()
		tt.change(&p)
		if _, _, err := s.Create(ctx, p); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v", name, err)
		}
		wantFiles(t, s, 0)
	}
}

func TestLargestContainer(t *testing.T) {
	s := newService(t)
	n := newTestNote(300)
	n.body = bytes.Repeat([]byte{7}, MaxContainerSize)
	if _, _, err := s.Create(ctx, n.params()); err != nil {
		t.Fatal(err)
	}
	mustRead(t, s, n)
}

func TestQuota(t *testing.T) {
	s := newService(t)
	n := create(t, s, 300)
	s.content.quota = int64(len(n.body)) + 4999
	if _, _, err := s.Create(ctx, newTestNote(300).params()); !errors.Is(err, ErrStorageFull) {
		t.Fatalf("over quota: %v", err)
	}
	wantFiles(t, s, 1)
	// Reading and cleanup keep working, and reading frees the space.
	cleanup(t, s)
	mustRead(t, s, n)
	create(t, s, 300)
}

func TestQuotaCountsUploadsInProgress(t *testing.T) {
	s := newService(t)
	s.content.quota = 9999
	inside := false
	s.step = func(name string) error {
		if name == "create:opened" && !inside {
			inside = true
			if _, _, err := s.Create(ctx, newTestNote(300).params()); !errors.Is(err, ErrStorageFull) {
				t.Errorf("second upload: %v", err)
			}
		}
		return nil
	}
	create(t, s, 300)
}

func TestFreeSpaceLimit(t *testing.T) {
	s := newService(t)
	n := create(t, s, 300)
	s.content.minFree = 1000
	s.content.free = func() (int64, error) { return 5999, nil }
	if _, _, err := s.Create(ctx, newTestNote(300).params()); !errors.Is(err, ErrStorageFull) {
		t.Fatalf("low space: %v", err)
	}
	cleanup(t, s)
	mustRead(t, s, n)
	s.content.free = func() (int64, error) { return 6000, nil }
	create(t, s, 300)
}

func TestUsedSpaceIsFoundAtStart(t *testing.T) {
	url, dir := databasetest.New(t), t.TempDir()
	n := create(t, openService(t, url, dir), 300)
	s := openService(t, url, dir)
	wantFiles(t, s, 1)
	mustRead(t, s, n)
	wantFiles(t, s, 0)
}

func TestForgetStatuses(t *testing.T) {
	const week = 7 * 24 * time.Hour
	s := newService(t)
	issued, revoked, expired := create(t, s, 300), create(t, s, 300), create(t, s, 300)
	live := create(t, s, 300*86400)
	mustRead(t, s, issued)
	if _, err := s.Revoke(ctx, revoked.id, revoked.manage); err != nil {
		t.Fatal(err)
	}
	ended := []testNote{issued, revoked, expired}
	shift(t, s, issued, week-10*time.Second)
	shift(t, s, revoked, week-10*time.Second)
	shift(t, s, expired, week+290*time.Second)
	shift(t, s, live, 2*week)
	cleanup(t, s)
	for _, n := range ended {
		if _, err := s.Status(ctx, n.id, n.read); err != nil {
			t.Errorf("before seven days: %v", err)
		}
	}
	for _, n := range ended {
		shift(t, s, n, 10*time.Second)
		wantUnavailable(t, s, n) // even before cleanup
		if _, _, err := s.Create(ctx, n.params()); !errors.Is(err, ErrConflict) {
			t.Errorf("create over a forgotten note: %v", err)
		}
	}
	cleanup(t, s)
	var rows int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM notes").Scan(&rows); err != nil || rows != 1 {
		t.Errorf("%d rows left, %v", rows, err)
	}
	mustRead(t, s, live)
}

func TestExpiryCleanupIsBatched(t *testing.T) {
	s := newService(t)
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO notes (id, read_hash, manage_hash, content_key, content_size, state, created_at, expires_at)
		SELECT decode(lpad(to_hex(i), 32, '0'), 'hex'), sha256('r'), sha256('m'), i::text, 1, 'available',
			clock_timestamp() - interval '1 hour', clock_timestamp() - interval '1 minute'
		FROM generate_series(1, 2500) i`); err != nil {
		t.Fatal(err)
	}
	cleanup(t, s)
	var rows int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM notes WHERE state = 'expired' AND ended_at = expires_at").Scan(&rows); err != nil || rows != 2500 {
		t.Errorf("%d rows expired, %v", rows, err)
	}
}

func TestCloseAll(t *testing.T) {
	s := newService(t)
	open1, open2, issued, expired := create(t, s, 300), create(t, s, 300), create(t, s, 300), create(t, s, 300)
	mustRead(t, s, issued)
	shift(t, s, expired, time.Hour)
	orphan := s.content.path(noteDir, strings.Repeat("0", 32))
	if err := os.WriteFile(orphan, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	closed, err := s.CloseAll(ctx)
	if err != nil || closed != 2 {
		t.Fatalf("closed %d, %v", closed, err)
	}
	wantFiles(t, s, 0)
	for _, n := range []testNote{open1, open2} {
		_, err := s.Read(ctx, n.id, n.read)
		wantEnded(t, err, Closed)
	}
	wantState(t, s, issued, Issued)
	wantState(t, s, expired, Expired)
	if closed, err := s.CloseAll(ctx); err != nil || closed != 0 {
		t.Errorf("second run closed %d, %v", closed, err)
	}
}

// A database backup that still lists an issued note as available must not revive it.
func TestRestoredDatabase(t *testing.T) {
	s := newService(t)
	issued, revoked := create(t, s, 300), create(t, s, 300)
	if _, err := s.pool.Exec(ctx, "CREATE TABLE backup AS TABLE notes"); err != nil {
		t.Fatal(err)
	}
	// The files stay, as if their removal had failed.
	s.step = failAt("remove", errors.New("injected"))
	mustRead(t, s, issued)
	if _, err := s.Revoke(ctx, revoked.id, revoked.manage); err != nil {
		t.Fatal(err)
	}
	s.step = failAt("", nil)
	wantFiles(t, s, 2)
	if _, err := s.pool.Exec(ctx, "TRUNCATE notes; INSERT INTO notes TABLE backup"); err != nil {
		t.Fatal(err)
	}
	wantState(t, s, issued, Available)
	if closed, err := s.CloseAll(ctx); err != nil || closed != 2 {
		t.Fatalf("closed %d, %v", closed, err)
	}
	wantFiles(t, s, 0)
	for _, n := range []testNote{issued, revoked} {
		_, err := s.Read(ctx, n.id, n.read)
		wantEnded(t, err, Closed)
	}
}

func TestUploadTimeoutIsBelowGrace(t *testing.T) {
	if UploadTimeout >= orphanGrace {
		t.Error("cleanup could remove an upload in progress")
	}
}
