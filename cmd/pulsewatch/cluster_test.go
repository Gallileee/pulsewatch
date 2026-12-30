package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/incident"
	"github.com/Gallileee/pulsewatch/internal/store"
)

// Three real Pulsewatch processes, killed, cut off and robbed of their disks. It takes a minute and a
// half, so it runs when asked to: PULSEWATCH_CHAOS=1 go test ./cmd/pulsewatch -run Chaos -v

type chaos struct {
	t     *testing.T
	bin   string
	start time.Time
	nodes []*process

	mu     sync.Mutex
	down   map[string]bool // what "all" or a node gets from the target
	cut    map[string]bool // nodes that can't reach the others, nor be reached
	alerts []string
}

type process struct {
	c                   *chaos
	name, web, peer     string
	dir, config, output string
	cmd                 *exec.Cmd
}

type clusterPage struct {
	Overall struct{ Status, Text string }
	Cluster struct {
		Leader   string
		Majority bool
	}
	Targets []struct {
		Status    string
		Heartbeat struct{ Last_ping time.Time }
		Locations []struct{ Node, Status string }
		Days      []struct{ Checks int }
	}
	Incidents []struct {
		ID, Target_name string
		Resolved        *time.Time
	}
}

var lastPort atomic.Int32

// freeAddress is one that nobody else gets before the process listens on it: the system gives out higher
// ports than these.
func freeAddress(t *testing.T) string {
	t.Helper()
	for range 1000 {
		address := fmt.Sprintf("127.0.0.1:%d", 20000+lastPort.Add(1))
		if l, err := net.Listen("tcp", address); err == nil {
			l.Close()
			return address
		}
	}
	t.Fatal("no free port")
	return ""
}

func newChaos(t *testing.T) *chaos {
	t.Helper()
	c := &chaos{t: t, start: time.Now(), down: map[string]bool{}, cut: map[string]bool{}, bin: filepath.Join(t.TempDir(), "pulsewatch.exe")}
	args := []string{"build", "-o", c.bin}
	if os.Getenv("PULSEWATCH_RACE") != "" {
		args = append(args, "-race")
	}
	if out, err := exec.Command("go", append(args, ".")...).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.down["all"] || c.down[r.URL.Query().Get("from")] {
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(target.Close)
	hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var a struct {
			Kind     string
			Incident struct {
				Target_name string
			}
		}
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &a)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.alerts = append(c.alerts, a.Kind+" "+a.Incident.Target_name)
		t.Logf("%5.1fs alert: %s %s", time.Since(c.start).Seconds(), a.Kind, a.Incident.Target_name)
	}))
	t.Cleanup(hook.Close)
	for _, name := range []string{"prague", "frankfurt", "helsinki"} {
		c.nodes = append(c.nodes, &process{c: c, name: name, web: freeAddress(t), peer: freeAddress(t), dir: t.TempDir()})
	}
	for _, p := range c.nodes {
		var nodes strings.Builder
		for _, other := range c.nodes {
			fmt.Fprintf(&nodes, "    - {name: %s, url: \"http://%s\"}\n", other.name, c.wire(p, other))
		}
		p.config, p.output = filepath.Join(p.dir, "pulsewatch.yaml"), filepath.Join(p.dir, "log.txt")
		text := fmt.Sprintf(`listen: %q
alerts:
  - {url: %q}
targets:
  - {name: Web, url: "%s/?from=%s", interval: 5s}
cluster:
  node: %s
  listen: %q
  secret: a-secret-for-the-test
  data_dir: %q
  nodes:
%s`, p.web, hook.URL, target.URL, p.name, p.name, p.peer, filepath.ToSlash(p.data()), nodes.String())
		if err := os.WriteFile(p.config, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, p := range c.nodes {
			p.kill()
			if t.Failed() {
				log, _ := os.ReadFile(p.output)
				t.Logf("--- %s\n%s", p.name, log)
			}
		}
	})
	return c
}

// wire is a connection from one node to another that can be cut.
func (c *chaos) wire(from, to *process) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(func() { l.Close() })
	go func() {
		for {
			a, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer a.Close()
				b, err := net.Dial("tcp", to.peer)
				if err != nil {
					return
				}
				defer b.Close()
				pass := func(dst, src net.Conn) {
					buf := make([]byte, 32<<10)
					for {
						n, err := src.Read(buf)
						c.mu.Lock()
						cut := c.cut[from.name] != c.cut[to.name]
						c.mu.Unlock()
						if err != nil || cut {
							a.Close()
							b.Close()
							return
						}
						if _, err := dst.Write(buf[:n]); err != nil {
							return
						}
					}
				}
				go pass(b, a)
				pass(a, b)
			}()
		}
	}()
	return l.Addr().String()
}

