package notify

import (
	"fmt"
	"strings"
	"time"
)

// Kinds of alert about planned maintenance (windows with notify: true).
const (
	KindMaintenanceStarted = "maintenance_started"
	KindMaintenanceEnded   = "maintenance_ended"
)

// Window is the maintenance time an alert is about: one time of a repeating window.
type Window struct {
	Title string    `json:"title"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	// Targets are the names of the targets it covers; empty covers all of them.
	Targets []string `json:"targets,omitempty"`
	Note    string   `json:"note,omitempty"`
}

// span writes the window's time: "13 Dec 02:00–03:00 UTC", or with both dates when it ends
// on another day.
func (w Window) span() string {
	start, end := w.Start.UTC(), w.End.UTC()
	if start.YearDay() == end.YearDay() && start.Year() == end.Year() {
		return start.Format("2 Jan 15:04") + "–" + end.Format("15:04 UTC")
	}
	return start.Format("2 Jan 15:04") + " – " + end.Format("2 Jan 15:04 UTC")
}

func (w Window) targets() string {
	if len(w.Targets) == 0 {
		return "all targets"
	}
	return strings.Join(w.Targets, ", ")
}

// headline is the first sentence of the alert: the chat message and the email subject.
func (a Alert) maintenanceHeadline() string {
	if a.Kind == KindMaintenanceEnded {
		return "✅ Maintenance over: " + a.Maintenance.Title
	}
	return "🔧 Maintenance started: " + a.Maintenance.Title
}

// consequence says what the change means for the alerts.
func (a Alert) maintenanceConsequence() string {
	if a.Kind == KindMaintenanceEnded {
		return "Failures alert again."
	}
	return "Failures won't alert until it ends."
}

func (a Alert) maintenanceText() string {
	return fmt.Sprintf("%s (%s, %s). %s", a.maintenanceHeadline(), a.Maintenance.span(), a.Maintenance.targets(), a.maintenanceConsequence())
}

func (a Alert) maintenanceBody(body *strings.Builder) {
	w := a.Maintenance
	when := func(t time.Time) string { return t.UTC().Format("2 Jan 2006 15:04") }
	_, headline, _ := strings.Cut(a.maintenanceHeadline(), " ") // without the emoji
	fmt.Fprintf(body, "%s. %s\n\n", headline, a.maintenanceConsequence())
	fmt.Fprintf(body, "Window:  %s to %s UTC\n", when(w.Start), when(w.End))
	fmt.Fprintf(body, "Targets: %s\n", w.targets())
	if w.Note != "" {
		fmt.Fprintf(body, "Note:    %s\n", oneLine(w.Note))
	}
}
