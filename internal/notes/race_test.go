package notes

import (
	"bytes"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// together starts all functions at the same moment and waits for them.
func together(fns ...func()) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, fn := range fns {
		wg.Go(func() {
			<-start
			fn()
		})
	}
	close(start)
	wg.Wait()
}

func repeat(n int, fn func()) []func() {
	fns := make([]func(), n)
	for i := range fns {
		fns[i] = fn
	}
	return fns
}

// reader counts complete deliveries and reports unexpected results.
func reader(t *testing.T, s *Service, n testNote, delivered *atomic.Int32, refusals ...State) func() {
	return func() {
		d, err := s.Read(ctx, n.id, n.read)
		if err == nil {
			defer d.Content.Close()
			if got, err := io.ReadAll(d.Content); err != nil || !bytes.Equal(got, n.body) {
				t.Errorf("incomplete delivery: %v", err)
			}
			delivered.Add(1)
			return
		}
		var ended *EndedError
		if errors.As(err, &ended) {
			for _, state := range refusals {
				if ended.Status.State == state {
					return
				}
			}
		}
		t.Errorf("read: %v", err)
	}
}

func TestParallelReads(t *testing.T) {
	s := newService(t)
	for range 50 {
		n := create(t, s, 300)
		var delivered atomic.Int32
		together(repeat(100, reader(t, s, n, &delivered, Issued))...)
		if got := delivered.Load(); got != 1 {
			t.Fatalf("%d deliveries", got)
		}
	}
	wantFiles(t, s, 0)
}

func TestReadsAgainstRevocations(t *testing.T) {
	s := newService(t)
	won := map[State]int{}
	for i := range 50 {
		n := create(t, s, 300)
		var delivered, revoked atomic.Int32
		revoke := func() {
			// A read does more work before locking, so without a delay revocations always win.
			time.Sleep(time.Duration(i) * 500 * time.Microsecond)
			_, err := s.Revoke(ctx, n.id, n.manage)
			var ended *EndedError
			switch {
			case err == nil:
				revoked.Add(1)
			case !errors.As(err, &ended) || ended.Status.State != Issued:
				t.Errorf("revoke: %v", err)
			}
		}
		together(append(repeat(20, revoke), repeat(20, reader(t, s, n, &delivered, Issued, Revoked))...)...)
		st, err := s.Status(ctx, n.id, n.manage)
		if err != nil {
			t.Fatal(err)
		}
		won[st.State]++
		switch {
		case st.State == Issued && delivered.Load() == 1 && revoked.Load() == 0:
		case st.State == Revoked && delivered.Load() == 0 && revoked.Load() == 20:
		default:
			t.Fatalf("state %s, %d deliveries, %d revocations", st.State, delivered.Load(), revoked.Load())
		}
	}
	t.Logf("winners: %v", won)
	if won[Issued] == 0 || won[Revoked] == 0 {
		t.Error("the race was not exercised")
	}
	wantFiles(t, s, 0)
}

func TestReadsAgainstExpiryAndCleanup(t *testing.T) {
	s := newService(t)
	s.grace = 0
	won := map[State]int{}
	for i := range 20 {
		n := create(t, s, 1)
		var delivered atomic.Int32
		// Start close to the expiry, at slightly different distances.
		time.Sleep(time.Second - time.Duration(i-5)*2*time.Millisecond)
		clean := func() {
			if err := s.Cleanup(ctx); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
		together(append(repeat(5, clean), repeat(20, reader(t, s, n, &delivered, Issued, Expired))...)...)
		st, err := s.Status(ctx, n.id, n.manage)
		if err != nil {
			t.Fatal(err)
		}
		won[st.State]++
		if st.State == Issued && (delivered.Load() != 1 || !st.EndedAt.Before(st.ExpiresAt)) ||
			st.State == Expired && delivered.Load() != 0 || st.State == Available {
			t.Fatalf("status %+v, %d deliveries", st, delivered.Load())
		}
	}
	t.Logf("winners: %v", won)
	if won[Issued] == 0 || won[Expired] == 0 {
		t.Error("the race was not exercised")
	}
	cleanup(t, s)
	wantFiles(t, s, 0)
}

func TestParallelCreatesWithOneID(t *testing.T) {
	s := newService(t)
	for range 20 {
		// Same identifier and hashes, different contents: the winner's content must stay intact.
		base := newTestNote(300)
		var created atomic.Int32
		var winner atomic.Pointer[testNote]
		var fns []func()
		for range 20 {
			n := base
			n.body = newTestNote(1).body
			fns = append(fns, func() {
				_, ok, err := s.Create(ctx, n.params())
				if err != nil {
					t.Errorf("create: %v", err)
				}
				if ok {
					created.Add(1)
					winner.Store(&n)
				}
			})
		}
		together(fns...)
		if created.Load() != 1 {
			t.Fatalf("%d notes created", created.Load())
		}
		wantFiles(t, s, 1)
		mustRead(t, s, *winner.Load())
	}
}

// The lock owner keeps the row until the note has expired. After a rollback PostgreSQL does
// not check the conditions of a waiting UPDATE again, so the time must be read after locking.
func TestExpiryWhileWaitingForLock(t *testing.T) {
	for _, end := range []string{"COMMIT", "ROLLBACK"} {
		for _, op := range []string{"read", "revoke"} {
			t.Run(op+" "+end, func(t *testing.T) {
				s := newService(t)
				n := create(t, s, 2)
				conn, err := s.pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Release()
				if _, err := conn.Exec(ctx, "BEGIN"); err != nil {
					t.Fatal(err)
				}
				if _, err := conn.Exec(ctx, "UPDATE notes SET content_size = content_size WHERE id = $1", n.id[:]); err != nil {
					t.Fatal(err)
				}
				waiting := make(chan error)
				go func() {
					var err error
					if op == "read" {
						_, err = s.Read(ctx, n.id, n.read)
					} else {
						_, err = s.Revoke(ctx, n.id, n.manage)
					}
					waiting <- err
				}()
				time.Sleep(2500 * time.Millisecond)
				select {
				case err := <-waiting:
					t.Fatalf("operation did not wait for the lock: %v", err)
				default:
				}
				if _, err := conn.Exec(ctx, end); err != nil {
					t.Fatal(err)
				}
				wantEnded(t, <-waiting, Expired)
				wantState(t, s, n, Expired)
			})
		}
	}
}
