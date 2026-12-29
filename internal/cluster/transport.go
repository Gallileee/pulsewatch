package cluster

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/Gallileee/pulsewatch/internal/raft"
)

// Nodes talk over HTTP: a POST with a JSON body, signed with the shared secret. The signature covers
//
//   - who sends it and to whom, so a message can't be turned around or passed on to a third node;
//   - the body's length and digest, so it is checked before any of a stranger's body is read;
//   - the receiver's session (a random name for each start of a process) and a number that grows, so a
//     message that someone recorded can't be sent again. A sender learns the session from the refusal of its
//     first message.
//
// One request at a time is on its way to a node, with all that has gathered meanwhile. So the distance
// costs a delay but doesn't limit how much gets through.

const (
	messagePath   = "/cluster/message"
	headerFrom    = "Pulsewatch-From"
	headerTo      = "Pulsewatch-To"
	headerSession = "Pulsewatch-Session" // the receiver's; also in its answer
	headerSender  = "Pulsewatch-Sender"  // the sender's session, and the lane
	headerNumber  = "Pulsewatch-Number"
	headerSum     = "Pulsewatch-Digest"
	headerSign    = "Pulsewatch-Signature"
	// maxMessage bounds what is read from the network: a snapshot of a large history has some 20 MB.
	maxMessage = 256 << 20
	// maxQueue bounds the algorithm's messages that wait for a node; it sends lost ones again.
	maxQueue = 256
)

func digest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// signature is over all the headers that say something, and the length.
func signature(secret string, h http.Header, size int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintln(mac, "pulsewatch-cluster-1", size)
	for _, name := range []string{headerFrom, headerTo, headerSession, headerSender, headerNumber, headerSum} {
		fmt.Fprintf(mac, "%q\n", h.Get(name))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// allowed is how long a message of this size may take; 100 kB/s is slow enough. A node that is gone
// without a word must not hold up the others for long.
func allowed(size int64) time.Duration {
	return 3*time.Second + time.Duration(size/100)*time.Millisecond
}

// peer sends messages to one node. A snapshot has a lane of its own, so it doesn't hold up the
// heartbeats.
type peer struct {
	name, url, self, secret, boot string
	client                        *http.Client
	big                           chan []byte
	wake                          chan struct{}

	mu      sync.Mutex
	queue   envelope
	session string // the other node's, as far as known
	number  uint64
}

func newPeer(self, name, url, secret, boot string) *peer {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil // HTTP_PROXY is for the checks; the nodes know where they are
	return &peer{name: name, url: url, self: self, secret: secret, boot: boot, big: make(chan []byte), wake: make(chan struct{}, 1),
		client: &http.Client{
			Transport: transport,
			// The signature goes to the address in the config and nowhere else.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}}
}

// send adds a message to what goes with the next request. A newer one of a kind makes an older one
// needless: a log's Append has all that the node lacks, and a check says more than the one before.
func (p *peer) send(e envelope) {
	p.mu.Lock()
	defer p.mu.Unlock()
	q := &p.queue
	for _, m := range e.Raft {
		if m.Type == raft.Append {
			q.Raft = slices.DeleteFunc(q.Raft, func(old *raft.Message) bool { return old.Type == raft.Append })
		}
		q.Raft = append(q.Raft, m)
	}
	if extra := len(q.Raft) - maxQueue; extra > 0 {
		q.Raft = slices.Delete(q.Raft, 0, extra)
	}
	for _, o := range e.Seen {
		q.Seen = slices.DeleteFunc(q.Seen, func(old observation) bool { return old.Result.TargetID == o.Result.TargetID })
		q.Seen = append(q.Seen, o)
	}
	q.Sent = append(q.Sent, e.Sent...)
	for _, one := range e.Pings { // whoever waits for the answer sends it again
		if !slices.ContainsFunc(q.Pings, func(p ping) bool { return p.Signal.ID == one.Signal.ID }) {
			q.Pings = append(q.Pings, one)
		}
	}
	q.Presence = cmp.Or(e.Presence, q.Presence)
	q.History = cmp.Or(e.History, q.History)
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *peer) take() envelope {
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.queue
	p.queue = envelope{}
	return e
}

// putBack keeps what nobody would send again for the next request, unless there is something newer.
func (p *peer) putBack(e envelope) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, o := range e.Seen {
		if o.age() < keepObservation && !slices.ContainsFunc(p.queue.Seen, func(n observation) bool { return n.Result.TargetID == o.Result.TargetID }) {
			p.queue.Seen = append(p.queue.Seen, o)
		}
	}
	p.queue.Sent = append(e.Sent, p.queue.Sent...)
}

// keepObservation is how old a check may get while it waits for a node to answer.
const keepObservation = time.Minute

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
			if err := p.post(ctx, "big", <-p.big); err != nil && ctx.Err() == nil {
				onError(p.name, err)
			}
		}
	}
}

