package web

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/store"
)

// now is 12:00, the start of the last step.
func recordAt(st *store.Store, ago time.Duration, status check.Status, ms ...int) {
	for i, m := range ms {
		st.Record(check.Result{TargetID: "web", At: now.Add(time.Duration(i)*time.Second - ago), Status: status,
			Latency: time.Duration(m) * time.Millisecond, Message: "HTTP 200"})
	}
}

func TestResponseChart(t *testing.T) {
	st := store.New()
	recordAt(st, 9*24*time.Hour, check.Up, 9000) // before the week
	recordAt(st, 165*time.Hour, check.Up, 100, 100, 100)
	recordAt(st, 162*time.Hour, check.Up, 100, 100, 400)
	recordAt(st, 30*time.Hour, check.Down, 9000)
	recordAt(st, 0, check.Degraded, 200)
	r := responseView(st, "web", now)
	if r == nil || r.Chart == nil {
		t.Fatalf("no chart: %+v", r)
	}
	if r.Checks != 7 || r.MedianMs < 95 || r.MedianMs > 105 || r.P95Ms < 380 || r.P95Ms > 420 {
		t.Errorf("week %+v", r)
	}
	c := r.Chart
	if len(c.Steps) != 3 || c.Steps[0].X != 0 || c.Steps[1].X != 10 || c.Steps[2].X != c.Width-10 {
		t.Errorf("steps %+v", c.Steps)
	}
	if strings.Count(c.Median, "M") != 2 || strings.Count(c.Band, "Z") != 2 || !strings.HasSuffix(c.Median, "H560") {
		t.Errorf("two runs with a gap between them: %q, %q", c.Median, c.Band)
	}
	if !strings.Contains(c.Band, "V1.0 ") { // the highest p95 touches the top
		t.Errorf("band %q", c.Band)
	}
	if want := "14 Nov 2026, 15:00–18:00 UTC: median "; !strings.HasPrefix(c.Steps[0].Label, want) || !strings.HasSuffix(c.Steps[0].Label, "(3 good checks)") {
		t.Errorf("label %q, want %q…", c.Steps[0].Label, want)
	}
}

func TestResponseChartNeedsTwoSteps(t *testing.T) {
	st := store.New()
	recordAt(st, time.Hour, check.Down, 9000)
	if r := responseView(st, "web", now); r != nil {
		t.Errorf("only failures: %+v", r)
	}
	recordAt(st, 0, check.Up, 100, 100)
	if r := responseView(st, "web", now); r == nil || r.Chart != nil || r.Checks != 2 {
		t.Errorf("one step: %+v", r)
	}
	s, _ := newServer(st)
	if page := get(t, s.Handler(), "/").Body.String(); !strings.Contains(page, `class="spark"`) || strings.Contains(page, `class="response"`) {
		t.Error("one step: the page should still have the line of the last checks")
	}
}

func TestPageShowsTheWeek(t *testing.T) {
	st := store.New()
	recordAt(st, 24*time.Hour, check.Up, 100, 100)
	recordAt(st, 0, check.Up, 100, 100)
	s, _ := newServer(st)
	h := s.Handler()
	page := get(t, h, "/").Body.String()
	for _, want := range []string{`class="response"`, "Response time, last 7 days", "20 Nov 2026, 12:00–15:00 UTC: median "} {
		if !strings.Contains(page, want) {
			t.Errorf("no %q in the page", want)
		}
	}
	if strings.Contains(page, `class="spark"`) || strings.Contains(page, "style=") {
		t.Error("two charts, or an inline style (the CSP blocks it)")
	}
	var body struct {
		Targets []struct {
			Response *ResponseView `json:"response_7d"`
		}
	}
	if err := json.Unmarshal(get(t, h, "/api/status").Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if r := body.Targets[0].Response; r == nil || r.Checks != 4 || r.MedianMs == 0 || r.P95Ms == 0 {
		t.Errorf("JSON %+v", r)
	}
	if body.Targets[1].Response != nil {
		t.Error("a target without checks has response times")
	}
}

func TestNoExpectedJSONInTheOutput(t *testing.T) {
	list := []config.Target{{ID: "web", Name: "Web", Type: config.TypeHTTP, ExpectJSON: map[string]config.JSONValue{"private.path": {Value: "S3CRET"}}}}
	data, err := json.Marshal(Build("x", list, nil, store.New(), now))
	if err != nil || strings.Contains(string(data), "S3CRET") || strings.Contains(string(data), "private.path") {
		t.Errorf("%s %v", data, err)
	}
}

func TestStatusThatCannotBeWrittenIsAnError(t *testing.T) {
	st := store.New()
	st.Record(check.Result{TargetID: "web", At: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), Status: check.Up}) // no such year in JSON
	s, _ := newServer(st)
	if rec := get(t, s.Handler(), "/api/status"); rec.Code != 500 || rec.Body.Len() == 0 {
		t.Errorf("%d, %d bytes", rec.Code, rec.Body.Len())
	}
}