func (p *process) data() string { return filepath.Join(p.dir, "data") }

func (p *process) run() {
	p.c.t.Helper()
	log, err := os.OpenFile(p.output, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		p.c.t.Fatal(err)
	}
	defer log.Close()
	p.cmd = exec.Command(p.c.bin, "-config", p.config)
	p.cmd.Stdout, p.cmd.Stderr = log, log
	canBeStopped(p.cmd)
	if err := p.cmd.Start(); err != nil {
		p.c.t.Fatal(err)
	}
}

// kill is kill -9: no goodbye.
func (p *process) kill() {
	if p.cmd != nil {
		_ = p.cmd.Process.Kill()
		_ = p.cmd.Wait()
		p.cmd = nil
	}
}

// stop asks it to end, as an update does, and waits until it has.
func (p *process) stop() {
	p.c.t.Helper()
	if err := terminate(p.cmd); err != nil {
		p.c.t.Fatal(err)
	}
	if err := p.cmd.Wait(); err != nil {
		p.c.t.Errorf("%s ended with %v", p.name, err)
	}
	p.cmd = nil
}

func (p *process) page() (page clusterPage) {
	res, err := http.Get("http://" + p.web + "/api/status")
	if err != nil {
		return page
	}
	defer res.Body.Close()
	_ = json.NewDecoder(res.Body).Decode(&page)
	return page
}

func (p *process) sees(status string, locations int) bool {
	page := p.page()
	return len(page.Targets) > 0 && page.Targets[0].Status == status && len(page.Targets[0].Locations) == locations
}

func (c *chaos) set(where map[string]bool, name string, on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	where[name] = on
}

func (c *chaos) count(alert string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, a := range c.alerts {
		if a == alert {
			n++
		}
	}
	return n
}

func (c *chaos) wait(limit time.Duration, what string, ok func() bool) {
	c.t.Helper()
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if ok() {
			c.t.Logf("%5.1fs %s", time.Since(c.start).Seconds(), what)
			return
		}
	}
	c.t.Fatalf("not within %s: %s", limit, what)
}

func (c *chaos) others(not *process) []*process {
	var out []*process
	for _, p := range c.nodes {
		if p != not {
			out = append(out, p)
		}
	}
	return out
}

func startChaos(t *testing.T, prepare ...func(*chaos)) *chaos {
	if os.Getenv("PULSEWATCH_CHAOS") == "" {
		t.Skip("set PULSEWATCH_CHAOS=1 to run it")
	}
	t.Parallel()
	c := newChaos(t)
	for _, p := range prepare {
		p(c)
	}
	for _, p := range c.nodes {
		p.run()
	}
	c.wait(30*time.Second, "all three pages show the target from three places", func() bool {
		is := "up"
		if c.down["all"] {
			is = "down"
		}
		return c.nodes[0].sees(is, 3) && c.nodes[1].sees(is, 3) && c.nodes[2].sees(is, 3)
	})
	return c
}

// call is a cron job's: it tries the nodes one after another, as "curl ... || curl ..." does.
func (c *chaos) call() bool {
	client := http.Client{Timeout: 10 * time.Second}
	for _, p := range c.nodes {
		r, err := http.NewRequest(http.MethodPost, "http://"+p.web+"/ping/job/0", strings.NewReader("all done"))
		if err != nil {
			c.t.Error(err)
			return false
		}
		r.SetBasicAuth("", "a-secret-for-the-job")
		if res, err := client.Do(r); err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return true
			}
		}
	}
	return false
}

// withJob gives every node a heartbeat.
func withJob(c *chaos) {
	for _, p := range c.nodes {
		text, err := os.ReadFile(p.config)
		if err != nil {
			c.t.Fatal(err)
		}
		job := "  - {name: Job, type: heartbeat, period: 30s, grace: 5s, secret: a-secret-for-the-job}\ncluster:\n"
		if err := os.WriteFile(p.config, []byte(strings.Replace(string(text), "cluster:\n", job, 1)), 0o600); err != nil {
			c.t.Fatal(err)
		}
	}
}

