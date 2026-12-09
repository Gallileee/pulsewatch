package monitor

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/clock"
	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/notify"
	"github.com/Gallileee/pulsewatch/internal/store"
)

// upTargets is setup with n targets that are always up, on the fake clock.
func upTargets(t *testing.T, n int) (*Monitor, *alerts, *clock.Fake) {
	t.Helper()
	targets := make([]*scripted, n)
	checkers := make([]check.Checker, n)
	for i := range n {
		targets[i] = &scripted{statuses: []check.Status{check.Up}}
		checkers[i] = targets[i]
	}
	mon, sent, clk := setup(t, checkers...)
	for _, s := range targets {
		s.clk = clk
	}
	return mon, sent, clk
}

func kinds(alerts []notify.Alert) []string {
	var out []string
	for _, a := range alerts {
		out = append(out, a.Kind)
	}
	return out
}

func sameKinds(got []notify.Alert, want ...string) bool {
	k := kinds(got)
	if len(k) != len(want) {
		return false
	}
	for i := range k {
		if k[i] != want[i] {
			return false
		}
	}
	return true
}

func TestMaintenanceStartAndEndAreAnnouncedOnce(t *testing.T) {
	mon, sent, clk := upTargets(t, 2)
	w := window(10*time.Minute, 70*time.Minute)
	w.Title, w.Notify, w.Targets, w.Note = "Backup", true, []string{"Target a"}, "Slow."
	quiet := window(0, time.Hour) // no notify: never announced
	mon.Maintenance = []config.Maintenance{quiet, w}
	checkAll := func() {
		for _, target := range mon.Targets {
			mon.CheckOnce(context.Background(), target)
		}
	}

	checkAll()
	if len(sent.sent) != 0 {
		t.Fatalf("before the window: %v", kinds(sent.sent))
	}
	clk.Set(t0.Add(11 * time.Minute))
	checkAll() // two checks during it: one alert
	clk.Advance(time.Minute)
	checkAll()
	if !sameKinds(sent.sent, notify.KindMaintenanceStarted) {
		t.Fatalf("during: %v", kinds(sent.sent))
	}
	got := sent.sent[0]
	want := notify.Window{Title: "Backup", Start: t0.Add(10 * time.Minute), End: t0.Add(70 * time.Minute), Targets: []string{"Target a"}, Note: "Slow."}
	if got.Maintenance == nil || got.Maintenance.Title != want.Title || !got.Maintenance.Start.Equal(want.Start) ||
		!got.Maintenance.End.Equal(want.End) || len(got.Maintenance.Targets) != 1 || got.Maintenance.Note != want.Note ||
		got.StatusPage != "https://status.test" {
		t.Errorf("alert %+v", got)
	}

	clk.Set(t0.Add(70 * time.Minute)) // the end isn't part of it
	checkAll()
	checkAll()
	if !sameKinds(sent.sent, notify.KindMaintenanceStarted, notify.KindMaintenanceEnded) {
		t.Fatalf("after: %v", kinds(sent.sent))
	}
	if !sent.sent[1].Maintenance.Start.Equal(want.Start) {
		t.Errorf("ended %+v", sent.sent[1].Maintenance)
	}
}

func TestRepeatingMaintenanceIsAnnouncedEachTime(t *testing.T) {
	mon, sent, clk := upTargets(t, 1)
	w := window(0, time.Hour)
	w.Repeat, w.Notify = config.RepeatDaily, true
	mon.Maintenance = []config.Maintenance{w}
	for _, at := range []time.Duration{30 * time.Minute, 2 * time.Hour, 24*time.Hour + 5*time.Minute, 26 * time.Hour} {
		clk.Set(t0.Add(at))
		mon.CheckOnce(context.Background(), mon.Targets[0])
	}
	if !sameKinds(sent.sent, notify.KindMaintenanceStarted, notify.KindMaintenanceEnded, notify.KindMaintenanceStarted, notify.KindMaintenanceEnded) {
		t.Fatalf("alerts %v", kinds(sent.sent))
	}
	if !sent.sent[2].Maintenance.Start.Equal(t0.Add(24 * time.Hour)) {
		t.Errorf("second time starts %v", sent.sent[2].Maintenance.Start)
	}
}

