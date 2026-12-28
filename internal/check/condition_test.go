package check

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/clock"
	"github.com/Gallileee/pulsewatch/internal/config"
)

func problemWith(value string, c config.JSONCondition) string {
	return jsonProblem([]byte(`{"v":`+value+`}`), map[string]config.JSONValue{"v": {Condition: &c}}, now)
}

func TestJSONLimits(t *testing.T) {
	for _, c := range []struct {
		value           string
		atLeast, atMost any
		ok              bool
	}{
		{"100", nil, 100, true}, {"101", nil, 100, false}, {"99.999", nil, 100, true}, {"1e2", nil, 100, true}, {"1e3", nil, 100, false},
		{"100", 100, nil, true}, {"99.999", 100, nil, false}, {"9", 10, nil, false}, {"10", 9, nil, true},
		{"0", 0, 0, true}, {"-0", 0, 0, true}, {"-1", 0, nil, false}, {"1", nil, 0, false}, {"0", nil, -1, false}, {"0", -1, nil, true},
		{"-5", -10, -1, true}, {"-11", -10, -1, false}, {"-0.5", -10, -1, false}, {"-100", nil, -20, true}, {"-20", nil, -100, false},
		{"0.05", json.Number("0.049"), json.Number("0.051"), true}, {"0.5", nil, json.Number("0.051"), false},
		{"9007199254740993", nil, 9007199254740992, false}, {"9007199254740993", 9007199254740993, nil, true},
		{"1e999999999", nil, 5, false}, {"1e999999999", 5, nil, true}, {"1e-999999999", nil, 5, true},
		{"1e99999999999999999999", 5, nil, false}, // an absurd exponent is no number to rely on
		{`"5"`, 1, 10, false}, {"null", nil, 10, false}, {"true", 0, 10, false}, {"{}", 0, 10, false}, {"[5]", 0, 10, false},
	} {
		problem := problemWith(c.value, config.JSONCondition{AtLeast: c.atLeast, AtMost: c.atMost})
		if (problem == "") != c.ok {
			t.Errorf("%s in [%v, %v]: %q, want ok: %v", c.value, c.atLeast, c.atMost, problem, c.ok)
		}
	}
}

func TestJSONOneOf(t *testing.T) {
	list := config.JSONCondition{OneOf: []any{"ok", 2, nil}}
	for value, ok := range map[string]bool{`"ok"`: true, "2": true, "2.0": true, "null": true, `"2"`: false, `"OK"`: false, "3": false, "false": false, "[]": false} {
		if problem := problemWith(value, list); (problem == "") != ok {
			t.Errorf("%s: %q, want ok: %v", value, problem, ok)
		}
	}
}

func TestJSONNewerThan(t *testing.T) {
	const limit = 26 * time.Hour
	text := func(at time.Time) string { return `"` + at.Format(time.RFC3339Nano) + `"` }
	for _, c := range []struct{ value, problem string }{
		{text(now), ""}, {text(now.Add(-limit)), ""}, {text(now.Add(-limit - time.Second)), "is too old"},
		{text(now.Add(-limit).In(time.FixedZone("", 5*3600))), ""}, // the same moment, written elsewhere
		{text(now.Add(5 * time.Minute)), ""}, {text(now.Add(5*time.Minute + time.Second)), "is in the future"},
		{fmt.Sprint(now.Unix()), ""}, {fmt.Sprint(now.Add(-limit).Unix()), ""}, {fmt.Sprint(now.Add(-limit).Unix() - 1), "is too old"},
		{fmt.Sprintf("%d.25", now.Unix()), ""},
		{fmt.Sprint(now.UnixMilli()), ""}, {fmt.Sprint(now.Add(-limit).UnixMilli() - 1), "is too old"},
		{"0", "is too old"}, {"-5", "is too old"}, {fmt.Sprint(now.UnixMicro()), "isn't a time"}, {"1e999", "isn't a time"},
		{`"2026-11-21 12:00:00"`, "isn't a time"}, {`"2026-11-21T12:00:00"`, "isn't a time"}, {`"never"`, "isn't a time"}, {`""`, "isn't a time"},
		{fmt.Sprintf("%q", fmt.Sprint(now.Unix())), "isn't a time"}, {"null", "isn't a time"}, {"true", "isn't a time"}, {"{}", "isn't a time"},
	} {
		problem := problemWith(c.value, config.JSONCondition{NewerThan: config.Duration(limit)})
		if c.problem == "" && problem != "" || !strings.HasSuffix(problem, c.problem) {
			t.Errorf("%s: %q, want %q", c.value, problem, c.problem)
		}
	}
}

func TestJSONConditionsMustAllHold(t *testing.T) {
	both := config.JSONCondition{AtLeast: 1, AtMost: 9, OneOf: []any{5, 50}}
	for value, ok := range map[string]bool{"5": true, "50": false, "6": false, "0": false} {
		if problem := problemWith(value, both); (problem == "") != ok {
			t.Errorf("%s: %q, want ok: %v", value, problem, ok)
		}
	}
	missing := jsonProblem([]byte(`{}`), map[string]config.JSONValue{"v": {Condition: &both}}, now)
	if missing != `the JSON has nothing at "v"` {
		t.Errorf("missing: %q", missing)
	}
}

// The clock is the checker's: a backup that was fresh yesterday is too old today. What the page
// and the log say has neither the limit nor the answer.
func TestHTTPJSONConditions(t *testing.T) {
	body := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
	defer srv.Close()
	h := httpChecker(srv.URL)
	time0 := clock.NewFake(now)
	h.Clock = time0
	h.ExpectJSON = map[string]config.JSONValue{
		"backup": {Condition: &config.JSONCondition{NewerThan: config.Duration(26 * time.Hour)}},
		"queue":  {Condition: &config.JSONCondition{AtMost: 7654321}},
		"state":  {Condition: &config.JSONCondition{OneOf: []any{"S3CRET-expected"}}},
	}
	good := fmt.Sprintf(`{"backup":%q,"queue":5,"state":"S3CRET-expected"}`, now.Format(time.RFC3339))
	const wrong = "HTTP 200, but a JSON value isn't as expected"
	check := func(name, message, detail string) {
		t.Helper()
		r := h.Check(context.Background())
		if r.Message != message || !strings.HasSuffix(r.Detail, detail) || (detail == "") != (r.Detail == "") || (r.Status == Up) != (detail == "") {
			t.Errorf("%s: %s %q (detail %q), want %q (%q)", name, r.Status, r.Message, r.Detail, message, detail)
		}
		for _, secret := range []string{"S3CRET", "7654321", "8765432", "26h", "2026"} {
			if strings.Contains(r.Message+r.Detail, secret) {
				t.Errorf("%s: %q (detail %q) has %s", name, r.Message, r.Detail, secret)
			}
		}
		assertPublic(t, name, r)
	}
	body = good
	check("good", "HTTP 200", "")
	body = strings.Replace(good, `"queue":5`, `"queue":8765432`, 1)
	check("queue", wrong, `the JSON value at "queue" is over its limit`)
	body = strings.Replace(good, `"queue":5`, `"queue":"S3CRET-got"`, 1)
	check("text", wrong, `the JSON value at "queue" isn't a number`)
	body = strings.Replace(good, "S3CRET-expected", "S3CRET-got", 1)
	check("state", wrong, `the JSON value at "state" isn't as expected`)
	body = good
	time0.Advance(27 * time.Hour)
	check("a day later", wrong, `the JSON value at "backup" is too old`)
}
