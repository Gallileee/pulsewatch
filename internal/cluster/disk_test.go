package cluster

import (
	"bytes"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Gallileee/pulsewatch/internal/raft"
)

func entry(index, term uint64, data string) raft.Entry {
	return raft.Entry{Index: index, Term: term, Data: []byte(data)}
}

func reopen(t *testing.T, dir string) (*disk, saved) {
	t.Helper()
	d, s, err := openDisk(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.close() })
	return d, s
}

func must(t *testing.T, errs ...error) {
	t.Helper()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestWhatWasSavedIsThereAfterARestart(t *testing.T) {
	dir := t.TempDir()
	d, s := reopen(t, dir)
	if !reflect.DeepEqual(s, saved{}) {
		t.Fatalf("a new one isn't empty: %+v", s)
	}
	hard := raft.HardState{Term: 2, Vote: "b", Joined: true}
	must(t, d.save(&raft.HardState{Term: 1}, []raft.Entry{entry(1, 1, "a"), entry(2, 1, "b"), entry(3, 1, "c")}),
		d.save(&hard, []raft.Entry{entry(2, 2, "B")}), // replaces 2 and 3
		d.save(nil, []raft.Entry{entry(3, 2, "C"), entry(4, 2, "D")}), d.close())
	d, s = reopen(t, dir)
	want := []raft.Entry{entry(1, 1, "a"), entry(2, 2, "B"), entry(3, 2, "C"), entry(4, 2, "D")}
	if s.hard != hard || !reflect.DeepEqual(s.entries, want) {
		t.Fatalf("got %+v", s)
	}
	snap := raft.Snapshot{Index: 3, Term: 2, Data: []byte("abc")}
	must(t, d.compact(snap, want[3:]), d.save(nil, []raft.Entry{entry(5, 2, "E")}), d.close())
	_, s = reopen(t, dir)
	if s.hard != hard || !reflect.DeepEqual(s.snap, snap) || !reflect.DeepEqual(s.entries, []raft.Entry{want[3], entry(5, 2, "E")}) {
		t.Errorf("after a snapshot: %+v", s)
	}
}

// A crash can stop at every byte: what was confirmed before the last save is always there.
func TestACrashAtAnyByte(t *testing.T) {
	dir := t.TempDir()
	d, _ := reopen(t, dir)
	must(t, d.save(&raft.HardState{Term: 1}, []raft.Entry{entry(1, 1, "a")}))
	whole, err := os.ReadFile(d.logPath())
	must(t, err, d.save(&raft.HardState{Term: 2}, []raft.Entry{entry(2, 2, "b")}), d.close())
	all, err := os.ReadFile(d.logPath())
	must(t, err)
	for size := len(whole); size <= len(all); size++ {
		must(t, os.WriteFile(d.logPath(), all[:size], 0o600))
		again, s, err := openDisk(dir)
		if err != nil {
			t.Fatalf("%d of %d bytes: %v", size, len(all), err)
		}
		if want := 1 + size/len(all); len(s.entries) != want || s.hard.Term != uint64(want) {
			t.Fatalf("%d of %d bytes: %+v", size, len(all), s)
		}
		// It goes on after the cut.
		must(t, again.save(nil, []raft.Entry{entry(uint64(len(s.entries))+1, 3, "next")}), again.close())
		last, s, err := openDisk(dir)
		must(t, err, last.close())
		if s.entries[len(s.entries)-1].Term != 3 {
			t.Fatalf("%d of %d bytes: what was saved after the crash is gone", size, len(all))
		}
	}
}

func TestDamageStopsTheNode(t *testing.T) {
	dir := t.TempDir()
	d, _ := reopen(t, dir)
	must(t, d.save(nil, []raft.Entry{entry(1, 1, "aaaa")}), d.save(nil, []raft.Entry{entry(2, 1, "b")}), d.close())
	good, err := os.ReadFile(d.logPath())
	must(t, err)
	bad := bytes.Clone(good)
	bad[20] ^= 1
	must(t, os.WriteFile(d.logPath(), bad, 0o600))
	if _, _, err := openDisk(dir); err == nil || !strings.Contains(err.Error(), "line 1") {
		t.Errorf("a damaged first line: %v", err)
	}
	lines := bytes.SplitAfter(good, []byte("\n"))
	must(t, os.WriteFile(d.logPath(), lines[1], 0o600))
	if _, _, err := openDisk(dir); err == nil || !strings.Contains(err.Error(), "entry 1 is missing") {
		t.Errorf("a line that is gone: %v", err)
	}
}

// The snapshot is there and the crash came before the new log file.
func TestACrashBetweenTheSnapshotAndTheNewLog(t *testing.T) {
	dir := t.TempDir()
	d, _ := reopen(t, dir)
	must(t, d.save(&raft.HardState{Term: 1}, []raft.Entry{entry(1, 1, "a"), entry(2, 1, "b"), entry(3, 1, "c")}))
	old, err := os.ReadFile(d.logPath())
	must(t, err, d.compact(raft.Snapshot{Index: 2, Term: 1}, []raft.Entry{entry(3, 1, "c")}), d.close(), os.WriteFile(d.logPath(), old, 0o600))
	_, s := reopen(t, dir)
	if s.snap.Index != 2 || !reflect.DeepEqual(s.entries, []raft.Entry{entry(3, 1, "c")}) {
		t.Errorf("got %+v", s)
	}
}
