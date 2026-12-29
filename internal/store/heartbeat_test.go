package store

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/heartbeat"
)

func TestHeartbeatsAreKept(t *testing.T) {
	at := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "history.json")
	s := New()
	saved := func(when string) {
		t.Helper()
		if err := s.SaveChanges(path); err != nil {
			t.Fatal(err)
		}
		loaded, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := loaded.Heartbeat("backup"), s.Heartbeat("backup"); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: loaded %+v, want %+v", when, got, want)
		}
	}
	s.Signal("backup", heartbeat.Signal{Kind: heartbeat.Start, At: at})
	saved("in the history file")
	revision := s.Revision()
	s.Signal("backup", heartbeat.Signal{Kind: heartbeat.Fail, At: at.Add(time.Minute), Code: 3})
	if s.Revision() == revision {
		t.Error("the page wouldn't notice a ping")
	}
	saved("in the journal")

	data, err := s.Encode()
	if err != nil {
		t.Fatal(err)
	}
	other := New()
	if err := other.Replace(data); err != nil || !reflect.DeepEqual(other.Heartbeat("backup"), s.Heartbeat("backup")) {
		t.Errorf("replaced: %+v, %v", other.Heartbeat("backup"), err)
	}
	merged := New()
	if _, err := merged.Merge(data, at.Add(time.Hour)); err != nil || !reflect.DeepEqual(merged.Heartbeat("backup"), s.Heartbeat("backup")) {
		t.Errorf("merged: %+v, %v", merged.Heartbeat("backup"), err)
	}
	newer := New()
	newer.Signal("backup", heartbeat.Signal{Kind: heartbeat.Success, At: at.Add(2 * time.Hour)})
	if _, err := newer.Merge(data, at.Add(3*time.Hour)); err != nil || newer.Heartbeat("backup").Failed {
		t.Errorf("an old ping replaced a new one: %+v, %v", newer.Heartbeat("backup"), err)
	}
	s.Forget(nil, at)
	if s.HasHeartbeats() {
		t.Error("a target that left the config is still there")
	}
	saved("forgotten")
}

func TestPendingAndHeartbeatsInTheTotals(t *testing.T) {
	at := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)
	s := New()
	s.Record(check.Result{TargetID: "backup", At: at, Status: check.Pending, Heartbeat: true})
	if share, checks := s.Uptime("backup", time.Hour, at); share != -1 || checks != 0 {
		t.Errorf("before the first ping: uptime %v of %d checks", share, checks)
	}
	s.Record(check.Result{TargetID: "backup", At: at.Add(time.Minute), Status: check.Up, Heartbeat: true})
	if share, checks := s.Uptime("backup", time.Hour, at); share != 1 || checks != 1 {
		t.Errorf("after it: uptime %v of %d checks", share, checks)
	}
	if l := s.Latencies("backup", at.Truncate(time.Hour), time.Hour, 1); l[0].Count() != 0 {
		t.Error("a heartbeat has no response time")
	}
}
