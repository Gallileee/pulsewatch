package store

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"os"

	"github.com/Gallileee/pulsewatch/internal/incident"
)

// journalLines is how many times SaveChanges adds to the journal before it writes the whole
// history again.
const journalLines = 60

// journalLine is what changed since the line (or the history file) before it. A series in it has
// only its new points and the hours they are in.
type journalLine struct {
	Of string `json:"of"` // the history file's Journal
	file
}

// JournalPath is where SaveChanges keeps what changed since the history file at path was written.
func JournalPath(path string) string { return path + ".journal" }

// SaveChanges saves the store like Save, but mostly by adding a line to a journal next to path:
// the whole history is megabytes, and in a minute only a few numbers of it change. The history file
// names its journal, so a journal left from an older one isn't applied to it. A line cut short by a
// crash is ignored when loading: that loses the last save, as a crash while writing the whole file
// would.
func (s *Store) SaveChanges(path string) error {
	s.saving.Lock()
	defer s.saving.Unlock()
	s.mu.Lock()
	id := s.journal
	if id == "" || s.lines >= journalLines {
		s.mu.Unlock()
		return s.save(path, rand.Text())
	}
	first := s.lines == 0
	data, err := json.Marshal(s.changes(id))
	s.saved(id, s.lines+1)
	s.mu.Unlock()
	if err == nil {
		err = appendLine(JournalPath(path), append(data, '\n'), first)
	}
	if err != nil {
		// The journal may lack this line or end in half of it: write everything next time.
		s.mu.Lock()
		s.journal = ""
		s.mu.Unlock()
	}
	return err
}

// changes is what isn't saved yet. Hold mu.
func (s *Store) changes(id string) journalLine {
	line := journalLine{id, file{Version: fileVersion, Series: map[string]*Series{}, Trackers: s.trackers, Announced: s.announced, Heartbeats: s.heartbeats}}
	for id, sr := range s.series {
		if sr.unsaved == 0 {
			continue
		}
		from := len(sr.Hours)
		for from > 0 && sr.Hours[from-1].Start >= sr.unsavedFrom {
			from--
		}
		line.Series[id] = &Series{Last: sr.Last, Recent: sr.Recent[max(0, len(sr.Recent)-sr.unsaved):], Hours: sr.Hours[from:]}
	}
	for _, inc := range s.incidents {
		if s.unsavedIncidents[inc.ID] {
			line.Incidents = append(line.Incidents, inc)
		}
	}
	return line
}

// saved notes that everything up to now is in the journal's first lines, or in the history file.
// Hold mu.
func (s *Store) saved(journal string, lines int) {
	s.journal, s.lines = journal, lines
	for _, sr := range s.series {
		sr.unsaved = 0
	}
	clear(s.unsavedIncidents)
}

func appendLine(path string, line []byte, first bool) error {
	flags := os.O_WRONLY | os.O_CREATE | os.O_APPEND
	if first {
		flags |= os.O_TRUNC // the journal of an older history file
	}
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(line)
	return errors.Join(err, f.Sync(), f.Close())
}

// replay applies the lines of the journal at path that belong to the history file it names.
func (s *Store) replay(path, id string) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // nothing was added yet
	}
	if err != nil {
		return err
	}
	for text := range bytes.Lines(data) {
		var line journalLine
		if json.Unmarshal(text, &line) != nil || line.Of != id || line.Version != fileVersion {
			continue
		}
		for id, changed := range line.Series {
			if changed == nil || changed.Last == nil {
				continue
			}
			sr := s.series[id]
			if sr == nil {
				sr = &Series{}
				s.series[id] = sr
			}
			sr.Last = changed.Last
			sr.addRecent(changed.Recent...)
			for _, h := range changed.Hours {
				*sr.hour(h.Start) = h
			}
			sr.prune()
		}
		for _, inc := range line.Incidents {
			s.saveIncident(inc)
		}
		s.trackers, s.announced = line.Trackers, line.Announced
		if s.trackers == nil {
			s.trackers = map[string]incident.State{}
		}
		for id, state := range line.Heartbeats { // none goes away but by Forget, which starts a new file
			s.heartbeats[id] = state
		}
	}
	return nil
}
