package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestProblemsNameTheirLine(t *testing.T) {
	_, err := Parse([]byte(`title: x
alerts:
  - format: pager
targets:
  - name: Web
    url: https://example.com
  # a comment
  - name: Database
    type: tcp
    host: db.internal
maintenance:
  - title: Upgrade
`))
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{
		"line 3: alerts[0]: format",
		`line 8: target "Database": host isn't host:port`,
		`line 12: maintenance "Upgrade": needs a start`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
}

func TestUnknownKeysNameTheLikelyOne(t *testing.T) {
	for text, want := range map[string]string{
		"targets:\n  - name: a\n    intervall: 10s\n":  `line 3: unknown key "intervall"; did you mean "interval"?`,
		"targets:\n  - name: a\n    expect-body: x\n":  `line 3: unknown key "expect-body"; did you mean "expect_body"?`,
		"targets:\n  - name: a\n    Timeout: 1s\n":     `line 3: unknown key "Timeout"; did you mean "timeout"?`,
		"incidents:\n  failure_to_open: 1\n":           `line 2: unknown key "failure_to_open"; did you mean "failures_to_open"?`,
		"target:\n  - name: a\n":                       `line 1: unknown key "target"; did you mean "targets"?`,
		"alerts:\n  - nmae: a\n":                       `line 2: unknown key "nmae"; did you mean "name"?`,
		"targets:\n  - name: a\n    retries_on_x: 3\n": `line 3: unknown key "retries_on_x"`,
		"titel: a\ntargets:\n  - name: a\n    ur: x\n": `line 4: unknown key "ur"; did you mean "url"?`,
	} {
		_, err := Parse([]byte(text))
		if err == nil || !strings.Contains(err.Error()+"\n", want+"\n") {
			t.Errorf("%q: %v, want %q", text, err, want)
		}
	}
	if near := nearestKey("retries_on_x", "Target"); near != "" {
		t.Errorf("retries_on_x: suggested %q", near)
	}
}

func TestExpectJSON(t *testing.T) {
	t.Setenv("EXPECTED_VERSION", "v2")
	cfg, err := Parse([]byte(`
targets:
  - name: a
    url: http://a.test
    expect_json:
      status: ok
      version: ${EXPECTED_VERSION}
      quoted: "1"
      count: 3
      ratio: 0.5
      checks.database.ok: true
      error: null
      day: 2026-12-24
`))
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]any{"status": "ok", "version": "v2", "quoted": "1", "count": 3, "ratio": json.Number("0.5"),
		"checks.database.ok": true, "error": nil, "day": "2026-12-24"} {
		got, ok := cfg.Targets[0].ExpectJSON[path]
		if !ok || got.Value != want {
			t.Errorf("%s: %#v (%v), want %#v", path, got.Value, ok, want)
		}
	}
	for _, bad := range []string{"{a: [S3CRET]}", "{a: {b: S3CRET}}", "{a: .nan}", "{a: .inf}", "{a..b: 1}", "{'': 1}", "{a.: 1}"} {
		_, err := Parse([]byte("targets:\n  - name: a\n    url: http://a.test\n    expect_json: " + bad + "\n"))
		if err == nil || !strings.Contains(err.Error(), "expect_json") || strings.Contains(err.Error(), "S3CRET") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestTCPTarget(t *testing.T) {
	parse := func(fields string) error {
		_, err := Parse([]byte("targets:\n  - name: a\n    type: tcp\n    " + fields + "\n"))
		return err
	}
	for _, good := range []string{"host: db.test:5432", "host: '[::1]:5432'", "{host: db.test:5432, degraded_after: 1s}"} {
		good = strings.NewReplacer("{", "", "}", "", ", ", "\n    ").Replace(good)
		if err := parse(good); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}
	for _, bad := range []string{"host: db.test", "host: ':5432'", "host: db.test:0", "host: db.test:70000", "host: db.test:postgres",
		"host: https://db.test/?token=S3CRET", "interval: 1m"} {
		if err := parse(bad); err == nil || !strings.Contains(err.Error(), "host:port") || strings.Contains(err.Error(), "S3CRET") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	if err := parse("host: db.test:1\n    expect_json: {a: 1}"); err == nil || !strings.Contains(err.Error(), "for http targets") {
		t.Errorf("expect_json on tcp: %v", err)
	}
	if err := parse("host: db.test:1\n    warn_days: 3"); err == nil || !strings.Contains(err.Error(), "warn_days") {
		t.Errorf("warn_days on tcp: %v", err)
	}
	if _, err := Parse([]byte("targets:\n  - {name: a, type: dns, host: a.test, degraded_after: 1s}\n")); err == nil || !strings.Contains(err.Error(), "degraded_after") {
		t.Errorf("degraded_after on dns: %v", err)
	}
}

func TestExpectJSONThatChecksNothing(t *testing.T) {
	for _, fields := range []string{"expect_json:", "expect_json: {}", "expect_json: null", "<<: {expect_json: {}}"} {
		_, err := Parse([]byte("targets:\n  - name: a\n    url: http://a.test\n    " + fields + "\n"))
		if err == nil || !strings.Contains(err.Error(), `line 2: target "a": expect_json is empty`) {
			t.Errorf("%s: %v", fields, err)
		}
	}
	for _, bad := range []string{"1e999", "-1e999", "1e99999999999"} {
		_, err := Parse([]byte("targets:\n  - name: a\n    url: http://a.test\n    expect_json: {n: " + bad + "}\n"))
		if err == nil || !strings.Contains(err.Error(), "expect_json") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	cfg, err := Parse([]byte("targets:\n  - name: a\n    url: http://a.test\n    expect_json: {text: '1e999', big: 18446744073709551616}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if v := cfg.Targets[0].ExpectJSON; v["text"].Value != "1e999" || v["big"].Value != json.Number("18446744073709551616") {
		t.Errorf("%#v", v)
	}
}

func TestTypeErrorsLeaveTheValueOut(t *testing.T) {
	for _, text := range []string{
		"targets:\n  - name: a\n    expect_json: S3CRET`x\n",
		"targets:\n  - name: a\n    expect_json: \"S3CRET\\nx\"\n",
		"targets:\n  - name: a\n    expect_status: S3CRET\n",
		"alerts: S3CRET\n",
	} {
		_, err := Parse([]byte(text))
		if err == nil || !strings.Contains(err.Error(), "line ") || strings.Contains(err.Error(), "S3CRET") {
			t.Errorf("%q: %v", text, err)
		}
	}
}
