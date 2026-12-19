package metrics

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Every alert rule links to its section of docs/alerts.md (the runbook_url annotation), and
// that file has a section for every rule and for nothing else, so a new or renamed rule
// can't ship without one.

const (
	runbookFile = "../../docs/alerts.md"
	runbookBase = "https://github.com/Gallileee/pulsewatch/blob/main/docs/alerts.md"
)

// A section heading: "## PulsewatchTargetDown". GitHub's anchor for it is the name in lower case.
var runbookHeading = regexp.MustCompile(`(?m)^## (\S+)\s*$`)

func TestRulesLinkToTheirRunbook(t *testing.T) {
	for _, r := range loadRules(t) {
		want := runbookBase + "#" + strings.ToLower(r.Alert)
		if got := r.Annotations["runbook_url"]; got != want {
			t.Errorf("%s: runbook_url = %q, want %q", r.Alert, got, want)
		}
	}
}

func TestRunbookHasASectionPerRule(t *testing.T) {
	data, err := os.ReadFile(runbookFile)
	if err != nil {
		t.Fatal(err)
	}
	var headings []string
	for _, m := range runbookHeading.FindAllStringSubmatch(string(data), -1) {
		if slices.Contains(headings, m[1]) {
			t.Errorf("%s: section %s twice", runbookFile, m[1])
		}
		headings = append(headings, m[1])
	}
	var alerts []string
	for _, r := range loadRules(t) {
		alerts = append(alerts, r.Alert)
		if !slices.Contains(headings, r.Alert) {
			t.Errorf("%s has no section ## %s", runbookFile, r.Alert)
		}
	}
	for _, h := range headings {
		if !slices.Contains(alerts, h) {
			t.Errorf("%s: section ## %s, but no rule has that name", runbookFile, h)
		}
	}
}
