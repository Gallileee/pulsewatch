package metrics

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

// panelLimit finds the stalled-check limit in the panel's query: the age of the latest check
// divided by clamp_min(N * interval, M).
var panelLimit = regexp.MustCompile(`(?s)\(time\(\)\s*-\s*pulsewatch_last_check_timestamp_seconds[^)]*\)\s*/\s*on\(target\)\s*clamp_min\((\d+)\s*\*\s*pulsewatch_check_interval_seconds,\s*(\d+)\)`)

// The "Since the last check" panel shows each target's distance to the PulsewatchChecksStalled
// limit, with the same multiple and lower bound as the rule, so red (100%) means the rule's
// condition holds. A plain count of intervals turned orange for targets checked every 10s
// although Prometheus, scraping every 30s, simply hadn't seen their latest check yet.
func TestLastCheckPanelMatchesStalledRule(t *testing.T) {
	i := slices.IndexFunc(loadRules(t), func(r alertRule) bool { return r.Alert == "PulsewatchChecksStalled" })
	if i < 0 {
		t.Fatal("no PulsewatchChecksStalled alert")
	}
	rule := intervalLimit.FindStringSubmatch(loadRules(t)[i].Expr)
	if rule == nil {
		t.Fatal("PulsewatchChecksStalled has no interval limit")
	}

	data, err := os.ReadFile(filepath.Join(grafanaDir, "dashboards", "pulsewatch.json"))
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Panels []struct {
			Title   string `json:"title"`
			Targets []struct {
				Expr string `json:"expr"`
			} `json:"targets"`
			FieldConfig struct {
				Defaults struct {
					Unit       string `json:"unit"`
					Thresholds struct {
						Steps []struct {
							Color string   `json:"color"`
							Value *float64 `json:"value"`
						} `json:"steps"`
					} `json:"thresholds"`
				} `json:"defaults"`
			} `json:"fieldConfig"`
		} `json:"panels"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range d.Panels {
		if p.Title != "Since the last check" {
			continue
		}
		found = true
		if len(p.Targets) != 1 {
			t.Fatalf("%d queries, want 1", len(p.Targets))
		}
		m := panelLimit.FindStringSubmatch(p.Targets[0].Expr)
		if m == nil {
			t.Fatalf("query %q doesn't divide by the stalled-check limit", p.Targets[0].Expr)
		}
		if m[1] != rule[1] || m[2] != rule[2] {
			t.Errorf("panel limit clamp_min(%s * interval, %s), rule clamp_min(%s * interval, %s)", m[1], m[2], rule[1], rule[2])
		}
		def := p.FieldConfig.Defaults
		if def.Unit != "percentunit" {
			t.Errorf("unit %q, want percentunit (a share of the limit)", def.Unit)
		}
		steps := def.Thresholds.Steps
		if n := len(steps); n == 0 || steps[n-1].Color != "red" || steps[n-1].Value == nil || *steps[n-1].Value != 1 {
			t.Errorf("thresholds %+v: the last step should be red at 1 (the limit)", steps)
		}
	}
	if !found {
		t.Error(`no "Since the last check" panel`)
	}
}
