package web

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/heartbeat"
)

// The jobs' side of a heartbeat:
//
//	GET or POST /ping/{target}            a run ended well
//	            /ping/{target}/start      a run begins
//	            /ping/{target}/fail       a run ended badly
//	            /ping/{target}/{number}   a run ended with this exit code; 0 is well
//
// The secret comes in a header, as a bearer token or as the password of Basic authentication (which is
// what https://:secret@host/ becomes): so it isn't in anybody's access log, and a link to the address in a
// chat, which previews open, does nothing.

const (
	pingWait    = 8 * time.Second // for a cluster to remember a ping
	pingBody    = 10 << 10        // how much of a message is read
	pingMessage = 500             // how many characters of it go to the log
	// A target may send pingBurst pings at once, and then one per pingEvery.
	pingBurst = 10
	pingEvery = 3 * time.Second
	// refusedEvery is how often the log tells about refused pings: anybody can send them.
	refusedEvery = time.Minute
)

// pings is what the handler remembers.
type pings struct {
	mu      sync.Mutex
	buckets map[string]bucket
	refused int
	told    time.Time
}

type bucket struct {
	left float64
	at   time.Time
}

func (s *Server) ping(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	// The same for HEAD, which only looks, whatever the target is.
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "GET or POST", http.StatusMethodNotAllowed)
		return
	}
	id := r.PathValue("target")
	secret, ok := s.heartbeat(id, r)
	if !ok {
		s.refuse()
		// No 401: it would say that there is something, and make browsers ask for a password.
		http.Error(w, "no such heartbeat, or a wrong secret", http.StatusNotFound)
		return
	}
	signal, ok := signalOf(r.PathValue("signal"))
	if !ok {
		http.Error(w, "the address ends in the target, /start, /fail or an exit code from 0 to 255", http.StatusBadRequest)
		return
	}
	if wait := s.pings.take(id, s.Clock.Now()); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		http.Error(w, "too many pings", http.StatusTooManyRequests)
		return
	}
	message := messageOf(w, r, secret)
	ctx, cancel := context.WithTimeout(r.Context(), pingWait)
	defer cancel()
	if err := s.Ping(ctx, id, signal); err != nil {
		if s.Log != nil {
			s.Log.Warn("ping not recorded", "target", id, "signal", signal.Kind, "error", err)
		}
		// No Retry-After: curl would come that often, and give up long before its own waits, each twice as
		// long as the last, are over.
		http.Error(w, "not recorded: try again", http.StatusServiceUnavailable)
		return
	}
	if s.Log != nil {
		line := []any{"target", id, "signal", signal.Kind}
		if signal.Kind == heartbeat.Fail {
			line = append(line, "exit_code", signal.Code)
		}
		if message != "" {
			line = append(line, "message", message)
		}
		s.Log.Info("ping", line...)
	}
	_, _ = io.WriteString(w, "ok\n")
}

// heartbeat is whether the request has the secret of the heartbeat with this ID, and the secret that it
// has. It takes as long for a target that isn't there.
func (s *Server) heartbeat(id string, r *http.Request) (string, bool) {
	_, given, ok := r.BasicAuth()
	if !ok {
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if strings.EqualFold(scheme, "Bearer") {
			given = strings.TrimSpace(token)
		}
	}
	_, targets, _ := s.shown()
	var want [sha256.Size]byte // nothing has this sum
	known := 0
	for _, t := range targets {
		if t.ID == id && t.Type == config.TypeHeartbeat {
			want, known = t.SecretSum, 1
		}
	}
	sum := sha256.Sum256([]byte(given))
	return given, subtle.ConstantTimeCompare(sum[:], want[:])&known == 1 && s.Ping != nil
}

func signalOf(name string) (heartbeat.Signal, bool) {
	switch name {
	case "":
		return heartbeat.Signal{Kind: heartbeat.Success}, true
	case heartbeat.Start, heartbeat.Fail:
		return heartbeat.Signal{Kind: name}, true
	}
	code, err := strconv.ParseUint(name, 10, 8)
	switch {
	case err != nil:
		return heartbeat.Signal{}, false
	case code == 0:
		return heartbeat.Signal{Kind: heartbeat.Success}, true
	}
	return heartbeat.Signal{Kind: heartbeat.Fail, Code: int(code)}, true
}

// messageOf is the start of the request's body, for the log. It is only an extra: a body that is too long, or
// doesn't come, doesn't take the ping away. A job may send its whole output, with the call in it, so the
// secret is taken out.
func messageOf(w http.ResponseWriter, r *http.Request, secret string) string {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(bodyWait))
	body, err := io.ReadAll(io.LimitReader(r.Body, pingBody))
	if err == nil {
		_ = rc.SetReadDeadline(time.Time{}) // else it would end the request while a cluster takes the ping
	}
	text := withoutSecret(string(body), secret)
	text = strings.TrimSpace(strings.Map(func(c rune) rune {
		if unicode.IsControl(c) {
			return ' '
		}
		return c
	}, strings.ToValidUTF8(text, "?")))
	return clip(text, pingMessage)
}

// withoutSecret masks the secret, as it is and in base64, as curl -v shows a Basic header. The text may begin or
// end in the middle of it: the job may send only the last lines, and the body may be cut off.
func withoutSecret(text, secret string) string {
	const mask = "[secret]"
	forms := []string{secret}
	for _, encoding := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		for before := range 3 { // where in a group of three bytes it begins, after a user name of any length
			whole := encoding.EncodeToString([]byte(strings.Repeat("x", before) + secret))
			first := (before*8 + 5) / 6 // the characters that only the secret decides
			last := (before + len(secret)) * 8 / 6
			forms = append(forms, whole[first:last])
		}
	}
	for _, form := range forms {
		text = strings.ReplaceAll(text, form, mask)
	}
	start, end := 0, 0
	for _, form := range forms {
		for n := len(form) - 1; n > start; n-- {
			if strings.HasPrefix(text, form[len(form)-n:]) {
				start = n
				break
			}
		}
		for n := len(form) - 1; n > end; n-- {
			if strings.HasSuffix(text, form[:n]) {
				end = n
				break
			}
		}
	}
	// A few letters may be there by chance, and tell nothing.
	if end >= 4 {
		text = text[:len(text)-end] + mask
	}
	if start >= 4 && start <= len(text) {
		text = mask + text[start:]
	}
	return text
}

// take uses up one ping of the target's, or says how long to wait for the next one.
func (p *pings) take(id string, now time.Time) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.buckets == nil {
		p.buckets = map[string]bucket{}
	}
	b, ok := p.buckets[id]
	if !ok {
		b = bucket{pingBurst, now}
	}
	b.left = min(pingBurst, b.left+max(0, now.Sub(b.at).Seconds()/pingEvery.Seconds()))
	b.at = now
	wait := time.Duration(0)
	if b.left >= 1 {
		b.left--
	} else {
		wait = time.Duration((1 - b.left) * float64(pingEvery))
	}
	p.buckets[id] = b
	return wait
}

// refuse counts a refused ping, and tells the log now and then. Not what was asked for: a secret in the wrong
// place may be in it.
func (s *Server) refuse() {
	p := &s.pings
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refused++
	now := s.Clock.Now()
	if s.Log == nil || (now.Sub(p.told) < refusedEvery && !now.Before(p.told)) {
		return
	}
	s.Log.Warn("pings refused: no such heartbeat, or a wrong secret", "count", p.refused)
	p.refused, p.told = 0, now
}
