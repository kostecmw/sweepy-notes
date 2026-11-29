package notes

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	cleanupInterval = 30 * time.Second
	batchSize       = 1000
)

// RunCleanup cleans up until the context ends. Access checks never depend on it.
func (s *Service) RunCleanup(ctx context.Context) {
	ticker := time.NewTicker(cleanupInterval)
	defer ticker.Stop()
	for {
		if err := s.Cleanup(ctx); err != nil && ctx.Err() == nil {
			slog.Error("cleanup failed", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Cleanup records expirations, removes contents that can no longer be issued and forgets
// statuses past their retention. The steps are independent: one failure does not stop others.
func (s *Service) Cleanup(ctx context.Context) error {
	return errors.Join(
		s.expire(ctx),
		s.removeContents(ctx),
		s.forget(ctx),
	)
}

func (s *Service) expire(ctx context.Context) error {
	// The condition cannot become false later, and locked rows are skipped until the next run.
	return s.inBatches(ctx, "expire notes", `
		UPDATE notes SET state = 'expired', ended_at = expires_at WHERE id IN (
			SELECT id FROM notes WHERE state = 'available' AND expires_at <= clock_timestamp()
			LIMIT $1 FOR UPDATE SKIP LOCKED)
		AND state = 'available'`)
}

func (s *Service) forget(ctx context.Context) error {
	return s.inBatches(ctx, "forget statuses", `
		DELETE FROM notes WHERE id IN (
			SELECT id FROM notes WHERE ended_at <= clock_timestamp() - make_interval(secs => $2::double precision)
			LIMIT $1 FOR UPDATE SKIP LOCKED)`, statusRetention.Seconds())
}

func (s *Service) inBatches(ctx context.Context, what, sql string, args ...any) error {
	for {
		tag, err := s.pool.Exec(ctx, sql, append([]any{batchSize}, args...)...)
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if tag.RowsAffected() < batchSize {
			return nil
		}
	}
}

// removeContents keeps only the files of notes that can still be issued and the files that
// may belong to a creation in progress.
func (s *Service) removeContents(ctx context.Context) error {
	files, err := s.content.scan()
	if err != nil {
		return err
	}
	var errs []error
	for len(files) > 0 {
		batch := files[:min(batchSize, len(files))]
		files = files[len(batch):]
		live, err := s.liveKeys(ctx, batch)
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		for _, f := range batch {
			if f.inFlight {
				continue
			}
			alive, known := live[f.key]
			if f.dir == noteDir && known && alive {
				continue
			}
			if (f.dir == tempDir || !known) && time.Since(f.modified) < s.grace {
				continue
			}
			if err := s.content.remove(f.dir, f.key); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, fmt.Errorf("remove content: %w", err))
			}
		}
	}
	return errors.Join(errs...)
}

// liveKeys tells for each known key whether its note can still be issued.
func (s *Service) liveKeys(ctx context.Context, files []file) (map[string]bool, error) {
	keys := make([]string, len(files))
	for i, f := range files {
		keys[i] = f.key
	}
	rows, err := s.pool.Query(ctx, `
		SELECT content_key, state = 'available' AND expires_at > clock_timestamp()
		FROM notes WHERE content_key = ANY($1)`, keys)
	if err != nil {
		return nil, fmt.Errorf("find contents: %w", err)
	}
	live := map[string]bool{}
	var key string
	var alive bool
	_, err = pgx.ForEachRow(rows, []any{&key, &alive}, func() error {
		live[key] = alive
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("find contents: %w", err)
	}
	return live, nil
}

// CloseAll ends every available note and removes all contents. It is meant to run after the
// database is restored from a backup, which may contain notes that were already issued.
// The service must be stopped: the caller must hold the database lock.
func (s *Service) CloseAll(ctx context.Context) (closed int64, err error) {
	if err := s.expire(ctx); err != nil {
		return 0, err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE notes SET state = 'closed', ended_at = clock_timestamp() WHERE state = 'available'`)
	if err != nil {
		return 0, fmt.Errorf("close notes: %w", err)
	}
	files, err := s.content.scan()
	if err != nil {
		return tag.RowsAffected(), err
	}
	var errs []error
	for _, f := range files {
		if err := s.content.remove(f.dir, f.key); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove content: %w", err))
		}
	}
	return tag.RowsAffected(), errors.Join(errs...)
}
