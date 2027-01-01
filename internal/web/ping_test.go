package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/clock"
	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/heartbeat"
	"github.com/Gallileee/pulsewatch/internal/store"
)

const pingSecret = "0123456789abcdef-secret"

type pinged struct {
	*Server
	clk  *clock.Fake
	log  bytes.Buffer
	took []string
	fail error
}

func newPinged() *pinged {
	s, _ := newServer(store.New())
	p := &pinged{Server: s, clk: clock.NewFake(now)}
	p.Clock, p.Log = p.clk, slog.New(slog.NewTextHandler(&p.log, nil))
	p.Targets = []config.Target{
		{ID: "backup", Name: "Backup", Type: config.TypeHeartbeat, Period: config.Duration(24 * time.Hour), Grace: config.Duration(time.Hour), SecretSum: sha256.Sum256([]byte(pingSecret))},
		{ID: "web", Name: "Website", Type: config.TypeHTTP},
	}
	p.Ping = func(_ context.Context, id string, s heartbeat.Signal) error {
		if p.fail != nil {
			return p.fail
		}
		p.took = append(p.took, fmt.Sprintf("%s %s %d", id, s.Kind, s.Code))
		return nil
	}
	return p
}

func (p *pinged) send(method, path, body string, edit func(r *http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+pingSecret)
	if edit != nil {
		edit(r)
	}
	w := httptest.NewRecorder()
	p.Handler().ServeHTTP(w, r)
	return w
}

