package cluster

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/raft"
)

func newReceiver(take func(from string, body []byte) error) *receiver {
	return &receiver{self: "b", secret: "secret", session: "now", nodes: map[string]bool{"a": true, "b": true, "c": true}, last: map[string]uint64{}, take: take}
}

func TestOnlySignedMessagesForThisNodeAreTaken(t *testing.T) {
	var got []string
	handler := newReceiver(func(from string, body []byte) error {
		got = append(got, from+" "+string(body))
		return nil
	})
	const body = `{"x":1}`
	// try sends a good message with some headers changed, signed with secret after the change if there is one.
	try := func(method, path, body, secret string, change map[string]string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		for k, v := range map[string]string{headerFrom: "a", headerTo: "b", headerSession: "now", headerSender: "s small", headerNumber: "7", headerSum: digest([]byte(`{"x":1}`))} {
			req.Header.Set(k, v)
		}
		sign := func(secret string) { req.Header.Set(headerSign, signature(secret, req.Header, int64(len(`{"x":1}`)))) }
		sign("secret")
		for k, v := range change {
			req.Header.Set(k, v)
		}
		if secret != "" {
			sign(secret)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w.Code
	}
	for name, c := range map[string]struct {
		method, path, body, secret string
		change                     map[string]string
		want                       int
	}{
		"no signature":          {"POST", messagePath, body, "", map[string]string{headerSign: ""}, 403},
		"another secret":        {"POST", messagePath, body, "other", nil, 403},
		"another body":          {"POST", messagePath, `{"x":2}`, "", nil, 403},
		"a longer body":         {"POST", messagePath, body + " ", "", nil, 403},
		"passed on from c":      {"POST", messagePath, body, "", map[string]string{headerFrom: "c"}, 403},
		"another number":        {"POST", messagePath, body, "", map[string]string{headerNumber: "8"}, 403},
		"meant for c":           {"POST", messagePath, body, "secret", map[string]string{headerTo: "c"}, 403},
		"turned around":         {"POST", messagePath, body, "secret", map[string]string{headerFrom: "b", headerTo: "a"}, 403},
		"a node nobody knows":   {"POST", messagePath, body, "secret", map[string]string{headerFrom: "x"}, 403},
		"from before a restart": {"POST", messagePath, body, "secret", map[string]string{headerSession: "then"}, 409},
		"not a POST":            {"GET", messagePath, "", "", nil, 405},
		"another page":          {"POST", "/", body, "", nil, 404},
	} {
		if name == "another body" || name == "a longer body" {
			continue // below: they use up the number
		}
		if code := try(c.method, c.path, c.body, c.secret, c.change); code != c.want {
			t.Errorf("%s: %d, want %d", name, code, c.want)
		}
	}
	if len(got) != 0 {
		t.Fatalf("taken: %q", got)
	}
	if code := try("POST", messagePath, body, "", nil); code != 204 || len(got) != 1 || got[0] != "a "+body {
		t.Errorf("the good one: %d, %q", code, got)
	}
	if code := try("POST", messagePath, body, "", nil); code != 403 {
		t.Errorf("the same again: %d", code)
	}
	if code := try("POST", messagePath, body, "secret", map[string]string{headerNumber: "6"}); code != 403 {
		t.Errorf("an older one: %d", code)
	}
	if code := try("POST", messagePath, `{"x":2}`, "secret", map[string]string{headerNumber: "9"}); code != 403 {
		t.Errorf("another body: %d", code)
	}
	if code := try("POST", messagePath, body+" ", "secret", map[string]string{headerNumber: "10"}); code != 403 {
		t.Errorf("a longer body: %d", code)
	}
	if len(got) != 1 {
		t.Errorf("taken: %q", got)
	}
}

func seenAt(id string, seq uint64) envelope {
	return envelope{Seen: []observation{{Result: check.Result{TargetID: id}, Boot: "x", Seq: seq, at: time.Now()}}}
}

func TestAPeerSendsWhatGatheredAndOnlyTheNewestOfAKind(t *testing.T) {
	p := newPeer("a", "b", "http://unused", "s", "boot")
	for i := range uint64(300) {
		p.send(envelope{Raft: []*raft.Message{{Type: raft.Append, Commit: i}}})
		p.send(seenAt("web", i))
		p.send(envelope{Sent: []sent{{ID: "1"}}})
	}
	p.send(envelope{Raft: []*raft.Message{{Type: raft.Vote}}})
	p.send(seenAt("api", 1))
	e := p.take()
	if len(e.Raft) != 2 || e.Raft[0].Commit != 299 || len(e.Seen) != 2 || e.Seen[0].Seq != 299 || len(e.Sent) != 300 {
		t.Fatalf("%d messages, %d observations, %d sent", len(e.Raft), len(e.Seen), len(e.Sent))
	}
	// It didn't arrive. The checks go again, except where there is a newer one; the algorithm repeats itself.
	p.send(seenAt("web", 300))
	p.putBack(e)
	e = p.take()
	if len(e.Raft) != 0 || len(e.Seen) != 2 || e.Seen[0].Seq != 300 || len(e.Sent) != 300 {
		t.Errorf("again: %+v", e)
	}
}

func TestAPeerLearnsTheSessionAndSurvivesARestart(t *testing.T) {
	got := make(chan envelope, 100)
	rc := newReceiver(func(_ string, body []byte) error {
		var e envelope
		err := json.Unmarshal(body, &e)
		got <- e
		return err
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { rc.ServeHTTP(w, r) }))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := newPeer("a", "b", server.URL, "secret", "boot")
	go p.run(ctx, func(string, error) {})
	for i := range uint64(6) {
		if i == 3 { // b starts again
			rc = newReceiver(rc.take)
			rc.session = "later"
		}
		p.send(seenAt("web", i))
		select {
		case e := <-got:
			if e.Seen[0].Seq != i {
				t.Fatalf("got %d, want %d", e.Seen[0].Seq, i)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("message %d didn't arrive", i)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTheSignatureDoesNotFollowARedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("it was sent on") }))
	defer other.Close()
	server := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer server.Close()
	if err := newPeer("a", "b", server.URL, "s", "boot").post(context.Background(), "small", []byte("x")); err == nil {
		t.Error("a redirect counts as delivered")
	}
}
