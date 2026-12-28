package store

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/incident"
	"github.com/Gallileee/pulsewatch/internal/notify"
)

var journalStart = time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)

// everything is the store as one history file would have it.
func everything(t *testing.T, s *Store) string {
	t.Helper()
	data, err := json.Marshal(file{Version: fileVersion, Series: s.series, Incidents: s.incidents, Trackers: s.trackers, Announced: s.announced})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func wantLoaded(t *testing.T, path string, want string) {
	t.Helper()
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := everything(t, loaded); got != want {
		t.Fatalf("loaded %d bytes, want %d:\n%.600s\nwant\n%.600s", len(got), len(want), got, want)
	}
}

func size(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// Whatever happens between the saves, over more than the 8 and the 90 days that are kept, loading
// after any of them gives what the store had.
func TestSaveChangesLosesNothing(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	path := filepath.Join(t.TempDir(), "h.json")
	s, now := New(), journalStart
	for step := range 300 {
		for range rnd.IntN(4) {
			id := fmt.Sprintf("t%d", rnd.IntN(4))
			now = now.Add(time.Duration(rnd.IntN(1200)) * time.Minute)
			switch rnd.IntN(10) {
			case 0:
				s.SaveIncident(incident.Incident{ID: fmt.Sprint(rnd.IntN(300)), TargetID: id, Started: now, Checks: step})
			case 1:
				s.SetTracker(id, incident.State{Failures: step})
			case 2:
				s.SetAnnounced([]notify.Window{{Title: fmt.Sprint(step), Start: now}}[:rnd.IntN(2)])
			case 3:
				if rnd.IntN(8) == 0 {
					s.Forget([]string{"t0", "t1", "t2"}, now)
				}
			default:
				for range rnd.IntN(80) { // sometimes more than Recent holds
					s.Record(res(now, []check.Status{check.Up, check.Down, check.Degraded, check.Maintenance}[rnd.IntN(4)], rnd.IntN(3000)))
					r := res(now, check.Up, rnd.IntN(3000))
					r.TargetID = id
					s.Record(r)
				}
			}
		}
		if err := s.SaveChanges(path); err != nil {
			t.Fatal(err)
		}
		if step%7 == 0 {
			wantLoaded(t, path, everything(t, s))
		}
	}
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	wantLoaded(t, path, everything(t, s))
	if size(t, JournalPath(path)) != 0 {
		t.Error("Save left a journal")
	}
}

func TestSaveChangesWritesOnlyWhatChanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.json")
	s, now := New(), journalStart
	for range 24 * 60 {
		now = now.Add(time.Hour)
		s.Record(res(now, check.Up, 100))
	}
	whole := 0
	for range 2 * (journalLines + 1) {
		now = now.Add(time.Minute)
		s.Record(res(now, check.Up, 100))
		before := size(t, JournalPath(path))
		if err := s.SaveChanges(path); err != nil {
			t.Fatal(err)
		}
		added := size(t, JournalPath(path)) - before
		if added <= 0 {
			whole++
		} else if added > 1000 || added > size(t, path)/50 {
			t.Fatalf("one check added %d bytes, the history has %d", added, size(t, path))
		}
	}
	if whole != 2 {
		t.Errorf("the whole history written %d times, want 2", whole)
	}
}

func TestLoadAfterACrash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.json")
	s := New()
	save := func(minute int) string {
		s.Record(res(journalStart.Add(time.Duration(minute)*time.Minute), check.Up, 100))
		if err := s.SaveChanges(path); err != nil {
			t.Fatal(err)
		}
		return everything(t, s)
	}
	save(0)
	old, _ := os.ReadFile(path)
	first := save(1)
	whole := size(t, JournalPath(path))
	second := save(2)
	wantLoaded(t, path, second)

	// While adding a line: the save before it holds, wherever the line was cut.
	lines, _ := os.ReadFile(JournalPath(path))
	for cut := whole; cut < int64(len(lines))-1; cut += 7 {
		if err := os.WriteFile(JournalPath(path), lines[:cut], 0o600); err != nil {
			t.Fatal(err)
		}
		wantLoaded(t, path, first)
	}

	// After writing the whole history, before removing the journal: that one is of the file before.
	s.lines = journalLines
	third := save(3)
	if err := os.WriteFile(JournalPath(path), lines, 0o600); err != nil {
		t.Fatal(err)
	}
	wantLoaded(t, path, third)
	fourth := save(4) // replaces the old journal instead of adding to it
	wantLoaded(t, path, fourth)
	if after, _ := os.ReadFile(JournalPath(path)); len(after) >= len(lines) {
		t.Errorf("the journal of the file before was kept: %d bytes", len(after))
	}

	// A restart carries on, and the history file alone still loads.
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	wantLoaded(t, path, fourth)
	if err := os.WriteFile(path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
	fifth := everything(t, s)
	if err := s.SaveChanges(path); err != nil {
		t.Fatal(err)
	}
	wantLoaded(t, path, fifth)
}

func TestSaveChangesAfterAFailedOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.json")
	s := New()
	s.Record(res(journalStart, check.Up, 100))
	if err := s.SaveChanges(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(JournalPath(path), 0o700); err != nil { // so it can't be written
		t.Fatal(err)
	}
	s.Record(res(journalStart.Add(time.Minute), check.Up, 100))
	if s.SaveChanges(path) == nil {
		t.Fatal("no error")
	}
	if err := s.SaveChanges(path); err != nil {
		t.Fatal(err)
	}
	wantLoaded(t, path, everything(t, s))
}
