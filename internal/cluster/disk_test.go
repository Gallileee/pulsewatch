package cluster

import (
	"bytes"
	"math/rand"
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
	must(t, d.save(&raft.HardState{Term: 1}, []raft.Entry{entry(1, 1, "a"), entry(2, 1, "b"), entry(3, 1, "c")}, 0),
		d.save(&hard, []raft.Entry{entry(2, 2, "B")}, 0), // replaces 2 and 3
		d.save(nil, []raft.Entry{entry(3, 2, "C"), entry(4, 2, "D")}, 0), d.close())
	d, s = reopen(t, dir)
	want := []raft.Entry{entry(1, 1, "a"), entry(2, 2, "B"), entry(3, 2, "C"), entry(4, 2, "D")}
	if s.hard != hard || !reflect.DeepEqual(s.entries, want) {
		t.Fatalf("got %+v", s)
	}
	snap := raft.Snapshot{Index: 3, Term: 2, Data: []byte("abc")}
	must(t, d.compact(snap, want[3:], 0), d.save(nil, []raft.Entry{entry(5, 2, "E")}, 0), d.close())
	_, s = reopen(t, dir)
	if s.hard != hard || !reflect.DeepEqual(s.snap, snap) || !reflect.DeepEqual(s.entries, []raft.Entry{want[3], entry(5, 2, "E")}) {
		t.Errorf("after a snapshot: %+v", s)
	}
}

// A crash can stop at every byte: what was confirmed before the last save is always there.
func TestACrashAtAnyByte(t *testing.T) {
	dir := t.TempDir()
	d, _ := reopen(t, dir)
	must(t, d.save(&raft.HardState{Term: 1}, []raft.Entry{entry(1, 1, "a")}, 0))
	whole, err := os.ReadFile(d.logPath())
	must(t, err, d.save(&raft.HardState{Term: 2}, []raft.Entry{entry(2, 2, "b")}, 0), d.close())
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
		must(t, again.save(nil, []raft.Entry{entry(uint64(len(s.entries))+1, 3, "next")}, 0), again.close())
		last, s, err := openDisk(dir)
		must(t, err, last.close())
		if s.entries[len(s.entries)-1].Term != 3 {
			t.Fatalf("%d of %d bytes: what was saved after the crash is gone", size, len(all))
		}
	}
}

// The leader's snapshot replaced entries that were never committed, and the crash came before the new log
// file: what is left of them after the snapshot doesn't belong to it.
func TestACrashAfterASnapshotThatReplacedTheLog(t *testing.T) {
	for _, c := range []struct {
		term uint64 // of the snapshot's last entry
		want int
	}{{1, 2}, {3, 0}} {
		dir := t.TempDir()
		d, _ := reopen(t, dir)
		must(t, d.save(&raft.HardState{Term: 1}, []raft.Entry{entry(1, 1, "a"), entry(2, 1, "b"), entry(3, 1, "c"), entry(4, 1, "d")}, 0))
		old, err := os.ReadFile(d.logPath())
		must(t, err, d.compact(raft.Snapshot{Index: 2, Term: c.term}, nil, 0), d.close(), os.WriteFile(d.logPath(), old, 0o600))
		again, s := reopen(t, dir)
		if len(s.entries) != c.want {
			t.Errorf("snapshot of term %d: %+v are left", c.term, s.entries)
		}
		// What is saved next follows the snapshot, and is there after another start.
		must(t, again.save(nil, []raft.Entry{entry(3, 4, "new")}, 0), again.close())
		if _, s := reopen(t, dir); len(s.entries) != 1 || s.entries[0].Term != 4 {
			t.Errorf("snapshot of term %d, later: %+v", c.term, s.entries)
		}
	}
}

func TestDamageStopsTheNode(t *testing.T) {
	dir := t.TempDir()
	d, _ := reopen(t, dir)
	must(t, d.save(nil, []raft.Entry{entry(1, 1, "aaaa")}, 0), d.save(nil, []raft.Entry{entry(2, 1, "b")}, 0), d.close())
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
	must(t, d.save(&raft.HardState{Term: 1}, []raft.Entry{entry(1, 1, "a"), entry(2, 1, "b"), entry(3, 1, "c")}, 0))
	old, err := os.ReadFile(d.logPath())
	must(t, err, d.compact(raft.Snapshot{Index: 2, Term: 1}, []raft.Entry{entry(3, 1, "c")}, 0), d.close(), os.WriteFile(d.logPath(), old, 0o600))
	_, s := reopen(t, dir)
	if s.snap.Index != 2 || !reflect.DeepEqual(s.entries, []raft.Entry{entry(3, 1, "c")}) {
		t.Errorf("got %+v", s)
	}
}

// Random saves, replaced entries, snapshots of its own and from a leader, and crashes in between: what is
// read back is always what a list in memory says.
func TestTheDiskAgainstAList(t *testing.T) {
	t.Parallel()
	for seed := range int64(12) {
		r := rand.New(rand.NewSource(seed))
		dir := t.TempDir()
		d, _ := reopen(t, dir)
		var want saved
		term := uint64(1)
		check := func(step int, what string) {
			t.Helper()
			must(t, d.close())
			var got saved
			d, got = reopen(t, dir)
			same := len(got.entries) == len(want.entries) && got.hard == want.hard && got.snap.Index == want.snap.Index && got.snap.Term == want.snap.Term
			for i := range want.entries {
				same = same && reflect.DeepEqual(got.entries[i], want.entries[i])
			}
			if !same {
				t.Fatalf("seed %d, step %d, %s:\ngot  %+v\nwant %+v", seed, step, what, got, want)
			}
		}
		for step := range 40 {
			switch kind := r.Intn(10); {
			case kind < 6: // some entries, maybe in place of the last ones
				term += uint64(r.Intn(2))
				keep := len(want.entries) - r.Intn(min(len(want.entries), 3)+1)
				var add []raft.Entry
				for i := range 1 + r.Intn(3) {
					add = append(add, entry(want.snap.Index+uint64(keep+i)+1, term, "x"))
				}
				want.hard.Term = term
				want.entries = append(want.entries[:keep:keep], add...)
				must(t, d.save(&want.hard, add, 0))
			case kind < 8 || len(want.entries) == 0:
				check(step, "a restart")
			default:
				old, err := os.ReadFile(d.logPath())
				must(t, err)
				cut := 1 + r.Intn(len(want.entries))
				snap := raft.Snapshot{Index: want.entries[cut-1].Index, Term: want.entries[cut-1].Term}
				rest := want.entries[cut:]
				if kind == 9 { // from a leader: the log here was wrong
					term++
					snap.Index, snap.Term, rest = snap.Index+uint64(r.Intn(3)), term, nil
				}
				want.snap, want.entries = snap, rest
				must(t, d.compact(snap, rest, 0))
				if r.Intn(2) == 0 {
					must(t, d.close(), os.WriteFile(d.logPath(), old, 0o600))
					d, _ = reopen(t, dir)
					check(step, "a crash in a snapshot")
				}
			}
		}
		check(40, "the end")
	}
}