// Every node is restarted, one after another and the leader each time, as for a new version. Nobody should
// notice: not a job that calls all the time, nor whoever waits for the alert about an outage.
func TestChaosARollingUpdateGoesUnnoticed(t *testing.T) {
	c := startChaos(t, withJob)
	c.set(c.down, "all", true)
	c.wait(30*time.Second, "one alert about the outage", func() bool { return c.count("down Web") == 1 })

	stop, slowest := make(chan struct{}), make(chan time.Duration)
	go func() {
		longest := time.Duration(0)
		for {
			began := time.Now()
			if !c.call() {
				t.Error("no node took the job's call")
			}
			longest = max(longest, time.Since(began))
			select {
			case <-stop:
				slowest <- longest
				return
			case <-time.After(500 * time.Millisecond): // a node takes ten at once, and then one in 3 seconds
			}
		}
	}()
	for range 3 {
		var leader *process
		c.wait(10*time.Second, "all agree on a leader", func() bool {
			name := c.nodes[0].page().Cluster.Leader
			for _, p := range c.nodes {
				if p.name == name {
					leader = p
				}
			}
			return name != "" && c.nodes[1].page().Cluster.Leader == name && c.nodes[2].page().Cluster.Leader == name
		})
		began := time.Now()
		leader.stop()
		t.Logf("%s stopped in %s", leader.name, time.Since(began))
		c.wait(time.Second, "the others follow a new leader", func() bool { // an election would begin after two seconds
			left := c.others(leader)
			a, b := left[0].page().Cluster.Leader, left[1].page().Cluster.Leader
			return a != "" && a != leader.name && a == b
		})
		leader.run()
		c.wait(20*time.Second, leader.name+" is back", func() bool { return leader.page().Cluster.Majority && leader.sees("down", 3) })
	}
	close(stop)
	if longest := <-slowest; longest > 1500*time.Millisecond {
		t.Errorf("a call of the job took %s", longest)
	} else {
		t.Logf("the job's slowest call took %s", longest)
	}
	c.set(c.down, "all", false)
	c.wait(30*time.Second, "one alert that it is over", func() bool { return c.count("recovered Web") == 1 })
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.alerts) != 2 {
		t.Errorf("alerts: %q", c.alerts)
	}
}

// It also has a job that calls every few seconds, whatever happens to the nodes, until it stops at the end.
func TestChaosTheLeaderIsKilledAndLosesItsDisk(t *testing.T) {
	c := startChaos(t, withJob)
	stop, stopped := make(chan struct{}), make(chan int)
	go func() {
		lost := 0
		for {
			if !c.call() {
				lost++
			}
			select {
			case <-stop:
				stopped <- lost
				return
			case <-time.After(5 * time.Second):
			}
		}
	}()
	c.set(c.down, "all", true)
	c.wait(30*time.Second, "one alert about the outage", func() bool { return c.count("down Web") == 1 })
	time.Sleep(time.Second)
	name := c.nodes[0].page().Cluster.Leader
	var dead *process
	for _, p := range c.nodes {
		if p.name == name {
			dead = p
		}
	}
	dead.kill()
	left := c.others(dead)
	c.wait(15*time.Second, "the leader "+name+" was killed, the others have a new one and still see the outage", func() bool {
		a, b := left[0].page(), left[1].page()
		return a.Cluster.Leader != "" && a.Cluster.Leader != name && a.Cluster.Leader == b.Cluster.Leader && left[0].sees("down", 2) && left[1].sees("down", 2)
	})
	c.set(c.down, "all", false)
	c.wait(30*time.Second, "they tell about the recovery", func() bool { return c.count("recovered Web") == 1 })
	c.wait(90*time.Second, "they tell that "+name+" is silent", func() bool { return c.count("down Pulsewatch in "+name) == 1 })

	if err := os.RemoveAll(dead.data()); err != nil {
		t.Fatal(err)
	}
	dead.run()
	c.wait(30*time.Second, name+" is back with an empty disk, and has the history", func() bool {
		page := dead.page()
		for _, inc := range page.Incidents {
			if inc.Target_name == "Web" && inc.Resolved != nil {
				return page.Cluster.Majority
			}
		}
		return false
	})
	c.wait(20*time.Second, "all three check again", func() bool { return left[0].sees("up", 3) })
	if c.count("down Web") != 1 || c.count("recovered Web") != 1 || c.count("down Job") != 0 {
		t.Errorf("alerts: %q", c.alerts)
	}

	close(stop)
	if lost := <-stopped; lost > 0 {
		t.Errorf("%d calls of the job weren't taken by any node", lost)
	}
	c.wait(10*time.Second, "every node knows the job's last call", func() bool {
		last := c.nodes[0].page().Targets[1].Heartbeat.Last_ping
		return !last.IsZero() && last.Equal(c.nodes[1].page().Targets[1].Heartbeat.Last_ping) && last.Equal(c.nodes[2].page().Targets[1].Heartbeat.Last_ping)
	})
	c.wait(60*time.Second, "the job stopped, and one alert says so", func() bool { return c.count("down Job") == 1 })
	if !c.call() {
		t.Error("the call of a job that is back wasn't taken")
	}
	c.wait(10*time.Second, "it is back", func() bool { return c.count("recovered Job") == 1 })
}

