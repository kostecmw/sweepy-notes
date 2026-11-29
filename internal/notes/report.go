package notes

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// reportSlack is how late cleanup may be before it is reported as a problem.
const reportSlack = 10 * time.Minute

// Report describes the storage for monitoring. It holds no identifiers, hashes or contents.
type Report struct {
	Notes map[State]int64 `json:"notes"`

	Files    int   `json:"files"`
	Bytes    int64 `json:"bytes"`
	Quota    int64 `json:"quota_bytes"`
	Free     int64 `json:"free_bytes"`
	MinFree  int64 `json:"min_free_bytes"`
	Accepted bool  `json:"largest_note_accepted"`

	// What cleanup should have removed long ago.
	OverdueNotes    int64 `json:"overdue_notes"`
	OverdueStatuses int64 `json:"overdue_statuses"`
	OverdueFiles    int   `json:"overdue_files"`

	Problems []string `json:"problems"`
}

// Report looks at the database and the files themselves, so it also finds what a cleanup that
// thinks it succeeded has missed. It changes nothing and may run next to the service.
func (s *Service) Report(ctx context.Context) (Report, error) {
	r := Report{
		Notes: map[State]int64{Available: 0, Issued: 0, Revoked: 0, Expired: 0, Closed: 0},
		Quota: s.content.quota, MinFree: s.content.minFree, Problems: []string{},
	}
	rows, err := s.pool.Query(ctx, "SELECT state, count(*) FROM notes GROUP BY state")
	if err != nil {
		return r, fmt.Errorf("count notes: %w", err)
	}
	var state State
	var count int64
	if _, err := pgx.ForEachRow(rows, []any{&state, &count}, func() error {
		r.Notes[state] = count
		return nil
	}); err != nil {
		return r, fmt.Errorf("count notes: %w", err)
	}
	err = s.pool.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE state = 'available' AND expires_at <= clock_timestamp() - make_interval(secs => $1::double precision)),
		count(*) FILTER (WHERE ended_at <= clock_timestamp() - make_interval(secs => $2::double precision))
		FROM notes`, reportSlack.Seconds(), (statusRetention+reportSlack).Seconds(),
	).Scan(&r.OverdueNotes, &r.OverdueStatuses)
	if err != nil {
		return r, fmt.Errorf("count overdue notes: %w", err)
	}
	if err := s.reportFiles(ctx, &r); err != nil {
		return r, err
	}
	if r.Free, err = s.content.free(); err != nil {
		return r, fmt.Errorf("free space: %w", err)
	}

	// The same conditions as for a creation, without the uploads in progress of the service.
	quotaLeft, freeLeft := r.Quota-r.Bytes, r.Free-r.MinFree
	r.Accepted = min(quotaLeft, freeLeft) >= MaxContainerSize
	switch {
	case !r.Accepted:
		r.Problems = append(r.Problems, "storage_full")
	case min(quotaLeft, freeLeft) < r.Quota/5:
		r.Problems = append(r.Problems, "storage_low")
	}
	if r.OverdueNotes > 0 || r.OverdueStatuses > 0 || r.OverdueFiles > 0 {
		r.Problems = append(r.Problems, "cleanup_behind")
	}
	return r, nil
}

func (s *Service) reportFiles(ctx context.Context, r *Report) error {
	files, err := s.content.scan()
	if err != nil {
		return err
	}
	for len(files) > 0 {
		batch := files[:min(batchSize, len(files))]
		files = files[len(batch):]
		keys := make([]string, len(batch))
		for i, f := range batch {
			keys[i] = f.key
		}
		// For how long the content has been of no use; negative while the note can be issued.
		rows, err := s.pool.Query(ctx, `
			SELECT content_key, extract(epoch FROM clock_timestamp() - least(ended_at, expires_at))::double precision
			FROM notes WHERE content_key = ANY($1)`, keys)
		if err != nil {
			return fmt.Errorf("find contents: %w", err)
		}
		useless := map[string]time.Duration{}
		var key string
		var seconds float64
		_, err = pgx.ForEachRow(rows, []any{&key, &seconds}, func() error {
			useless[key] = time.Duration(max(-1, min(seconds, 1e9)) * float64(time.Second))
			return nil
		})
		if err != nil {
			return fmt.Errorf("find contents: %w", err)
		}
		for _, f := range batch {
			r.Files++
			r.Bytes += f.size
			age, known := useless[f.key]
			if f.dir == tempDir || !known {
				age = time.Since(f.modified) - s.grace
			}
			if age > reportSlack {
				r.OverdueFiles++
			}
		}
	}
	return nil
}
