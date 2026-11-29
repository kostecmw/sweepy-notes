package notes

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"sweepy/internal/database/databasetest"
)

var errInjected = errors.New("injected")

func TestCreateFailures(t *testing.T) {
	for _, step := range []string{"create:opened", "create:written", "create:synced", "create:renamed", "create:stored"} {
		t.Run(step, func(t *testing.T) {
			s := newService(t)
			s.step = failAt(step, errInjected)
			n := newTestNote(300)
			if _, _, err := s.Create(ctx, n.params()); !errors.Is(err, errInjected) {
				t.Fatal(err)
			}
			wantUnavailable(t, s, n)
			wantFiles(t, s, 0)
			// The author may repeat the same request.
			s.step = failAt("", nil)
			if _, created, err := s.Create(ctx, n.params()); err != nil || !created {
				t.Fatalf("repeat: %v, %v", created, err)
			}
			mustRead(t, s, n)
		})
	}
}

func TestCreateBodyFailures(t *testing.T) {
	s := newService(t)
	for name, tt := range map[string]struct{ body, want error }{
		"connection": {io.ErrUnexpectedEOF, io.ErrUnexpectedEOF},
		"full disk":  {syscall.ENOSPC, ErrStorageFull},
	} {
		n := newTestNote(300)
		p := n.params()
		p.Body = io.MultiReader(strings.NewReader("part"), errReader{tt.body})
		if _, _, err := s.Create(ctx, p); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v", name, err)
		}
		wantUnavailable(t, s, n)
		wantFiles(t, s, 0)
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// When the connection breaks during the insert, the row may be committed, so the file stays.
func TestInsertResultUnknown(t *testing.T) {
	s := newService(t)
	terminate := func(name string) error {
		if name == "create:stored" {
			_, err := s.pool.Exec(ctx, `CREATE OR REPLACE FUNCTION die() RETURNS trigger AS $$
				BEGIN PERFORM pg_terminate_backend(pg_backend_pid()); PERFORM pg_sleep(1); RETURN NEW; END $$ LANGUAGE plpgsql;
				CREATE OR REPLACE TRIGGER die BEFORE INSERT ON notes FOR EACH ROW EXECUTE FUNCTION die()`)
			return err
		}
		return nil
	}
	s.step = terminate
	n := newTestNote(300)
	if _, _, err := s.Create(ctx, n.params()); err == nil {
		t.Fatal("create succeeded")
	}
	s.step = failAt("", nil)
	wantFiles(t, s, 1)
	cleanup(t, s)
	wantFiles(t, s, 1) // still within the grace period
	s.grace = 0
	cleanup(t, s)
	wantFiles(t, s, 0)
	wantUnavailable(t, s, n)
}

func TestRejectedInsertRemovesFile(t *testing.T) {
	s := newService(t)
	if _, err := s.pool.Exec(ctx, "ALTER TABLE notes ADD CONSTRAINT never CHECK (content_size < 0)"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Create(ctx, newTestNote(300).params()); err == nil {
		t.Fatal("create succeeded")
	}
	wantFiles(t, s, 0)
}

func TestReadFailuresBeforeCommit(t *testing.T) {
	for _, step := range []string{"read:open", "read:opened", "read:locked", "read:updated"} {
		t.Run(step, func(t *testing.T) {
			s := newService(t)
			n := create(t, s, 300)
			s.step = failAt(step, errInjected)
			want := errInjected
			if step == "read:open" {
				want = ErrContent
			}
			if _, err := s.Read(ctx, n.id, n.read); !errors.Is(err, want) {
				t.Fatal(err)
			}
			s.step = failAt("", nil)
			wantState(t, s, n, Available)
			mustRead(t, s, n)
		})
	}
}

func TestReadFailuresAfterCommit(t *testing.T) {
	for _, step := range []string{"read:committed", "read:removed"} {
		t.Run(step, func(t *testing.T) {
			s := newService(t)
			n := create(t, s, 300)
			s.step = failAt(step, errInjected)
			if _, err := s.Read(ctx, n.id, n.read); !errors.Is(err, errInjected) {
				t.Fatal(err)
			}
			s.step = failAt("", nil)
			_, err := s.Read(ctx, n.id, n.read)
			wantEnded(t, err, Issued)
			cleanup(t, s)
			wantFiles(t, s, 0)
		})
	}
}

func TestRemoveFailure(t *testing.T) {
	s := newService(t)
	n, revoked := create(t, s, 300), create(t, s, 300)
	s.step = failAt("remove", errInjected)
	mustRead(t, s, n) // delivered although the file could not be removed
	if _, err := s.Revoke(ctx, revoked.id, revoked.manage); err != nil {
		t.Fatal(err)
	}
	wantFiles(t, s, 2)
	_, err := s.Read(ctx, n.id, n.read)
	wantEnded(t, err, Issued)
	if err := s.Cleanup(ctx); !errors.Is(err, errInjected) {
		t.Errorf("cleanup hides the failure: %v", err)
	}
	s.step = failAt("", nil)
	cleanup(t, s)
	wantFiles(t, s, 0)
}

func TestMissingOrDamagedContent(t *testing.T) {
	s := newService(t)
	missing, short := create(t, s, 300), create(t, s, 300)
	if err := os.Remove(s.content.path(noteDir, contentKey(t, s, missing))); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(s.content.path(noteDir, contentKey(t, s, short)), 100); err != nil {
		t.Fatal(err)
	}
	for _, n := range []testNote{missing, short} {
		if _, err := s.Read(ctx, n.id, n.read); !errors.Is(err, ErrContent) {
			t.Errorf("read: %v", err)
		}
		wantState(t, s, n, Available)
		if _, err := s.Revoke(ctx, n.id, n.manage); err != nil {
			t.Errorf("revoke: %v", err)
		}
	}
	cleanup(t, s)
	wantFiles(t, s, 0)
}

func TestOrphans(t *testing.T) {
	s := newService(t)
	live := create(t, s, 300)
	write := func(dir, key string, age time.Duration) {
		path := s.content.path(dir, key)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-age)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	write(noteDir, strings.Repeat("a", 32), 2*time.Hour)
	write(tempDir, strings.Repeat("b", 32), 2*time.Hour)
	write(noteDir, strings.Repeat("c", 32), time.Minute)
	write(tempDir, strings.Repeat("d", 32), time.Minute)
	cleanup(t, s)
	wantFiles(t, s, 3) // the live note and both recent files
	mustRead(t, s, live)
}

// Cleanup during an upload must not touch it, however old its file looks.
func TestCleanupDuringCreate(t *testing.T) {
	for _, step := range []string{"create:written", "create:renamed", "create:stored"} {
		s := newService(t)
		s.grace = 0
		s.step = func(name string) error {
			if name == step {
				return s.Cleanup(ctx)
			}
			return nil
		}
		n := create(t, s, 300)
		wantFiles(t, s, 1)
		mustRead(t, s, n)
	}
}

// TestCrash kills a real process at every step and checks the state after a restart.
// It covers process crashes; a power failure also depends on the disk and the file system.
func TestCrash(t *testing.T) {
	type outcome struct {
		step  string
		state State // empty means unavailable
	}
	for op, outcomes := range map[string][]outcome{
		"create": {
			{"create:opened", ""}, {"create:written", ""}, {"create:synced", ""}, {"create:renamed", ""},
			{"create:stored", ""}, {"create:inserted", Available},
		},
		"read": {
			{"read:opened", Available}, {"read:locked", Available}, {"read:updated", Available},
			{"read:committed", Issued}, {"read:removed", Issued},
		},
		"revoke": {
			{"revoke:locked", Available}, {"revoke:updated", Available}, {"revoke:committed", Revoked},
		},
	} {
		for _, want := range outcomes {
			t.Run(want.step, func(t *testing.T) {
				url, dir := databasetest.New(t), t.TempDir()
				n := newTestNote(300)
				if op != "create" {
					n = create(t, openService(t, url, dir), 300)
				}
				cmd := exec.Command(os.Args[0], "-test.run=^TestCrashHelper$")
				cmd.Env = append(os.Environ(), "CRASH_OP="+op, "CRASH_STEP="+want.step, "CRASH_URL="+url, "CRASH_DIR="+dir)
				in := append(append(append(append([]byte{}, n.id[:]...), n.read[:]...), n.manage[:]...), n.body...)
				cmd.Stdin = strings.NewReader(string(in))
				out, err := cmd.CombinedOutput()
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
					t.Fatalf("helper was not killed: %v\n%s", err, out)
				}

				s := openService(t, url, dir)
				s.grace = 0
				cleanup(t, s)
				switch want.state {
				case "":
					wantUnavailable(t, s, n)
				case Available:
					wantState(t, s, n, Available)
					mustRead(t, s, n)
					_, err := s.Read(ctx, n.id, n.read)
					wantEnded(t, err, Issued)
				default:
					wantState(t, s, n, want.state)
					_, err := s.Read(ctx, n.id, n.read)
					wantEnded(t, err, want.state)
				}
				wantFiles(t, s, 0)
			})
		}
	}
}

func TestCrashHelper(t *testing.T) {
	op, step := os.Getenv("CRASH_OP"), os.Getenv("CRASH_STEP")
	if op == "" {
		t.Skip("run by TestCrash")
	}
	in, err := io.ReadAll(os.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	var n testNote
	n.ttl = 300
	n.body = in[copy(n.id[:], in)+copy(n.read[:], in[16:])+copy(n.manage[:], in[48:]):]
	s := openService(t, os.Getenv("CRASH_URL"), os.Getenv("CRASH_DIR"))
	s.step = func(name string) error {
		if name == step {
			syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {}
		}
		return nil
	}
	switch op {
	case "create":
		_, _, err = s.Create(ctx, n.params())
	case "read":
		_, err = s.Read(ctx, n.id, n.read)
	case "revoke":
		_, err = s.Revoke(ctx, n.id, n.manage)
	}
	t.Fatalf("operation finished without reaching %s: %v", step, err)
}
