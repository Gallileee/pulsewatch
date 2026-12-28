package cluster

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Nodes talk over HTTP: a POST with a JSON body, signed with the shared secret. The signature covers
// who sends it and to whom, so a message can't be turned around or passed on to a third node, and the
// body's length and digest, so it is checked before any of a stranger's body is read. An old
// one sent again does no harm: the algorithm expects a network that repeats messages, and an
// observation counts once.

const (
	messagePath = "/cluster/message"
	headerFrom  = "Pulsewatch-From"
	headerTo    = "Pulsewatch-To"
	headerSum   = "Pulsewatch-Digest"
	headerSign  = "Pulsewatch-Signature"
	// maxMessage bounds what is read from the network: a snapshot of a large history has some 20 MB.
	maxMessage = 256 << 20
)

func digest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func sign(secret, from, to string, size int64, digest string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "pulsewatch-cluster-1\n%q\n%q\n%d\n%q", from, to, size, digest)
	return hex.EncodeToString(mac.Sum(nil))
}

// peer sends messages to one node. The small ones go one at a time and in order; a snapshot has a lane
// of its own, so it doesn't hold up the heartbeats.
type peer struct {
	name, url, self, secret string
	client                  *http.Client
	queue, big              chan []byte
}

func newPeer(self, name, url, secret string) *peer {
	return &peer{name: name, url: url, self: self, secret: secret, queue: make(chan []byte, 64), big: make(chan []byte),
		client: &http.Client{
			// The secret's signature goes to the address in the config and nowhere else.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}}
}

// send puts a message in the queue; when it is full, the message is lost, as in a bad network.
func (p *peer) send(body []byte) {
	select {
	case p.queue <- body:
	default:
	}
}

// sendBig sends a snapshot, unless one is on its way already.
func (p *peer) sendBig(body func() []byte) {
	select {
	case p.big <- nil: // the lane is free, and waits for the body
		p.big <- body()
	default:
	}
}

// runBig sends the snapshots until ctx is done.
func (p *peer) runBig(ctx context.Context, onError func(name string, err error)) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.big:
			if err := p.post(ctx, <-p.big); err != nil && ctx.Err() == nil {
				onError(p.name, err)
			}
		}
	}
}

// run sends until ctx is done. onChange is told when the node starts or stops answering.
func (p *peer) run(ctx context.Context, onChange func(name string, err error)) {
	reachable, first := false, true
	for {
		var body []byte
		select {
		case <-ctx.Done():
			return
		case body = <-p.queue:
		}
		err := p.post(ctx, body)
		if ctx.Err() != nil {
			return
		}
		if ok := err == nil; ok != reachable || first {
			reachable, first = ok, false
			onChange(p.name, err)
		}
		if err != nil { // what waited meanwhile is old; the algorithm sends it again
			for len(p.queue) > 0 {
				<-p.queue
			}
		}
	}
}

func (p *peer) post(ctx context.Context, body []byte) error {
	// A node that is gone without a word must not hold up the queue for long; 100 kB/s is slow enough.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second+time.Duration(len(body)/100)*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url+messagePath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(headerFrom, p.self)
	req.Header.Set(headerTo, p.name)
	sum := digest(body)
	req.Header.Set(headerSum, sum)
	req.Header.Set(headerSign, sign(p.secret, p.self, p.name, int64(len(body)), sum))
	res, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096)) // so the connection is used again
	if res.StatusCode != http.StatusNoContent {
		return fmt.Errorf("it answered %s", res.Status)
	}
	return nil
}

// receive takes messages for self from the other nodes; anything without a valid signature is refused.
func receive(self, secret string, nodes map[string]bool, take func(from string, body []byte) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != messagePath {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "only POST", http.StatusMethodNotAllowed)
			return
		}
		from, to := r.Header.Get(headerFrom), r.Header.Get(headerTo)
		if !nodes[from] || from == self || to != self {
			http.Error(w, "not a message for this node", http.StatusForbidden)
			return
		}
		sum := r.Header.Get(headerSum)
		if !hmac.Equal([]byte(sign(secret, from, to, r.ContentLength, sum)), []byte(r.Header.Get(headerSign))) {
			http.Error(w, "wrong signature: do the nodes have the same secret?", http.StatusForbidden)
			return
		}
		if r.ContentLength > maxMessage {
			http.Error(w, "too large", http.StatusRequestEntityTooLarge)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return // the sender is gone
		}
		if digest(body) != sum {
			http.Error(w, "not the body that was signed", http.StatusForbidden)
			return
		}
		if err := take(from, body); err != nil {
			http.Error(w, "not understood", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
