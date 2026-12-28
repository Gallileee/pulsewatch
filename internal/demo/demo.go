// Package demo runs a small local web service that misbehaves on purpose, so the status page
// has something to show without watching anything real: one endpoint is always fine, one is
// slow, one fails now and then, one has an outage every few minutes, and one answers JSON.
package demo

import (
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
)

// OutageCycle: the outage endpoint is up for one half of each cycle and down for the other.
var OutageCycle = 6 * time.Minute

// Handler serves the demo endpoints; now tells the time (for the outage endpoint).
func Handler(now func() time.Time) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(time.Duration(800+rand.IntN(700)) * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte("ok, eventually\n"))
	})
	mux.HandleFunc("GET /flaky", func(w http.ResponseWriter, _ *http.Request) {
		if rand.IntN(4) == 0 {
			http.Error(w, "flaky: failed this time", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /outage", func(w http.ResponseWriter, _ *http.Request) {
		if Down(now()) {
			http.Error(w, "planned demo outage", http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fmt.Sprintf(`{"status": "ok", "checks": {"database": {"ok": true}}, "last_backup": %q}`+"\n",
			now().Add(-3*time.Hour).UTC().Format(time.RFC3339))))
	})
	return mux
}

// Down reports whether the outage endpoint is down at t: the second half of each cycle.
func Down(t time.Time) bool {
	return t.UnixNano()%int64(OutageCycle) >= int64(OutageCycle/2)
}

// History is a made-up week of good checks up to now, one every 15 minutes, so the page has
// more to show than the minutes since the start. slow is the ID of the target on /slow; the
// others answer in about a millisecond, as they do when the demo runs.
func History(ids []string, slow string, now time.Time) []check.Result {
	const every = 15 * time.Minute
	random := rand.New(rand.NewPCG(1, 1)) // the same week every time
	var out []check.Result
	for at := now.Add(-7 * 24 * time.Hour); at.Before(now); at = at.Add(every) {
		// Busier, so slower, in the afternoon (UTC).
		busy := 1 + 0.4*math.Sin(2*math.Pi*float64(at.UTC().Hour()-9)/24)
		for _, id := range ids {
			r := check.Result{TargetID: id, At: at, Status: check.Up, Message: "HTTP 200",
				Latency: time.Duration((0.6 + 0.8*random.Float64()) * busy * float64(time.Millisecond))}
			if id == slow {
				r.Latency = time.Duration((600 + 500*random.Float64()) * busy * float64(time.Millisecond))
				if r.Latency > time.Second {
					r.Status = check.Degraded
				}
			}
			out = append(out, r)
		}
	}
	return out
}

// Start serves the demo on a free local port and returns its base URL and a function that
// stops it.
func Start() (string, func(), error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	server := &http.Server{Handler: Handler(time.Now), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	return "http://" + listener.Addr().String(), func() { _ = server.Close() }, nil
}
