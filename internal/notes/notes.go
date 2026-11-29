// Package notes implements the note lifecycle of docs/protocol.md: metadata in PostgreSQL,
// encrypted contents in files. Only one copy of the service may use the storage.
package notes

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Limits of the protocol.
const (
	MinContainerSize = 39
	MaxContainerSize = 26_221_144
	MaxTTL           = 999_999_999_999 // seconds, 12 digits
)

const (
	// UploadTimeout limits one creation. It must stay below orphanGrace.
	UploadTimeout = 10 * time.Minute
	// orphanGrace protects a file whose row may not be committed yet.
	orphanGrace = time.Hour
	// statusRetention uses hours, because an SQL or calendar day may be shorter or longer.
	statusRetention = 7 * 24 * time.Hour
)

// maxExpiry is the last moment the formats in use can represent safely.
var maxExpiry = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)

var (
	// ErrUnavailable covers unknown and removed notes and wrong tokens alike.
	ErrUnavailable = errors.New("note is unavailable")
	// ErrConflict means that the identifier belongs to another note.
	ErrConflict = errors.New("note identifier is already used")
	// ErrInvalid means that the parameters of a new note are malformed.
	ErrInvalid = errors.New("invalid note")
	// ErrInvalidTTL means that the lifetime cannot be represented.
	ErrInvalidTTL = errors.New("invalid lifetime")
	// ErrIncomplete means that the body does not have the announced size.
	ErrIncomplete = errors.New("content does not match the announced size")
	// ErrStorageFull means that the quota or the free space is exhausted.
	ErrStorageFull = errors.New("storage is full")
	// ErrContent means that the content cannot be opened. The state did not change.
	ErrContent = errors.New("content is temporarily unavailable")
)

// EndedError reports that the note reached a final state before the operation.
type EndedError struct{ Status Status }

func (e *EndedError) Error() string { return "note has ended: " + string(e.Status.State) }

// ID identifies a note. It is not secret.
type ID [16]byte

// Token gives access to a note. It must never be logged.
type Token [32]byte

// Hash is the SHA-256 of a token, the only form the server stores.
type Hash [32]byte

// Hash returns the stored form of the token.
func (t Token) Hash() Hash { return sha256.Sum256(t[:]) }

// String and LogValue prevent accidental logging. GoString covers %#v.
func (Token) String() string       { return "[token]" }
func (Token) GoString() string     { return "[token]" }
func (Token) LogValue() slog.Value { return slog.StringValue("[token]") }

// State is a state of the note lifecycle.
type State string

// States of a note. All but Available are final.
const (
	Available State = "available"
	Issued    State = "issued"
	Revoked   State = "revoked"
	Expired   State = "expired"
	Closed    State = "closed"
)

// Status is what the holder of a valid link may know.
type Status struct {
	State      State
	ServerTime time.Time
	ExpiresAt  time.Time
	EndedAt    *time.Time
}

// Service manages notes.
type Service struct {
	pool    *pgxpool.Pool
	content *content

	grace time.Duration
	// step is called between the steps of an operation. Tests use it to inject failures.
	step func(name string) error
}

// Options configure the storage.
type Options struct {
	ContentDir string
	Quota      int64 // bytes of contents, including uploads in progress
	MinFree    int64 // bytes that must stay free on the file system
}

// New opens the content storage. The caller must hold the database lock.
func New(pool *pgxpool.Pool, opt Options) (*Service, error) {
	s := &Service{pool: pool, grace: orphanGrace, step: func(string) error { return nil }}
	c, err := openContent(opt, func(name string) error { return s.step(name) })
	if err != nil {
		return nil, err
	}
	s.content = c
	return s, nil
}

// NewNote describes a note to create.
type NewNote struct {
	ID         ID
	ReadHash   Hash
	ManageHash Hash
	TTL        int64 // seconds; time.Duration would overflow after 292 years
	Size       int64
	Body       io.Reader
}

