package check

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/clock"
	"github.com/Gallileee/pulsewatch/internal/config"
)

func TestJSONValues(t *testing.T) {
	const body = `{"status":"ok","count":3,"one":1.0,"ratio":0.5,"id":9007199254740993,"ok":true,"error":null,
		"text":"1","checks":[{"name":"db","up":true}],"nested":{"a":{"b":"c"}},"huge":1e999999999}`
	for _, c := range []struct {
		path  string
		want  any
		match bool
	}{
		{"status", "ok", true}, {"status", "OK", false}, {"Status", "ok", false},
		{"count", 3, true}, {"count", 3.0, true}, {"count", 4, false}, {"count", "3", false}, {"count", nil, false},
		{"one", 1, true}, {"ratio", 0.5, true}, {"text", 1, false}, {"text", "1", true},
		{"id", 9007199254740993, true}, {"id", 9007199254740992, false},
		{"ok", true, true}, {"ok", false, false}, {"ok", "true", false},
		{"error", nil, true}, {"error", "", false}, {"missing", nil, false},
		{"checks.0.up", true, true}, {"checks.1.up", true, false}, {"checks.-1.up", true, false}, {"checks.x", true, false},
		{"nested.a.b", "c", true}, {"nested.a", "c", false}, {"nested.a.b.c", "c", false}, {"huge", 1, false},
	} {
		problem := jsonProblem([]byte(body), map[string]config.JSONValue{c.path: {Value: c.want}}, now)
		if (problem == "") != c.match {
			t.Errorf("%s = %#v: %q, want a match: %v", c.path, c.want, problem, c.match)
		}
	}
}

func TestHTTPExpectJSON(t *testing.T) {
	body := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
	defer srv.Close()
	h := httpChecker(srv.URL)
	h.ExpectJSON = map[string]config.JSONValue{"status": {Value: "S3CRET-expected"}, "db.ok": {Value: true}}
	const wrong = "HTTP 200, but a JSON value isn't as expected"
	for _, c := range []struct{ body, message, detail string }{
		{`{"status":"S3CRET-expected","db":{"ok":true}}`, "HTTP 200", ""},
		{`{"status":"S3CRET-got","db":{"ok":true}}`, wrong, `the JSON value at "status" isn't as expected`},
		{`{"status":"S3CRET-expected"}`, wrong, `the JSON has nothing at "db.ok"`},
		{`<html>S3CRET</html>`, "HTTP 200, but the answer isn't JSON", ""},
		{``, "HTTP 200, but the answer isn't JSON", ""},
		{`{"status":"S3CRET-expected","db":{"ok":true}} S3CRET`, "HTTP 200, but the answer isn't JSON", ""},
	} {
		body = c.body
		r := h.Check(context.Background())
		if r.Message != c.message || !strings.Contains(r.Detail, c.detail) || (c.detail == "") != (r.Detail == "") {
			t.Errorf("%s: %q (detail %q), want %q (%q)", c.body, r.Message, r.Detail, c.message, c.detail)
		}
		if (r.Status == Up) != (c.message == "HTTP 200") {
			t.Errorf("%s: %s", c.body, r.Status)
		}
		assertPublic(t, c.body, r)
	}
}

func TestTCP(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	checker, err := New(config.Target{ID: "db", Type: config.TypeTCP, Host: address, Timeout: config.Duration(5 * time.Second)},
		Options{Clock: clock.NewFake(now)})
	if err != nil {
		t.Fatal(err)
	}
	r := checker.Check(context.Background())
	if r.Status != Up || r.Message != "connected" || r.TargetID != "db" || !r.At.Equal(now) {
		t.Errorf("open port: %+v", r)
	}
	assertPublic(t, "open port", r)

	checker.(*TCP).DegradedAfter = time.Nanosecond
	for range 1000 { // a local connection can be faster than a tick of the Windows clock
		if r = checker.Check(context.Background()); r.Latency > 0 {
			break
		}
	}
	if r.Status != Degraded || !strings.HasPrefix(r.Message, "connected, slow: ") {
		t.Errorf("slow port: %+v", r)
	}
	assertPublic(t, "slow port", r)

	listener.Close()
	r = checker.Check(context.Background())
	if r.Status != Down {
		t.Errorf("closed port: %+v", r)
	}
	assertPublic(t, "closed port", r)

	checker.(*TCP).Address = "db.internal.invalid:5432"
	r = checker.Check(context.Background())
	if r.Status != Down {
		t.Errorf("unknown host: %+v", r)
	}
	assertPublic(t, "unknown host", r)
}

func TestJSONNumbersAreComparedExactly(t *testing.T) {
	for _, c := range []struct {
		got   string
		want  any
		match bool
	}{
		{"9223372036854775809", uint64(9223372036854775808), false},
		{"9223372036854775808", uint64(9223372036854775808), true},
		{"9223372036854775809.0", uint64(9223372036854775808), false},
		{"18446744073709551616", uint64(18446744073709551615), false},
		{"18446744073709551617", json.Number("18446744073709551616"), false},
		{"18446744073709551616", json.Number("18446744073709551616"), true},
		{"-9223372036854775809", int64(-9223372036854775808), false},
		{"9007199254740993", json.Number("9007199254740992.0"), false},
		{"-0", 0, true}, {"0", json.Number("-0.0"), true}, {"-0.0e5", 0, true}, {"-1", 1, false},
		{"0e999999999999999999999", 0, true},
		{"1e3", 1000, true}, {"1000", json.Number("1e+3"), true}, {"12.50", json.Number("12.5"), true}, {"0.05", json.Number(".05"), true},
		{"100", 1, false}, {"1e999999999", 1, false}, {"1e99999999999999999999", 1, false}, {"1e-999999999", 0, false},
	} {
		problem := jsonProblem([]byte(`{"n":`+c.got+`}`), map[string]config.JSONValue{"n": {Value: c.want}}, now)
		if (problem == "") != c.match {
			t.Errorf("%s = %v: %q, want a match: %v", c.got, c.want, problem, c.match)
		}
	}
}