func TestChaosANodeIsCutOffAndThenTheMajorityIsGone(t *testing.T) {
	c := startChaos(t)
	alone := c.nodes[0]
	others := c.others(alone)
	c.set(c.cut, alone.name, true)
	c.set(c.down, alone.name, true) // its own network is broken
	c.wait(40*time.Second, alone.name+" is cut off and says so", func() bool {
		page := alone.page()
		return !page.Cluster.Majority && page.Overall.Status == "unknown"
	})
	res, err := http.Get("http://" + alone.web + "/healthz")
	if err != nil || res.StatusCode != 503 {
		t.Errorf("healthz of a node that is cut off: %v %v", res, err)
	}
	c.wait(15*time.Second, "the others go on without it", func() bool { return others[0].sees("up", 2) && others[1].sees("up", 2) })
	c.set(c.cut, alone.name, false)
	c.set(c.down, alone.name, false)
	c.wait(30*time.Second, alone.name+" is back", func() bool { return alone.page().Cluster.Majority && alone.sees("up", 3) })

	for _, p := range others {
		p.kill()
	}
	c.set(c.down, "all", true)
	c.wait(40*time.Second, "one of three is left: its page says that it isn't up to date", func() bool { return alone.page().Overall.Text == "Not up to date" })
	time.Sleep(12 * time.Second) // two more failed checks
	if n := c.count("down Web"); n != 0 {
		t.Errorf("one node alone raised the alarm: %q", c.alerts)
	}
	others[0].run()
	c.wait(40*time.Second, "two are a majority again, and now they tell", func() bool { return c.count("down Web") == 1 })
}

// A single Pulsewatch with 90 days of history becomes a cluster in the middle of an outage.
func TestChaosASinglePulsewatchBecomesACluster(t *testing.T) {
	c := startChaos(t, func(c *chaos) {
		c.down["all"] = true
		st, now := store.New(), time.Now()
		for at := now.Add(-90 * 24 * time.Hour); at.Before(now.Add(-time.Hour)); at = at.Add(10 * time.Minute) {
			st.Record(check.Result{TargetID: "web", At: at, Status: check.Up, Latency: 30 * time.Millisecond, Message: "HTTP 200"})
		}
		inc := incident.Incident{ID: "web-1", TargetID: "web", TargetName: "Web", Started: now.Add(-time.Hour), Cause: "HTTP 500", LastMessage: "HTTP 500", Checks: 60}
		st.SaveIncident(inc)
		st.SetTracker("web", incident.State{Failures: 60, FirstFailure: &check.Result{TargetID: "web", At: inc.Started, Status: check.Down, Message: "HTTP 500"}, Current: &inc})
		for i, p := range c.nodes {
			file := filepath.Join(p.dir, "history.json")
			if i == 1 { // the others have the same line in the config, but no file
				if err := st.Save(file); err != nil {
					t.Fatal(err)
				}
			}
			text, err := os.ReadFile(p.config)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p.config, []byte(fmt.Sprintf("data_file: %q\n%s", filepath.ToSlash(file), text)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	})
	old := func(p *process) bool {
		page := p.page()
		if len(page.Incidents) != 1 || page.Incidents[0].ID != "web-1" || len(page.Targets) != 1 {
			return false
		}
		days := 0
		for _, d := range page.Targets[0].Days {
			if d.Checks > 0 {
				days++
			}
		}
		return days >= 89
	}
	c.wait(30*time.Second, "every page has the 90 days and the outage from before", func() bool {
		return old(c.nodes[0]) && old(c.nodes[1]) && old(c.nodes[2]) && c.nodes[2].sees("down", 3)
	})
	c.set(c.down, "all", false)
	c.wait(30*time.Second, "one alert says that it is over", func() bool { return c.count("recovered Web") == 1 })
	for _, p := range c.nodes {
		p.kill()
	}
	for _, p := range c.nodes {
		p.run()
	}
	c.wait(30*time.Second, "after a restart of all it is still so", func() bool { return old(c.nodes[0]) && c.nodes[0].sees("up", 3) })
	if n := c.count("down Web"); n != 0 {
		t.Errorf("a new alert about the old outage: %q", c.alerts)
	}
}