// A long daily window can leave a gap no check falls into: the next check is in its next time,
// which ends one time and starts another.
func TestBackToBackTimesAreTwoAnnouncements(t *testing.T) {
	mon, sent, clk := upTargets(t, 1)
	w := window(0, 23*time.Hour+30*time.Minute)
	w.Repeat, w.Notify = config.RepeatDaily, true
	mon.Maintenance = []config.Maintenance{w}
	for _, at := range []time.Duration{23 * time.Hour, 24*time.Hour + 10*time.Minute} {
		clk.Set(t0.Add(at))
		mon.CheckOnce(context.Background(), mon.Targets[0])
	}
	if !sameKinds(sent.sent, notify.KindMaintenanceStarted, notify.KindMaintenanceEnded, notify.KindMaintenanceStarted) {
		t.Errorf("alerts %v", kinds(sent.sent))
	}
}

// A -once run is a new process each time: what was announced must come from the data file.
func TestAnnouncementsSurviveARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.json")
	w := window(0, time.Hour)
	w.Notify = true

	mon, sent, clk := upTargets(t, 1)
	mon.Maintenance = []config.Maintenance{w}
	clk.Set(t0.Add(5 * time.Minute))
	mon.CheckOnce(context.Background(), mon.Targets[0])
	if err := mon.Store.Save(path); err != nil {
		t.Fatal(err)
	}

	next, sentNext, clkNext := upTargets(t, 1)
	loaded, err := store.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	next.Store, next.Maintenance = loaded, []config.Maintenance{w}
	clkNext.Set(t0.Add(10 * time.Minute))
	next.CheckOnce(context.Background(), next.Targets[0])
	if len(sent.sent) != 1 || len(sentNext.sent) != 0 {
		t.Fatalf("first run %v, second run %v", kinds(sent.sent), kinds(sentNext.sent))
	}
	clkNext.Set(t0.Add(time.Hour))
	next.CheckOnce(context.Background(), next.Targets[0])
	if !sameKinds(sentNext.sent, notify.KindMaintenanceEnded) {
		t.Errorf("after the window: %v", kinds(sentNext.sent))
	}
}

// Taking the window out of the config (or its notify) while it's going on ends it: failures
// count again from then on.
func TestRemovingAnAnnouncedWindowEndsIt(t *testing.T) {
	mon, sent, clk := upTargets(t, 1)
	w := window(0, time.Hour)
	w.Notify = true
	mon.Maintenance = []config.Maintenance{w}
	clk.Set(t0.Add(time.Minute))
	mon.CheckOnce(context.Background(), mon.Targets[0])
	mon.Maintenance = nil
	clk.Advance(time.Minute)
	mon.CheckOnce(context.Background(), mon.Targets[0])
	if !sameKinds(sent.sent, notify.KindMaintenanceStarted, notify.KindMaintenanceEnded) {
		t.Fatalf("alerts %v", kinds(sent.sent))
	}
	if !sent.sent[1].Maintenance.End.Equal(clk.Now()) {
		t.Errorf("cut short, but the alert says it ended at %v", sent.sent[1].Maintenance.End)
	}
}

// A check stopped by shutdown says nothing about the target, nor about the time.
func TestAStoppedCheckAnnouncesNothing(t *testing.T) {
	mon, sent, clk := upTargets(t, 1)
	w := window(0, time.Hour)
	w.Notify = true
	mon.Maintenance = []config.Maintenance{w}
	clk.Set(t0.Add(time.Minute))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	mon.CheckOnce(ctx, mon.Targets[0])
	if len(sent.sent) != 0 {
		t.Errorf("alerts %v", kinds(sent.sent))
	}
}
