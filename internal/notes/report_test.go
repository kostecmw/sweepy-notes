package notes

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func report(t *testing.T, s *Service) Report {
	t.Helper()
	r, err := s.Report(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func wantProblems(t *testing.T, r Report, want ...string) {
	t.Helper()
	if fmt.Sprint(r.Problems) != fmt.Sprint(want) {
		t.Errorf("problems %v, want %v", r.Problems, want)
	}
}

func TestReport(t *testing.T) {
	s := newService(t)
	s.content.free = func() (int64, error) { return 1 << 40, nil }
	live, issued := create(t, s, 300), create(t, s, 300)
	create(t, s, 10_000_000_000) // beyond time.Duration
	mustRead(t, s, issued)
	r := report(t, s)
	wantProblems(t, r)
	if r.Notes[Available] != 2 || r.Notes[Issued] != 1 || r.Files != 2 || r.Bytes != 10_000 || !r.Accepted || r.Quota != 1<<30 || r.Free != 1<<40 {
		t.Errorf("%+v", r)
	}
	// Nothing in it may help to find or open a note.
	text, err := json.Marshal(r)
	if err != nil || strings.Contains(string(text), fmt.Sprintf("%x", live.id)) || !strings.Contains(string(text), `"problems":[]`) {
		t.Errorf("%s, %v", text, err)
	}
}

func TestReportCleanupBehind(t *testing.T) {
	const week = 7 * 24 * time.Hour
	s := newService(t)
	s.content.free = func() (int64, error) { return 1 << 40, nil }

	// Expired in the last minutes: cleanup may not have run yet.
	n := create(t, s, 300)
	shift(t, s, n, 300*time.Second+reportSlack-10*time.Second)
	wantProblems(t, report(t, s))
	shift(t, s, n, 20*time.Second)
	r := report(t, s)
	wantProblems(t, r, "cleanup_behind")
	if r.OverdueNotes != 1 || r.OverdueFiles != 1 {
		t.Errorf("%+v", r)
	}
	cleanup(t, s)
	wantProblems(t, report(t, s))

	// The status outlives its seven days.
	shift(t, s, n, week-reportSlack)
	wantProblems(t, report(t, s))
	shift(t, s, n, reportSlack)
	if r := report(t, s); r.OverdueStatuses != 1 || r.OverdueNotes != 0 {
		t.Errorf("%+v", r)
	}
	cleanup(t, s)
	wantProblems(t, report(t, s))

	// The content of an ended note cannot be removed.
	n = create(t, s, 86400)
	s.step = func(name string) error {
		if name == "remove" {
			return os.ErrPermission
		}
		return nil
	}
	mustRead(t, s, n)
	wantProblems(t, report(t, s))
	shift(t, s, n, 2*reportSlack)
	if r := report(t, s); r.OverdueFiles != 1 || r.OverdueNotes != 0 {
		t.Errorf("%+v", r)
	}
	s.step = func(string) error { return nil }
	cleanup(t, s)

	// Files without a note, and uploads that never finished.
	for dir, key := range map[string]string{noteDir: strings.Repeat("a", 32), tempDir: strings.Repeat("b", 32)} {
		path := s.content.path(dir, key)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-s.grace - reportSlack + time.Minute)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	wantProblems(t, report(t, s))
	for _, path := range []string{s.content.path(noteDir, strings.Repeat("a", 32)), s.content.path(tempDir, strings.Repeat("b", 32))} {
		old := time.Now().Add(-s.grace - reportSlack - time.Minute)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if r := report(t, s); r.OverdueFiles != 2 {
		t.Errorf("%+v", r)
	}
}

func TestReportStorage(t *testing.T) {
	s := newService(t)
	create(t, s, 300)
	s.content.minFree = 1 << 30
	for _, test := range []struct {
		quota, free int64
		accepted    bool
		want        []string
	}{
		{1 << 30, 2 << 30, true, nil},
		{1 << 30, 1<<30 + 1<<30/5 - 1, true, []string{"storage_low"}},
		{1 << 30, 1<<30 + MaxContainerSize, true, []string{"storage_low"}},
		{1 << 30, 1<<30 + MaxContainerSize - 1, false, []string{"storage_full"}},
		{1 << 30, 1 << 20, false, []string{"storage_full"}},
		{5000 + MaxContainerSize, 2 << 30, true, nil},
		{4999 + MaxContainerSize, 2 << 30, false, []string{"storage_full"}},
	} {
		s.content.quota = test.quota
		s.content.free = func() (int64, error) { return test.free, nil }
		r := report(t, s)
		wantProblems(t, r, test.want...)
		if r.Accepted != test.accepted {
			t.Errorf("%+v: accepted %v", test, r.Accepted)
		}
		// The answer agrees with what a creation would do.
		key, err := s.content.reserve(MaxContainerSize)
		if (err == nil) != test.accepted {
			t.Errorf("%+v: %v", test, err)
		}
		s.content.settle(key)
	}
}