// Create stores a note. A repeated request with the same identifier and hashes returns the
// current status and created == false without reading the body.
func (s *Service) Create(ctx context.Context, n NewNote) (st Status, created bool, err error) {
	switch {
	case n.ReadHash == n.ManageHash, n.Size < MinContainerSize, n.Size > MaxContainerSize:
		return Status{}, false, ErrInvalid
	case n.TTL < 1 || n.TTL > MaxTTL:
		return Status{}, false, ErrInvalidTTL
	}
	var fits bool
	if err := s.pool.QueryRow(ctx,
		"SELECT clock_timestamp() + make_interval(secs => $1::double precision) <= $2", n.TTL, maxExpiry).Scan(&fits); err != nil {
		return Status{}, false, fmt.Errorf("check lifetime: %w", err)
	}
	if !fits {
		return Status{}, false, ErrInvalidTTL
	}
	if st, err := s.existing(ctx, n); !errors.Is(err, pgx.ErrNoRows) {
		return st, false, err
	}

	uploadCtx, cancel := context.WithTimeout(ctx, UploadTimeout)
	defer cancel()
	key, err := s.content.reserve(n.Size)
	if err != nil {
		return Status{}, false, err
	}
	defer s.content.settle(key)
	if err := s.content.write(uploadCtx, key, n.Size, n.Body); err != nil {
		return Status{}, false, err
	}

	// From here the result must not depend on the client staying connected.
	ctx, cancelInsert := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancelInsert()
	st = Status{State: Available}
	err = s.pool.QueryRow(ctx, `
		WITH t AS MATERIALIZED (SELECT clock_timestamp() AS now)
		INSERT INTO notes (id, read_hash, manage_hash, content_key, content_size, state, created_at, expires_at)
		SELECT $1, $2, $3, $4, $5, 'available', t.now, t.now + make_interval(secs => $6::double precision)
		FROM t WHERE t.now + make_interval(secs => $6::double precision) <= $7
		ON CONFLICT (id) DO NOTHING
		RETURNING created_at, expires_at`,
		n.ID[:], n.ReadHash[:], n.ManageHash[:], key, n.Size, n.TTL, maxExpiry,
	).Scan(&st.ServerTime, &st.ExpiresAt)
	if err == nil {
		err = s.step("create:inserted")
		return st, err == nil, err
	}
	var pgErr *pgconn.PgError
	rejected := errors.As(err, &pgErr) && pgErr.SeverityUnlocalized == "ERROR"
	if errors.Is(err, pgx.ErrNoRows) || rejected {
		// The row certainly does not refer to this file.
		s.remove(key)
	}
	// Otherwise the row may have been committed: the file stays, and cleanup decides.
	if errors.Is(err, pgx.ErrNoRows) {
		st, err := s.existing(ctx, n)
		if errors.Is(err, pgx.ErrNoRows) {
			err = ErrInvalidTTL
		}
		return st, false, err
	}
	return Status{}, false, fmt.Errorf("insert note: %w", err)
}

// existing returns pgx.ErrNoRows when the identifier is free.
func (s *Service) existing(ctx context.Context, n NewNote) (Status, error) {
	r, now, err := lookup(ctx, s.pool, n.ID)
	if err != nil {
		return Status{}, err
	}
	readOK, manageOK := equal(r.readHash, n.ReadHash), equal(r.manageHash, n.ManageHash)
	st := r.status(now)
	if !readOK || !manageOK || st.forgotten() {
		return Status{}, ErrConflict
	}
	return st, nil
}

// Status returns the status to the holder of either token.
func (s *Service) Status(ctx context.Context, id ID, token Token) (Status, error) {
	r, now, err := lookup(ctx, s.pool, id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Status{}, err
	}
	hash := token.Hash()
	// For an unknown note r holds zero hashes, so the same work is done.
	readOK, manageOK := equal(r.readHash, hash), equal(r.manageHash, hash)
	st := r.status(now)
	if err != nil || !(readOK || manageOK) || st.forgotten() {
		return Status{}, ErrUnavailable
	}
	return st, nil
}

// Delivery is the only copy of the content that will ever be given out.
type Delivery struct {
	Size    int64
	Content io.ReadCloser
}

// Read issues the note. When it returns a Delivery, the note is already issued and
// no later call can succeed, whatever happens to the content.
func (s *Service) Read(ctx context.Context, id ID, token Token) (Delivery, error) {
	r, now, err := lookup(ctx, s.pool, id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Delivery{}, err
	}
	st := r.status(now)
	if !equal(r.readHash, token.Hash()) || err != nil || st.forgotten() {
		return Delivery{}, ErrUnavailable
	}
	if st.State != Available {
		return Delivery{}, &EndedError{st}
	}

	// Opened before the state changes: a storage failure must not consume the note.
	f, err := s.content.open(r.contentKey, r.contentSize)
	if err != nil {
		// A concurrent operation may have ended the note and removed the file.
		if st, statusErr := s.Status(ctx, id, token); statusErr != nil || st.State != Available {
			if statusErr == nil {
				statusErr = &EndedError{st}
			}
			return Delivery{}, statusErr
		}
		slog.Error("content cannot be opened", "error", err.Error())
		return Delivery{}, ErrContent
	}
	delivered := false
	defer func() {
		if !delivered {
			f.Close()
		}
	}()
	if err := s.step("read:opened"); err != nil {
		return Delivery{}, err
	}

	st, ended, err := s.end(ctx, "read", id, func(r row) bool { return equal(r.readHash, token.Hash()) }, Issued)
	if err != nil {
		return Delivery{}, err
	}
	if !ended {
		return Delivery{}, &EndedError{st}
	}
	if err := s.step("read:committed"); err != nil {
		return Delivery{}, err
	}
	// The note cannot be issued again even if this fails: cleanup removes the file later.
	s.remove(r.contentKey)
	if err := s.step("read:removed"); err != nil {
		return Delivery{}, err
	}
	delivered = true
	return Delivery{Size: r.contentSize, Content: f}, nil
}

