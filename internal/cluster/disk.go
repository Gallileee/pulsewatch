package cluster

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/Gallileee/pulsewatch/internal/raft"
)

// disk keeps what a node must not forget. The log file is only appended to: each line is a checksum and
// what changed. A snapshot is a file of its own, and starts a new log file.
//
//	snapshot.json   the state up to some entry
//	log.jsonl       everything since: votes and entries
//
// A crash can cut the last line short; that change was never confirmed to anyone, so it is dropped.
// Damage anywhere else would mean voting with a log that lost confirmed entries: open refuses it.
type disk struct {
	dir  string
	file *os.File
	hard raft.HardState // the last one saved, repeated at the start of every log file
}

type line struct {
	// Commit is what was known to be committed then, so a node that starts alone can show it.
	Commit uint64 `json:"commit,omitempty"`
	// After is on the first line of a log file that a snapshot started: the snapshot's index.
	After   uint64          `json:"after,omitempty"`
	Hard    *raft.HardState `json:"hard,omitempty"`
	Entries []raft.Entry    `json:"entries,omitempty"`
}

type saved struct {
	hard    raft.HardState
	snap    raft.Snapshot
	entries []raft.Entry
	commit  uint64
	after   uint64 // the index of the snapshot that the log file follows
	joint   uint64 // the term that the log file has at the snapshot's index, 0 if it doesn't have it
}

func (d *disk) snapshotPath() string { return filepath.Join(d.dir, "snapshot.json") }
func (d *disk) logPath() string      { return filepath.Join(d.dir, "log.jsonl") }

// openDisk reads the state in dir, which is made if it isn't there.
func openDisk(dir string) (*disk, saved, error) {
	var s saved
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, s, err
	}
	d := &disk{dir: dir}
	data, err := os.ReadFile(d.snapshotPath())
	switch {
	case err == nil:
		body, err := checked(bytes.TrimSuffix(data, []byte("\n")))
		if err == nil {
			err = json.Unmarshal(body, &s.snap)
		}
		if err != nil {
			return nil, s, fmt.Errorf("%s: %w", d.snapshotPath(), err)
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, s, err
	}
	good, err := d.replay(&s)
	if err != nil {
		return nil, s, fmt.Errorf("%s: %w", d.logPath(), err)
	}
	d.hard = s.hard
	if s.after < s.snap.Index {
		// The crash came between the snapshot and its log file. What the old one has after the snapshot
		// belongs to it only if they agree on the entry where they meet.
		if s.joint != s.snap.Term {
			s.entries = nil
		}
		if good, err = d.startLog(s.snap.Index, s.entries, s.commit); err != nil {
			return nil, s, err
		}
	}
	if d.file, err = os.OpenFile(d.logPath(), os.O_CREATE|os.O_RDWR, 0o600); err != nil {
		return nil, s, err
	}
	// What a crash cut short goes, so the next line starts on a line of its own.
	if err := errors.Join(d.file.Truncate(good), seekEnd(d.file), syncDir(dir)); err != nil {
		d.file.Close()
		return nil, s, err
	}
	return d, s, nil
}

func seekEnd(f *os.File) error {
	_, err := f.Seek(0, io.SeekEnd)
	return err
}

// replay reads the log file into s and says how much of it is whole.
func (d *disk) replay(s *saved) (int64, error) {
	f, err := os.Open(d.logPath())
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var good int64
	r := bufio.NewReader(f)
	for n := 1; ; n++ {
		text, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return good, nil // no line break: cut short, or the end
		}
		if err != nil {
			return 0, err
		}
		body, err := checked(text[:len(text)-1])
		if err != nil {
			if _, end := r.Peek(1); errors.Is(end, io.EOF) {
				return good, nil // the disk may write the line break before the rest
			}
			return 0, fmt.Errorf("line %d: %w", n, err)
		}
		var l line
		if err := json.Unmarshal(body, &l); err != nil {
			return 0, fmt.Errorf("line %d: %w", n, err)
		}
		if n == 1 {
			s.after = l.After
		}
		s.commit = max(s.commit, l.Commit)
		if l.Hard != nil {
			s.hard = *l.Hard
		}
		if err := s.add(l.Entries); err != nil {
			return 0, fmt.Errorf("line %d: %w", n, err)
		}
		good += int64(len(text))
	}
}

