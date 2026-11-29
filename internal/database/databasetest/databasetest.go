// Package databasetest provides databases for tests.
package databasetest

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"sweepy/internal/database"
)

// New creates an empty database. Tests that need it run through "make check-db".
func New(t *testing.T) (url string) {
	t.Helper()
	base := os.Getenv("SWEEPY_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("SWEEPY_TEST_DATABASE_URL is not set; use make check-db")
	}
	ctx := context.Background()
	admin, err := database.Open(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	name := "test_" + strings.ToLower(rand.Text())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
		admin.Close()
	})
	return strings.Replace(base, "/postgres?", "/"+name+"?", 1)
}

// Open connects to a database made by New and applies the migrations.
func Open(t *testing.T, url string) *pgxpool.Pool {
	t.Helper()
	pool, err := database.Open(context.Background(), url+"&pool_max_conns=100")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := database.Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	return pool
}