// run sends until ctx is done. onChange is told when the node starts or stops answering.
func (p *peer) run(ctx context.Context, onChange func(name string, err error)) {
	reachable, first := false, true
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.wake:
		}
		e := p.take()
		for i := range e.Seen {
			e.Seen[i].Age = e.Seen[i].age()
		}
		body, err := json.Marshal(e)
		if err == nil {
			err = p.post(ctx, "small", body)
		}
		if ctx.Err() != nil {
			return
		}
		if ok := err == nil; ok != reachable || first {
			reachable, first = ok, false
			onChange(p.name, err)
		}
		if err != nil {
			p.mu.Lock()
			p.session = "" // it may be another one by now, and its refusal can get lost behind a big body
			p.mu.Unlock()
			p.putBack(e)
		}
	}
}

func (p *peer) post(ctx context.Context, lane string, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, allowed(int64(len(body))))
	defer cancel()
	for try := 0; ; try++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url+messagePath, bytes.NewReader(body))
		if err != nil {
			return err
		}
		p.mu.Lock()
		p.number++
		session, number := p.session, p.number
		p.mu.Unlock()
		for name, value := range map[string]string{
			"Content-Type": "application/json", headerFrom: p.self, headerTo: p.name, headerSession: session,
			headerSender: p.boot + " " + lane, headerNumber: strconv.FormatUint(number, 10), headerSum: digest(body),
		} {
			req.Header.Set(name, value)
		}
		req.Header.Set(headerSign, signature(p.secret, req.Header, int64(len(body))))
		if session == "" {
			// It will only say what its session is: no need to send it the body.
			req.Body, req.GetBody, req.ContentLength = http.NoBody, nil, 0
			req.Header.Set(headerSign, signature(p.secret, req.Header, 0))
		}
		res, err := p.client.Do(req)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096)) // so the connection is used again
		res.Body.Close()
		if res.StatusCode == http.StatusConflict && try == 0 {
			p.mu.Lock()
			p.session = res.Header.Get(headerSession)
			p.mu.Unlock()
			continue
		}
		if res.StatusCode != http.StatusNoContent {
			return fmt.Errorf("it answered %s", res.Status)
		}
		return nil
	}
}

// receiver takes messages for self from the other nodes; anything without a valid signature is refused.
type receiver struct {
	self, secret, session string
	nodes                 map[string]bool
	take                  func(from string, body []byte) error

	mu   sync.Mutex
	last map[string]uint64 // by the sender's session and lane: the highest number so far
}

func (rc *receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	control := http.NewResponseController(w)
	// Whoever is refused gets the answer and no more: the body isn't waited for.
	refuse := func(status int, why string) {
		w.Header().Set("Connection", "close")
		_ = control.SetReadDeadline(time.Now())
		http.Error(w, why, status)
	}
	h := r.Header
	from := h.Get(headerFrom)
	switch {
	case r.URL.Path != messagePath:
		refuse(http.StatusNotFound, "not found")
		return
	case r.Method != http.MethodPost:
		w.Header().Set("Allow", http.MethodPost)
		refuse(http.StatusMethodNotAllowed, "only POST")
		return
	case !rc.nodes[from] || from == rc.self || h.Get(headerTo) != rc.self:
		refuse(http.StatusForbidden, "not a message for this node")
		return
	case !hmac.Equal([]byte(signature(rc.secret, h, r.ContentLength)), []byte(h.Get(headerSign))):
		refuse(http.StatusForbidden, "wrong signature: do the nodes have the same secret?")
		return
	case h.Get(headerSession) != rc.session:
		w.Header().Set(headerSession, rc.session)
		if r.ContentLength != 0 {
			refuse(http.StatusConflict, "another session")
			return
		}
		http.Error(w, "another session", http.StatusConflict)
		return
	case r.ContentLength > maxMessage:
		refuse(http.StatusRequestEntityTooLarge, "too large")
		return
	case !rc.isNew(h):
		refuse(http.StatusForbidden, "it was here before")
		return
	}
	_ = control.SetReadDeadline(time.Now().Add(allowed(r.ContentLength)))
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return // the sender is gone
	}
	_ = control.SetReadDeadline(time.Time{})
	if digest(body) != h.Get(headerSum) {
		refuse(http.StatusForbidden, "not the body that was signed")
		return
	}
	if err := rc.take(from, body); err != nil {
		http.Error(w, "not understood", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (rc *receiver) isNew(h http.Header) bool {
	number, err := strconv.ParseUint(h.Get(headerNumber), 10, 64)
	key := h.Get(headerFrom) + " " + h.Get(headerSender)
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if err != nil || number <= rc.last[key] {
		return false
	}
	rc.last[key] = number
	return true
}