// add puts entries into the log at their index, in place of what was there from the first one on.
func (s *saved) add(entries []raft.Entry) error {
	for _, e := range entries {
		if e.Index <= s.snap.Index {
			// The snapshot has it (see openDisk). Whatever came after this position is replaced, too.
			s.entries, s.joint = nil, 0
			if e.Index == s.snap.Index {
				s.joint = e.Term
			}
			continue
		}
		at := e.Index - s.snap.Index - 1
		if at > uint64(len(s.entries)) {
			return fmt.Errorf("entry %d is missing", s.snap.Index+uint64(len(s.entries))+1)
		}
		s.entries = append(s.entries[:at], e)
	}
	return nil
}

func withSum(body []byte) []byte {
	return append(fmt.Appendf(nil, "%08x ", crc32.ChecksumIEEE(body)), append(body, '\n')...)
}

func checked(text []byte) ([]byte, error) {
	if len(text) < 9 || text[8] != ' ' {
		return nil, errors.New("damaged")
	}
	sum, err := strconv.ParseUint(string(text[:8]), 16, 32)
	if err != nil || uint32(sum) != crc32.ChecksumIEEE(text[9:]) {
		return nil, errors.New("damaged: the checksum doesn't match")
	}
	return text[9:], nil
}

// save writes votes and entries and returns once they are on the disk.
func (d *disk) save(hard *raft.HardState, entries []raft.Entry, commit uint64) error {
	if hard == nil && len(entries) == 0 {
		return nil
	}
	if hard != nil {
		d.hard = *hard
	}
	body, err := json.Marshal(line{Commit: commit, Hard: hard, Entries: entries})
	if err != nil {
		return err
	}
	if _, err := d.file.Write(withSum(body)); err != nil {
		return err
	}
	return d.file.Sync()
}

// compact saves a snapshot and starts a log file with the entries after it. After an error file is nil if
// the node can't go on; otherwise the old log file still is, and a snapshot of what was applied may be
// left for later. One from a leader may not: the old log can have entries that contradict it.
func (d *disk) compact(snap raft.Snapshot, rest []raft.Entry, commit uint64) error {
	body, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	if err := replace(d.snapshotPath(), withSum(body)); err != nil {
		return err
	}
	d.file.Close() // Windows doesn't replace an open file
	_, err = d.startLog(snap.Index, rest, commit)
	file, openErr := os.OpenFile(d.logPath(), os.O_RDWR, 0o600)
	if openErr != nil {
		d.file = nil
		return errors.Join(err, openErr)
	}
	d.file = file
	return errors.Join(err, seekEnd(file))
}

// startLog writes a log file with what follows the snapshot at index, and says how long it is.
func (d *disk) startLog(index uint64, entries []raft.Entry, commit uint64) (int64, error) {
	body, err := json.Marshal(line{Commit: commit, After: index, Hard: &d.hard, Entries: entries})
	if err != nil {
		return 0, err
	}
	data := withSum(body)
	return int64(len(data)), replace(d.logPath(), data)
}

func (d *disk) close() error {
	if d.file == nil {
		return nil
	}
	return d.file.Close()
}

// replace writes a file so that a crash leaves the old one or the new one.
func replace(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	// On Windows a file that someone reads (a backup, a virus scanner) can't be replaced; most let go soon.
	for try := 0; ; try++ {
		if err = os.Rename(tmp, path); err == nil {
			break
		}
		if try == 10 {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return syncDir(filepath.Dir(path))
}

// syncDir makes a rename or a new file last. Windows can't, and doesn't need it.
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Sync(); err != nil && os.PathSeparator == '/' {
		return err
	}
	return nil
}
