package web

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/config"
)

func TestUpdateChangesWhatIsServed(t *testing.T) {
	s, _ := newServer(fixture())
	h := s.Handler()
	window := config.Maintenance{Title: "Disk swap", Start: config.Time{Time: now.Add(time.Hour)},
		End: config.Time{Time: now.Add(2 * time.Hour)}}
	s.Update("Acme services", "https://new.test", targets[1:2], []config.Maintenance{window})

	page := get(t, h, "/").Body.String()
	for _, want := range []string{"Acme services", "API", "Disk swap"} {
		if !strings.Contains(page, want) {
			t.Errorf("page has no %q", want)
		}
	}
	var status Page
	if err := json.Unmarshal(get(t, h, "/api/status").Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if len(status.Targets) != 1 || status.Targets[0].ID != "api" {
		t.Errorf("targets %+v", status.Targets) // the removed target's incidents stay in the history
	}
	if ics := get(t, h, "/maintenance.ics").Body.String(); !strings.Contains(ics, "Disk swap") {
		t.Errorf("calendar:\n%s", ics)
	}
	if feed := get(t, h, "/incidents.atom").Body.String(); !strings.Contains(feed, "https://new.test/#target-api") {
		t.Errorf("feed:\n%s", feed)
	}
	dir := t.TempDir()
	if err := s.WriteSite(dir); err != nil {
		t.Fatal(err)
	}
}

// Requests during an update see the old config or the new one, never half of each (go test
// -race finds unguarded reads).
func TestUpdateWhileServing(t *testing.T) {
	s, _ := newServer(fixture())
	h := s.Handler()
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				for _, path := range []string{"/", "/api/status", "/maintenance.ics", "/incidents.atom", "/partials/live"} {
					if code := get(t, h, path).Code; code != 200 {
						t.Errorf("GET %s: %d", path, code)
					}
				}
			}
		}()
	}
	for i := range 50 {
		s.Update("Title", "https://new.test", targets[:1+i%3], nil)
	}
	wg.Wait()
}