// Revoke ends an available note. Revoking a revoked note succeeds.
func (s *Service) Revoke(ctx context.Context, id ID, token Token) (Status, error) {
	var key string
	st, ended, err := s.end(ctx, "revoke", id, func(r row) bool {
		key = r.contentKey
		return equal(r.manageHash, token.Hash())
	}, Revoked)
	if err != nil {
		return Status{}, err
	}
	if !ended && st.State != Revoked {
		return Status{}, &EndedError{st}
	}
	if err := s.step("revoke:committed"); err != nil {
		return Status{}, err
	}
	s.remove(key)
	return st, nil
}

// end moves an available note to a final state. It reports ended == false with the current
// status when the note had already ended.
//
// The row is locked first, and only then is the time read. A condition inside a single UPDATE
// would not be checked again if the statement waited for a lock whose owner rolled back, and
// an expired note would be issued.
func (s *Service) end(ctx context.Context, op string, id ID, authorized func(row) bool, target State) (st Status, ended bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Status{}, false, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // no effect after commit

	r, err := scanRow(tx.QueryRow(ctx, selectRow+" FOR UPDATE", id[:]))
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Status{}, false, err
	}
	if !authorized(r) || err != nil {
		return Status{}, false, ErrUnavailable
	}
	if err := s.step(op + ":locked"); err != nil {
		return Status{}, false, err
	}
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return Status{}, false, err
	}
	st = r.status(now)
	if st.forgotten() {
		return Status{}, false, ErrUnavailable
	}
	if st.State != Available {
		return st, false, nil
	}
	if _, err := tx.Exec(ctx, "UPDATE notes SET state = $2, ended_at = $3 WHERE id = $1", id[:], target, now); err != nil {
		return Status{}, false, err
	}
	if err := s.step(op + ":updated"); err != nil {
		return Status{}, false, err
	}
	// If the result of the commit is unknown, nothing is delivered.
	if err := tx.Commit(ctx); err != nil {
		return Status{}, false, fmt.Errorf("commit: %w", err)
	}
	st.State, st.EndedAt = target, &now
	return st, true, nil
}

func (s *Service) remove(key string) {
	if err := s.content.remove(noteDir, key); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Error("content cannot be removed, cleanup will retry", "error", err.Error())
	}
}

type row struct {
	readHash, manageHash Hash
	contentKey           string
	contentSize          int64
	state                State
	expiresAt            time.Time
	endedAt              *time.Time
}

// status applies the lifetime, whether or not cleanup has run.
func (r row) status(now time.Time) Status {
	st := Status{State: r.state, ServerTime: now, ExpiresAt: r.expiresAt, EndedAt: r.endedAt}
	if st.State == Available && !r.expiresAt.After(now) {
		st.State, st.EndedAt = Expired, &r.expiresAt
	}
	return st
}

// forgotten reports whether the status is past its retention, whether or not cleanup has run.
func (st Status) forgotten() bool {
	return st.EndedAt != nil && !st.EndedAt.Add(statusRetention).After(st.ServerTime)
}

const selectRow = `SELECT read_hash, manage_hash, content_key, content_size, state, expires_at, ended_at
	FROM notes WHERE id = $1`

func scanRow(src pgx.Row) (row, error) {
	var r row
	var readHash, manageHash []byte
	err := src.Scan(&readHash, &manageHash, &r.contentKey, &r.contentSize, &r.state, &r.expiresAt, &r.endedAt)
	copy(r.readHash[:], readHash)
	copy(r.manageHash[:], manageHash)
	return r, err
}

// lookup reads a row without locking it. The time is read afterwards, so it is never too early.
func lookup(ctx context.Context, pool *pgxpool.Pool, id ID) (r row, now time.Time, err error) {
	r, err = scanRow(pool.QueryRow(ctx, selectRow, id[:]))
	if err != nil {
		return r, now, err
	}
	err = pool.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now)
	return r, now, err
}

func equal(a, b Hash) bool { return subtle.ConstantTimeCompare(a[:], b[:]) == 1 }

// Check tells whether the database and the content storage respond.
func (s *Service) Check(ctx context.Context) error {
	if err := s.pool.Ping(ctx); err != nil {
		return fmt.Errorf("database: %w", err)
	}
	if _, err := s.content.free(); err != nil {
		return fmt.Errorf("content directory: %w", err)
	}
	return nil
}
