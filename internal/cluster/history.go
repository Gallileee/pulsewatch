package cluster

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/Gallileee/pulsewatch/internal/incident"
	"github.com/Gallileee/pulsewatch/internal/notify"
	"github.com/Gallileee/pulsewatch/internal/raft"
	"github.com/Gallileee/pulsewatch/internal/store"
)

// A cluster takes over the history of the single Pulsewatch it grew from: the node whose data_file has
// one hands it over in pieces, each an entry of the log. So the heartbeats get through in between, any
// node may die on the way, and all nodes put the same thing under their own history at the same entry.
// It happens once in a cluster's life. At the very start the first verdicts wait for it, so an outage
// that is going on isn't taken for a new one.

// partSize keeps an entry small enough for the slowest network that the heartbeats bear.
const partSize = 32 << 10

// part is a piece of a gzipped history.
type part struct {
	ID    string    `json:"id"` // the digest of the whole
	Node  string    `json:"node"`
	Index int       `json:"index"`
	Of    int       `json:"of"`
	At    time.Time `json:"at"`
	Data  []byte    `json:"data"`
}

// takenOver is how far that is, the same on all nodes.
type takenOver struct {
	Done bool   `json:"done,omitempty"`
	ID   string `json:"id,omitempty"`
	Have int    `json:"have,omitempty"` // pieces
	Data []byte `json:"data,omitempty"`
}

// wants is whether the piece is the next one. The first one of another history always is: this one may
// have stopped half way.
func (t takenOver) wants(p part) bool {
	return !t.Done && ((p.ID == t.ID && p.Index == t.Have) || (p.ID != t.ID && p.Index == 0))
}

// handing is a history on its way out of this node.
type handing struct {
	id      string
	data    []byte
	size    int // of a piece
	asked   int // the piece sent last, and when
	askedAt time.Time
	leader  string // whom it was sent to
}

func (h *handing) parts() int { return (len(h.data) + h.size - 1) / h.size }

// TakeOver names the history file of a single Pulsewatch, for the cluster to go on from. It may not be
// there: all nodes can have the same config, and one of them the file. Call it before Run.
func (c *Cluster) TakeOver(file string) { c.oldFile = file }

// offers is whether this node has a history that may still be wanted.
func (c *Cluster) offers() bool {
	if c.oldFile == "" || c.taken.Done {
		return false
	}
	_, err := os.Stat(c.oldFile)
	return err == nil
}

// readOld reads the file once it is known that nobody took a history over before. A node that lost its
// disk has to catch up first to know.
func (c *Cluster) readOld() error {
	if c.read || c.node.Joining() {
		return nil
	}
	c.read = true
	if !c.offers() {
		return nil
	}
	old, err := store.Load(c.oldFile)
	if errors.Is(err, store.ErrNoFile) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("the history to take over (data_file): %w", err)
	}
	text, err := old.Encode()
	if err != nil {
		return err
	}
	var data bytes.Buffer
	z := gzip.NewWriter(&data)
	if _, err := z.Write(text); err != nil {
		return err
	}
	if err := z.Close(); err != nil {
		return err
	}
	sum := sha256.Sum256(data.Bytes())
	h := &handing{id: hex.EncodeToString(sum[:]), data: data.Bytes(), size: c.piece, asked: -1}
	c.handing = h
	c.log.Info("a history for the cluster to take over", "file", c.oldFile, "targets", len(old.IDs()), "pieces", h.parts())
	return nil
}

// handOver sends the next piece once the last one is in the log, and again if that takes long.
func (c *Cluster) handOver(now time.Time) {
	h := c.handing
	if h == nil || c.node.Leader() == "" {
		return
	}
	if c.taken.Done {
		if c.taken.ID != h.id {
			c.log.Warn("the cluster has taken over a history already, this one is left out", "file", c.oldFile)
		}
		c.handing = nil
		return
	}
	next := 0
	if c.taken.ID == h.id {
		next = c.taken.Have
	} else if c.taken.Have > 0 && now.Sub(c.progress) < c.timing.history/2 {
		return // another node's is on its way
	}
	if lead := c.node.Leader(); next == h.asked && lead == h.leader && now.Sub(h.askedAt) < 100*c.timing.tick {
		return // on its way; on a slow line that takes a while, and once more would make it longer
	}
	h.asked, h.askedAt, h.leader = next, now, c.node.Leader()
	data := h.data[next*h.size : min((next+1)*h.size, len(h.data))]
	c.handle(incoming{c.cfg.Node, envelope{History: &part{ID: h.id, Node: c.cfg.Node, Index: next, Of: h.parts(), At: c.now().UTC(), Data: data}}})
}

// takePart applies a piece, and with the last one the whole.
func (c *Cluster) takePart(p part, e *raft.Entry) {
	if !c.taken.wants(p) {
		return // sent twice
	}
	c.progress = time.Now()
	if p.Index == 0 {
		c.taken = takenOver{ID: p.ID}
	}
	c.taken.Data = append(c.taken.Data[:len(c.taken.Data):len(c.taken.Data)], p.Data...)
	c.taken.Have++
	c.mu.Lock()
	c.pieces = c.taken.Have
	c.mu.Unlock()
	if c.taken.Have < p.Of {
		return
	}
	data := c.taken.Data
	c.taken = takenOver{Done: true, ID: p.ID}
	ended, err := c.mergeOld(p, data)
	if err != nil {
		c.log.Error("the history couldn't be taken over", "from", p.Node, "error", err)
		return
	}
	c.mu.Lock()
	m := c.monitor
	c.mu.Unlock()
	m.Refresh()
	c.applying, c.alerts = e, 0
	for _, inc := range ended { // the single Pulsewatch told about these outages, and couldn't tell about their end
		c.Send(notify.Alert{Kind: notify.KindRecovered, Incident: inc})
	}
	c.applying = nil
	c.log.Info("history taken over: data_file isn't needed any more", "from", p.Node, "targets", len(c.store.IDs()))
}

func (c *Cluster) mergeOld(p part, data []byte) ([]incident.Incident, error) {
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != p.ID {
		return nil, errors.New("the pieces don't make what was sent")
	}
	z, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	text, err := io.ReadAll(z)
	if err != nil {
		return nil, err
	}
	return c.store.Merge(text, p.At)
}

// waitsForHistory is whether the leader of a new cluster should hold its first verdicts back: until it
// has heard from every node whether it has a history, and then until that is there.
func (c *Cluster) waitsForHistory(now time.Time) bool {
	if c.begun {
		return false
	}
	c.mu.Lock()
	coming, all := !c.read || c.handing != nil, len(c.present) == len(c.cfg.Nodes)-1
	for _, h := range c.present {
		coming = coming || (h.History && now.Sub(h.at) < c.timing.silent)
	}
	c.mu.Unlock()
	switch {
	case c.taken.Done || len(c.store.IDs()) > 0:
	case coming && now.Sub(later(c.leading, c.progress)) < c.timing.history:
		return true
	case !coming && !all && now.Sub(c.leading) < c.timing.settle:
		return true
	}
	c.begun = true
	return false
}
