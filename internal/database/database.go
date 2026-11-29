// Package database opens PostgreSQL, applies migrations and guards against a second
// running copy of the service.
package database

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrLocked means that another copy of the service is running.
var ErrLocked = errors.New("another copy of the service is using this database")

// lockKey is an arbitrary constant that identifies the advisory lock of the service.
const lockKey int64 = 0x5357505900000001

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Open connects to the database. Errors never contain the password.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		// The parse error may quote parts of the URL.
		return nil, errors.New("DATABASE_URL is invalid")
	}
	params := cfg.ConnConfig.RuntimeParams
	// The "issued" state must survive a crash before any content is sent.
	params["synchronous_commit"] = "on"
	params["lock_timeout"] = "10s"
	params["statement_timeout"] = "30s"
	params["idle_in_transaction_session_timeout"] = "30s"

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to database: %w", err)
	}
	return pool, nil
}

// Lock is held by the only running copy of the service.
type Lock struct {
	conn *pgx.Conn
	stop context.CancelFunc
	done chan struct{}
	lost chan struct{}
}

// Acquire takes the lock, waiting up to wait for a previous copy to finish.
func Acquire(ctx context.Context, pool *pgxpool.Pool, wait time.Duration) (*Lock, error) {
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
	if err != nil {
		return nil, fmt.Errorf("connect for lock: %w", err)
	}
	for deadline := time.Now().Add(wait); ; {
		var ok bool
		err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lockKey).Scan(&ok)
		if err == nil && ok {
			break
		}
		if err == nil && time.Now().After(deadline) {
			err = ErrLocked
		}
		if err == nil {
			select {
			case <-ctx.Done():
				err = ctx.Err()
			case <-time.After(200 * time.Millisecond):
				continue
			}
		}
		closeConn(conn)
		return nil, err
	}
	watchCtx, stop := context.WithCancel(context.Background())
	l := &Lock{conn: conn, stop: stop, done: make(chan struct{}), lost: make(chan struct{})}
	go l.watch(watchCtx)
	return l, nil
}

// Lost is closed when the connection that holds the lock breaks. The service must stop then.
func (l *Lock) Lost() <-chan struct{} { return l.lost }

// Release gives the lock up.
func (l *Lock) Release() {
	l.stop()
	<-l.done
	closeConn(l.conn)
}

func (l *Lock) watch(ctx context.Context) {
	defer close(l.done)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := l.conn.Ping(pingCtx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			close(l.lost)
			return
		}
	}
}

// Locked tells whether any copy of the service holds the lock, without taking it.
func Locked(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	var held bool
	err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_locks
		WHERE locktype = 'advisory' AND granted AND objsubid = 1
		AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
		AND (classid::bigint << 32) | objid::bigint = $1)`, lockKey).Scan(&held)
	if err != nil {
		return false, fmt.Errorf("find lock: %w", err)
	}
	return held, nil
}

func closeConn(conn *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = conn.Close(ctx)
}

// Migrate applies missing migrations. The caller must hold the lock.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	if _, err := pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    integer PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT clock_timestamp()
	)`); err != nil {
		return fmt.Errorf("prepare migrations: %w", err)
	}
	var current int
	if err := pool.QueryRow(ctx, "SELECT coalesce(max(version), 0) FROM schema_migrations").Scan(&current); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	names, err := fs.Glob(migrationFiles, "migrations/*.sql") // sorted by name
	if err != nil {
		return err
	}
	if current > len(names) {
		return fmt.Errorf("database schema version %d is newer than this program supports (%d)", current, len(names))
	}
	for i, name := range names {
		version := i + 1
		base := strings.TrimPrefix(name, "migrations/")
		if prefix, _, _ := strings.Cut(base, "_"); prefix != fmt.Sprintf("%04s", strconv.Itoa(version)) {
			return fmt.Errorf("migration %s is out of sequence", base)
		}
		if version <= current {
			continue
		}
		sql, err := migrationFiles.ReadFile(name)
		if err != nil {
			return err
		}
		err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "INSERT INTO schema_migrations (version) VALUES ($1)", version)
			return err
		})
		if err != nil {
			return fmt.Errorf("migration %s: %w", base, err)
		}
	}
	return nil
}
