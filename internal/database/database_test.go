package database

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	base := os.Getenv("SWEEPY_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("SWEEPY_TEST_DATABASE_URL is not set; use make check-db")
	}
	ctx := context.Background()
	admin, err := Open(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	name := "test_" + strings.ToLower(rand.Text())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	pool, err := Open(ctx, strings.Replace(base, "/postgres?", "/"+name+"?", 1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		if _, err := admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
		admin.Close()
	})
	return pool
}

func TestMigrate(t *testing.T) {
	ctx, pool := context.Background(), testPool(t)
	for range 2 {
		if err := Migrate(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	var applied int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM schema_migrations").Scan(&applied); err != nil || applied != 1 {
		t.Errorf("%d migrations applied, %v", applied, err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO schema_migrations (version) VALUES (999)"); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, pool); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Errorf("newer schema accepted: %v", err)
	}
}

func TestSessionSettings(t *testing.T) {
	pool := testPool(t)
	var commit string
	if err := pool.QueryRow(context.Background(), "SHOW synchronous_commit").Scan(&commit); err != nil || commit != "on" {
		t.Errorf("synchronous_commit = %q, %v", commit, err)
	}
}

func TestLockIsExclusive(t *testing.T) {
	ctx, pool := context.Background(), testPool(t)
	wantLocked := func(want bool) {
		t.Helper()
		if held, err := Locked(ctx, pool); err != nil || held != want {
			t.Errorf("locked = %v, %v; want %v", held, err, want)
		}
	}
	wantLocked(false)
	if _, err := Acquire(ctx, testPool(t), 0); err != nil {
		t.Fatal(err)
	}
	wantLocked(false) // the lock of another database
	first, err := Acquire(ctx, pool, 0)
	if err != nil {
		t.Fatal(err)
	}
	wantLocked(true)
	if _, err := Acquire(ctx, pool, 300*time.Millisecond); !errors.Is(err, ErrLocked) {
		t.Errorf("second lock: %v", err)
	}
	// A waiting copy starts when the first one stops.
	time.AfterFunc(500*time.Millisecond, first.Release)
	second, err := Acquire(ctx, pool, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	second.Release()
	wantLocked(false)
}

func TestLostLockIsReported(t *testing.T) {
	ctx, pool := context.Background(), testPool(t)
	lock, err := Acquire(ctx, pool, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if _, err := pool.Exec(ctx, "SELECT pg_terminate_backend(pid) FROM pg_locks WHERE locktype = 'advisory' AND database = (SELECT oid FROM pg_database WHERE datname = current_database())"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-lock.Lost():
	case <-time.After(15 * time.Second):
		t.Error("lost lock was not reported")
	}
}