func TestPings(t *testing.T) {
	p := newPinged()
	basic := func(r *http.Request) { r.SetBasicAuth("", pingSecret) }
	for _, test := range []struct {
		method, path string
		edit         func(r *http.Request)
		want         string
	}{
		{"GET", "/ping/backup", nil, "backup success 0"},
		{"POST", "/ping/backup", basic, "backup success 0"},
		{"POST", "/ping/backup/start", nil, "backup start 0"},
		{"POST", "/ping/backup/fail", nil, "backup fail 0"},
		{"GET", "/ping/backup/0", nil, "backup success 0"},
		{"GET", "/ping/backup/137", nil, "backup fail 137"},
	} {
		p.took = nil
		w := p.send(test.method, test.path, "", test.edit)
		if w.Code != 200 || w.Body.String() != "ok\n" || len(p.took) != 1 || p.took[0] != test.want {
			t.Errorf("%s %s: %d, took %q, want %q", test.method, test.path, w.Code, p.took, test.want)
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s: a cache may answer the next one", test.method, test.path)
		}
	}
	p.took = nil
	for _, path := range []string{"/ping/backup/256", "/ping/backup/-1", "/ping/backup/done"} {
		if w := p.send("GET", path, "", nil); w.Code != 400 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if w := p.send("HEAD", "/ping/backup", "", nil); w.Code != 405 {
		t.Errorf("HEAD: %d", w.Code)
	}
	if len(p.took) > 0 {
		t.Errorf("took %q", p.took)
	}
}

// Whoever has no secret learns nothing: not even which heartbeats there are.
func TestRefusedPingsAreAllTheSame(t *testing.T) {
	p := newPinged()
	with := func(value string) func(r *http.Request) {
		return func(r *http.Request) { r.Header.Set("Authorization", value) }
	}
	var first string
	for name, test := range map[string]struct {
		path string
		edit func(r *http.Request)
	}{
		"unknown target":        {"/ping/nope", nil},
		"not a heartbeat":       {"/ping/web", nil},
		"wrong secret":          {"/ping/backup", with("Bearer wrong")},
		"no secret":             {"/ping/backup", with("")},
		"unknown, no secret":    {"/ping/nope", with("")},
		"the sum of the secret": {"/ping/backup", with(fmt.Sprintf("Bearer %x", sha256.Sum256([]byte(pingSecret))))},
		"the secret in the URL": {"/ping/backup?token=" + pingSecret, with("")},
		"wrong, a bad signal":   {"/ping/backup/nonsense", with("Bearer wrong")},
		"unknown, a bad signal": {"/ping/nope/nonsense", nil},
	} {
		w := p.send("GET", test.path, "", test.edit)
		got := fmt.Sprint(w.Code, w.Header(), w.Body)
		if first == "" {
			first = got
		}
		if w.Code != 404 || got != first {
			t.Errorf("%s: %s, another one got %s", name, got, first)
		}
	}
	if len(p.took) > 0 {
		t.Errorf("took %q", p.took)
	}
	if lines := strings.Count(p.log.String(), "\n"); lines != 1 {
		t.Errorf("%d lines in the log for a minute of guessing:\n%s", lines, &p.log)
	}
	if strings.Contains(p.log.String(), pingSecret) {
		t.Error("the log has a secret that was in the URL")
	}
	p.clk.Advance(2 * time.Minute)
	p.send("GET", "/ping/nope", "", nil)
	if !strings.Contains(p.log.String(), "count=9") {
		t.Errorf("the log doesn't say how many there were:\n%s", &p.log)
	}
}

func TestTooManyPings(t *testing.T) {
	p := newPinged()
	for i := range pingBurst {
		if w := p.send("GET", "/ping/backup", "", nil); w.Code != 200 {
			t.Fatalf("ping %d: %d", i, w.Code)
		}
	}
	w := p.send("GET", "/ping/backup", "", nil)
	if w.Code != 429 || w.Header().Get("Retry-After") != "4" {
		t.Errorf("one too many: %d, Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
	p.clk.Advance(pingEvery)
	if w := p.send("GET", "/ping/backup", "", nil); w.Code != 200 {
		t.Errorf("after a while: %d", w.Code)
	}
}

func TestAPingThatIsNotRecorded(t *testing.T) {
	p := newPinged()
	p.fail = errors.New("the disk is full at /secret/place")
	w := p.send("GET", "/ping/backup", "", nil)
	if w.Code != 503 || w.Header().Get("Retry-After") != "" || strings.Contains(w.Body.String(), "disk") {
		t.Errorf("%d %v %s", w.Code, w.Header(), w.Body)
	}
}

func TestTheMessageGoesToTheLogOnly(t *testing.T) {
	for name, test := range map[string]struct{ body, want string }{
		"short":        {"no space left on /dev/sda1\n", `message="no space left on /dev/sda1"`},
		"the call":     {"curl -H 'Bearer " + pingSecret + "' failed", `message="curl -H 'Bearer [secret]' failed"`},
		"many lines":   {"one\ntwo\x1b[31m", `message="one two [31m"`},
		"long":         {strings.Repeat("a", 5000), "message=" + strings.Repeat("a", pingMessage-1) + "…"},
		"not text":     {"\xff\xfe!", "message=?!"},
		"huge":         {strings.Repeat("b", 1<<20), "message=bbb"},
		"cut in it":    {strings.Repeat(" ", pingBody-10) + pingSecret, "msg=ping"},
		"its end":      {pingSecret[7:] + " was wrong", `message="[secret] was wrong"`},
		"its start":    {"with " + pingSecret[:9], `message="with [secret]"`},
		"base64":       {"> Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(":"+pingSecret)), "[secret]"},
		"a user":       {"Basic " + base64.StdEncoding.EncodeToString([]byte("me:"+pingSecret)) + " x", "[secret]"},
		"base64, cut":  {"Basic " + base64.StdEncoding.EncodeToString([]byte("job:" + pingSecret))[:20], "[secret]"},
		"nothing":      {"", "exit_code=0\n"},
		"a fake field": {"x target=other", `message="x target=other"`},
	} {
		p := newPinged()
		if w := p.send("POST", "/ping/backup/fail", test.body, nil); w.Code != 200 {
			t.Errorf("%s: %d", name, w.Code)
		}
		log := p.log.String()
		if !strings.Contains(log, test.want) {
			t.Errorf("%s: %.300s, want %.100s", name, log, test.want)
		}
		found := strings.Contains(log, pingSecret[:8]) || strings.Contains(log, pingSecret[len(pingSecret)-8:])
		for i := range 3 {
			encoded := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", i) + pingSecret))
			found = found || strings.Contains(log, encoded[4:12]) || strings.Contains(log, encoded[16:24])
		}
		if found {
			t.Errorf("%s: the log has the secret: %.300s", name, log)
		}
	}
}

// A body that stops in the middle of the secret, and one that nobody may send, on a real connection.
func TestABodyThatStalls(t *testing.T) {
	defer func(usual time.Duration) { bodyWait = usual }(bodyWait)
	bodyWait = 200 * time.Millisecond
	p := newPinged()
	server := httptest.NewServer(p.Handler())
	defer server.Close()
	send := func(path, authorization, body string) (string, time.Duration) {
		conn, err := net.Dial("tcp", server.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		start := time.Now()
		_ = conn.SetDeadline(start.Add(10 * time.Second))
		fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: 1000\r\n\r\n%s", path, authorization, body)
		answer, _ := io.ReadAll(conn) // until the server closes it
		return string(answer), time.Since(start)
	}
	answer, took := send("/ping/backup", pingSecret, "token "+pingSecret[:12])
	if !strings.HasPrefix(answer, "HTTP/1.1 200") || took > 5*time.Second {
		t.Errorf("a ping with a body that stalls: %.40q after %s", answer, took)
	}
	if strings.Contains(p.log.String(), pingSecret[:8]) || !strings.Contains(p.log.String(), "[secret]") {
		t.Errorf("the log: %s", &p.log)
	}
	for _, path := range []string{"/ping/backup", "/nothing"} {
		if answer, took := send(path, "wrong", "x"); took > 5*time.Second {
			t.Errorf("%s: a stranger held the connection for %s: %.40q", path, took, answer)
		}
	}
}

func TestAHeartbeatOnThePage(t *testing.T) {
	p := newPinged()
	p.Targets = p.Targets[:1]
	p.Store.Record(check.Result{TargetID: "backup", At: now, Status: check.Pending, Message: "no ping yet", Heartbeat: true})
	h := p.Handler()
	page := get(t, h, "/").Body.String()
	for _, want := range []string{"Waiting for the first ping", "Waiting for the first checks", "Expected every 1d, up to 1h late"} {
		if !strings.Contains(page, want) {
			t.Errorf("before the first ping, the page lacks %q", want)
		}
	}
	if strings.Contains(page, "Last ping") || strings.Contains(page, "0.1 ms") {
		t.Error("the page tells about a ping or a response time that wasn't")
	}
	if badge := get(t, h, "/badge/backup.json").Body.String(); !strings.Contains(badge, "waiting for the first ping") || !strings.Contains(badge, "lightgrey") {
		t.Errorf("badge %s", badge)
	}

	p.Store.Signal("backup", heartbeat.Signal{Kind: heartbeat.Start, At: now.Add(-10 * time.Minute)})
	p.Store.Signal("backup", heartbeat.Signal{Kind: heartbeat.Success, At: now.Add(-5*time.Minute - 18*time.Second)})
	for i := range 3 {
		p.Store.Record(check.Result{TargetID: "backup", At: now.Add(time.Duration(i) * time.Second), Status: check.Up, Message: "the last run went well", Heartbeat: true})
	}
	page = get(t, h, "/").Body.String()
	for _, want := range []string{"Operational", "the last run went well", "Last ping", "ran 4m 42s", "All systems operational"} {
		if !strings.Contains(page, want) {
			t.Errorf("after a ping, the page lacks %q", want)
		}
	}
	if strings.Contains(page, "Response time") {
		t.Error("a heartbeat has no response times to draw")
	}
	var status struct {
		Targets []struct{ Heartbeat map[string]any }
	}
	if err := json.Unmarshal(get(t, h, "/api/status").Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"period_s": 86400.0, "grace_s": 3600.0, "last_ping": "2026-11-21T11:54:42Z", "run_s": 282.0, "deadline": "2026-11-22T12:54:42Z"}
	if got := status.Targets[0].Heartbeat; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the JSON has %v, want %v", got, want)
	}
}

func TestAScheduleOnThePage(t *testing.T) {
	p := newPinged()
	p.Targets = p.Targets[:1]
	cron, err := config.ParseSchedule("30 2 * * 1-5", "Europe/Prague")
	if err != nil {
		t.Fatal(err)
	}
	p.Targets[0].Period, p.Targets[0].Cron = 0, cron
	p.Store.Signal("backup", heartbeat.Signal{Kind: heartbeat.Success, At: now}) // a Saturday
	p.Store.Record(check.Result{TargetID: "backup", At: now, Status: check.Up, Message: "the last run went well", Heartbeat: true})
	h := p.Handler()
	if page := get(t, h, "/").Body.String(); !strings.Contains(page, "Expected at 30 2 * * 1-5 (cron, Europe/Prague), up to 1h late") {
		t.Error("the page doesn't say when the job should call")
	}
	var status struct {
		Targets []struct{ Heartbeat map[string]any }
	}
	if err := json.Unmarshal(get(t, h, "/api/status").Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"schedule": "30 2 * * 1-5", "time_zone": "Europe/Prague", "grace_s": 3600.0, "last_ping": "2026-11-21T12:00:00Z", "deadline": "2026-11-23T02:30:00Z"}
	if got := status.Targets[0].Heartbeat; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the JSON has %v, want %v", got, want)
	}
}

func TestLength(t *testing.T) {
	for d, want := range map[time.Duration]string{
		24 * time.Hour: "1d", 90 * time.Minute: "1h 30m", 90 * time.Second: "1m 30s", 5 * time.Millisecond: "less than a second", 26*time.Hour + time.Second: "1d 2h 1s",
	} {
		if got := Length(d); got != want {
			t.Errorf("%s: %q, want %q", d, got, want)
		}
	}
}
