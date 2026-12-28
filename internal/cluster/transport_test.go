package cluster

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestOnlySignedMessagesForThisNodeAreTaken(t *testing.T) {
	var got []string
	handler := receive("b", "secret", map[string]bool{"a": true, "b": true, "c": true}, func(from string, body []byte) error {
		got = append(got, from+" "+string(body))
		return nil
	})
	const body = `{"x":1}`
	sum := digest([]byte(body))
	good := map[string]string{headerFrom: "a", headerTo: "b", headerSum: sum, headerSign: sign("secret", "a", "b", int64(len(body)), sum)}
	try := func(method, path, body string, change map[string]string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		for k, v := range good {
			req.Header.Set(k, v)
		}
		for k, v := range change {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w.Code
	}
	for name, c := range map[string]struct {
		method, path, body string
		change             map[string]string
		want               int
	}{
		"no signature":        {"POST", messagePath, body, map[string]string{headerSign: ""}, 403},
		"another secret":      {"POST", messagePath, body, map[string]string{headerSign: sign("other", "a", "b", int64(len(body)), sum)}, 403},
		"another body":        {"POST", messagePath, `{"x":2}`, nil, 403},
		"a longer body":       {"POST", messagePath, body + " ", nil, 403},
		"passed on from c":    {"POST", messagePath, body, map[string]string{headerFrom: "c"}, 403},
		"meant for c":         {"POST", messagePath, body, map[string]string{headerTo: "c", headerSign: sign("secret", "a", "c", int64(len(body)), sum)}, 403},
		"turned around":       {"POST", messagePath, body, map[string]string{headerFrom: "b", headerTo: "a", headerSign: sign("secret", "b", "a", int64(len(body)), sum)}, 403},
		"a node nobody knows": {"POST", messagePath, body, map[string]string{headerFrom: "x", headerSign: sign("secret", "x", "b", int64(len(body)), sum)}, 403},
		"not a POST":          {"GET", messagePath, "", nil, 405},
		"another page":        {"POST", "/", body, nil, 404},
	} {
		if code := try(c.method, c.path, c.body, c.change); code != c.want {
			t.Errorf("%s: %d, want %d", name, code, c.want)
		}
	}
	if len(got) != 0 {
		t.Fatalf("taken: %q", got)
	}
	if code := try("POST", messagePath, body, nil); code != 204 || len(got) != 1 || got[0] != "a "+body {
		t.Errorf("the good one: %d, %q", code, got)
	}
}

func TestAPeerThatDoesNotAnswerHoldsNothingUp(t *testing.T) {
	got := make(chan string, 10)
	server := httptest.NewServer(receive("b", "s", map[string]bool{"a": true, "b": true}, func(_ string, body []byte) error {
		got <- string(body)
		return nil
	}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	changes := make(chan error, 10)
	p := newPeer("a", "b", server.URL, "s")
	go p.run(ctx, func(_ string, err error) { changes <- err })
	p.send([]byte("1"))
	if m := <-got; m != "1" {
		t.Fatal(m)
	}
	if err := <-changes; err != nil {
		t.Fatal(err)
	}
	server.Close()
	start := time.Now()
	for range 500 {
		p.send([]byte("lost"))
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("sending took %s", took)
	}
	if err := <-changes; err == nil {
		t.Error("nobody was told that it is gone")
	}
}

func TestTheSignatureDoesNotFollowARedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("it was sent on") }))
	defer other.Close()
	server := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer server.Close()
	if err := newPeer("a", "b", server.URL, "s").post(context.Background(), []byte("x")); err == nil {
		t.Error("a redirect counts as delivered")
	}
}
