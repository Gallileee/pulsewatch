package raft

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"runtime"
	"strconv"
	"sync"
	"testing"
)

// A whole cluster in one goroutine, driven by a seed: a network that loses, delays, repeats and
// reorders messages and splits in two, and nodes that crash at any point between two saves, or lose
// their disk. After every step the promises of the algorithm are checked. A failure prints its seed;
// RAFT_SEED=n runs that one alone, RAFT_SEEDS=n that many.

type disk struct {
	hard    HardState
	snap    Snapshot
	entries []Entry
	commit  uint64 // as known at some save
}

type simNode struct {
	id      string
	node    *Node // nil while crashed
	disk    disk
	applied []string // the state: every proposal applied, in order
	index   uint64
	slow    int // it ticks only every slow-th time
	asleep  int // until then it does nothing, and doesn't know it
}

type packet struct {
	at int
	m  []byte
}

type sim struct {
	r      *rand.Rand
	nodes  []*simNode
	net    []packet
	now    int
	split  map[string]int
	deaf   map[string]bool // by "from to": a cut in one direction only
	faults bool
	// How bad it is: one in so many steps, messages or saves.
	splits, crashes, drops, late, wipes int
	batch                               int
	proposed                            int
	committed                           map[uint64]string // index -> "term:data", of any node ever
	committedIn                         map[uint64]uint64 // the term of the node that first knew it
	history                             []string          // the proposals, in the order they were first applied
	leaders                             map[uint64]string // term -> leader
	handed                              map[uint64]bool   // terms that began with a hand-over
	stats                               struct{ elections, crashes, wipes, snapshots, commits, handed int }
}

func newSim(seed int64, size int) *sim {
	s := &sim{r: rand.New(rand.NewSource(seed)), split: map[string]int{}, deaf: map[string]bool{}, committed: map[uint64]string{}, committedIn: map[uint64]uint64{}, leaders: map[uint64]string{}, handed: map[uint64]bool{}, faults: true}
	// Every seed has a weather of its own, from a fair day to a disaster.
	pick := func(of ...int) int { return of[s.r.Intn(len(of))] }
	s.splits, s.crashes, s.drops, s.late, s.wipes = pick(400, 100, 40), pick(400, 100, 40), pick(20, 8, 3), pick(20, 5), pick(300, 100)
	s.batch = pick(0, 1, 3)
	for i := range size {
		s.nodes = append(s.nodes, &simNode{id: fmt.Sprintf("n%d", i), slow: 1 + s.r.Intn(2)})
	}
	for _, n := range s.nodes {
		s.start(n)
	}
	return s
}

func (s *sim) start(n *simNode) {
	var ids []string
	for _, other := range s.nodes {
		ids = append(ids, other.id)
	}
	node, err := New(Config{ID: n.id, Nodes: ids, ElectionTicks: 10, HeartbeatTicks: 2, MaxBatch: s.batch, Commit: n.disk.commit, Random: s.r.Intn}, n.disk.hard, n.disk.snap, n.disk.entries)
	if err != nil {
		panic(err)
	}
	n.node, n.index, n.applied = node, n.disk.snap.Index, nil
	if len(n.disk.snap.Data) > 0 {
		if err := json.Unmarshal(n.disk.snap.Data, &n.applied); err != nil {
			panic(err)
		}
	}
}

func (s *sim) node(id string) *simNode {
	for _, n := range s.nodes {
		if n.id == id {
			return n
		}
	}
	return nil
}

// work does what a node asks for, and may crash it before the save or after it.
func (s *sim) work(n *simNode) error {
	crash := 0
	if s.faults && s.r.Intn(s.crashes) == 0 {
		crash = 1 + s.r.Intn(3)
	}
	ready := n.node.Ready()
	if ready.Empty() {
		return nil
	}
	if crash == 1 {
		s.crash(n)
		return nil
	}
	if ready.HardState != nil {
		n.disk.hard = *ready.HardState
	}
	if ready.Snapshot != nil {
		n.disk.snap, n.disk.entries = *ready.Snapshot, nil
	}
	if len(ready.Entries) > 0 {
		keep := ready.Entries[0].Index - n.disk.snap.Index - 1
		n.disk.entries = append(n.disk.entries[:keep:keep], ready.Entries...)
	}
	if ready.HardState != nil || len(ready.Entries) > 0 {
		n.disk.commit = n.node.Commit()
	}
	if crash == 2 {
		s.crash(n)
		return nil
	}
	for _, m := range ready.Messages {
		s.post(m)
	}
	if crash == 3 {
		s.crash(n)
		return nil
	}
	if ready.Snapshot != nil {
		s.stats.snapshots++
		n.applied, n.index = nil, ready.Snapshot.Index
		if err := json.Unmarshal(ready.Snapshot.Data, &n.applied); err != nil {
			return err
		}
	}
	for _, e := range ready.Committed {
		if e.Index != n.index+1 {
			return fmt.Errorf("%s applied %d after %d", n.id, e.Index, n.index)
		}
		n.index = e.Index
		what := fmt.Sprintf("%d:%s", e.Term, e.Data)
		if before, ok := s.committed[e.Index]; ok && before != what {
			return fmt.Errorf("entry %d is %q on %s and was %q elsewhere", e.Index, what, n.id, before)
		} else if !ok {
			s.committed[e.Index], s.committedIn[e.Index] = what, n.node.Term()
			s.stats.commits++
		}
		if len(e.Data) > 0 {
			n.applied = append(n.applied, string(e.Data))
			if len(n.applied) > len(s.history) {
				s.history = append(s.history, string(e.Data))
			}
		}
	}
	if len(n.applied) > 0 && n.applied[len(n.applied)-1] != s.history[len(n.applied)-1] {
		return fmt.Errorf("%s has another history", n.id)
	}
	if n.node.LogSize() > 20 && s.r.Intn(3) == 0 {
		state, _ := json.Marshal(n.applied)
		snap, err := n.node.Compact(n.index, state)
		if err != nil {
			return err
		}
		n.disk.entries = append([]Entry(nil), n.disk.entries[snap.Index-n.disk.snap.Index:]...)
		n.disk.snap = snap
	}
	return nil
}

func (s *sim) crash(n *simNode) {
	n.node = nil
	s.stats.crashes++
}

func (s *sim) post(m Message) {
	if m.Handed {
		s.handed[m.Term] = true
	}
	data, _ := json.Marshal(m) // a copy, as a network makes one
	copies := 1
	if s.faults {
		if s.r.Intn(s.drops) == 0 {
			copies = 0
		} else if s.r.Intn(12) == 0 {
			copies = 2
		}
	}
	for range copies {
		delay := 1 + s.r.Intn(3)
		if s.faults && s.r.Intn(s.late) == 0 {
			delay += s.r.Intn(60)
		}
		s.net = append(s.net, packet{s.now + delay, data})
	}
}

func (s *sim) check() error {
	for _, n := range s.nodes {
		if n.node == nil || n.node.Role() != Leader {
			continue
		}
		term := n.node.Term()
		if other, ok := s.leaders[term]; ok && other != n.id {
			return fmt.Errorf("term %d has two leaders, %s and %s", term, other, n.id)
		} else if !ok {
			s.leaders[term] = n.id
			s.stats.elections++
			if s.handed[term] {
				s.stats.handed++
			}
			// A new leader has everything that was committed in earlier terms. (It may be new here and old for
			// the others, when it slept or the votes were on their way for long. Then it can't commit anything.)
			for index, what := range s.committed {
				if index <= n.node.snap.Index || s.committedIn[index] >= term {
					continue
				}
				if index > n.node.last() {
					return fmt.Errorf("leader %s of term %d lacks the committed entry %d", n.id, term, index)
				}
				e := n.node.log[index-n.node.snap.Index-1]
				if got := fmt.Sprintf("%d:%s", e.Term, e.Data); got != what {
					return fmt.Errorf("leader %s of term %d has %q at %d, committed was %q", n.id, term, got, index, what)
				}
			}
		}
	}
	return nil
}

func (s *sim) step() error {
	s.now++
	if s.faults {
		if s.r.Intn(s.splits) == 0 {
			clear(s.split)
			clear(s.deaf)
			switch s.r.Intn(4) {
			case 2:
				for _, a := range s.nodes {
					for _, b := range s.nodes {
						s.deaf[a.id+" "+b.id] = s.r.Intn(3) == 0
					}
				}
			case 0:
				for _, n := range s.nodes {
					s.split[n.id] = s.r.Intn(2)
				}
			case 1: // the leader loses the others in the middle of its work
				for _, n := range s.nodes {
					if n.node != nil && n.node.Role() == Leader {
						s.split[n.id] = 1
					}
				}
			}
		}
		if s.r.Intn(s.wipes) == 0 {
			n := s.nodes[s.r.Intn(len(s.nodes))]
			// Losing a disk is only survivable while the others are all there and up to date.
			if n.node != nil && s.healthyWithout(n) {
				n.node, n.disk = nil, disk{}
				s.stats.wipes++
			}
		}
	}
	for _, n := range s.nodes {
		if s.faults && s.r.Intn(s.splits*5) == 0 {
			n.asleep = s.now + s.r.Intn(80)
		}
		if s.now < n.asleep {
			continue
		}
		if n.node == nil {
			if !s.faults || s.r.Intn(30) == 0 {
				s.start(n)
			}
			continue
		}
		if s.now%n.slow == 0 {
			n.node.Tick()
		}
		if s.r.Intn(8) == 0 {
			if _, err := n.node.Propose([]byte(strconv.Itoa(s.proposed))); err == nil {
				s.proposed++
			}
		}
		if s.faults && s.r.Intn(80) == 0 {
			n.node.HandOver()
		}
		if err := s.work(n); err != nil {
			return err
		}
	}
	var later []packet
	due := s.net
	s.net = nil
	s.r.Shuffle(len(due), func(i, j int) { due[i], due[j] = due[j], due[i] })
	for _, p := range due {
		if p.at > s.now || (s.now < s.nodeOf(p).asleep && s.now%2 == 0) {
			later = append(later, p)
			continue
		}
		var m Message
		if err := json.NewDecoder(bytes.NewReader(p.m)).Decode(&m); err != nil {
			return err
		}
		to := s.node(m.To)
		if to.node == nil || s.now < to.asleep || s.split[m.From] != s.split[m.To] || s.deaf[m.From+" "+m.To] {
			continue
		}
		to.node.Step(m)
		if err := s.work(to); err != nil {
			return err
		}
		if err := s.check(); err != nil {
			return err
		}
	}
	s.net = append(s.net, later...)
	return s.check()
}

func (s *sim) nodeOf(p packet) *simNode {
	var m Message
	_ = json.Unmarshal(p.m, &m)
	return s.node(m.To)
}

func (s *sim) healthyWithout(gone *simNode) bool {
	for _, n := range s.nodes {
		if n != gone && (n.node == nil || n.node.Joining() || uint64(len(s.committed)) > n.node.Commit()) {
			return false
		}
	}
	return len(s.nodes) > 1
}

func (s *sim) run() error {
	for range 1500 {
		if err := s.step(); err != nil {
			return err
		}
	}
	// The network heals and everyone is back: they agree and go on.
	s.faults = false
	clear(s.split)
	clear(s.deaf)
	before := s.proposed
	for range 400 {
		if err := s.step(); err != nil {
			return fmt.Errorf("after healing: %w", err)
		}
	}
	if s.proposed == before {
		return fmt.Errorf("no leader took a proposal after healing")
	}
	for _, n := range s.nodes {
		if behind := len(s.committed) - int(n.index); behind > 20 {
			return fmt.Errorf("%s is %d entries behind after healing", n.id, behind)
		}
	}
	return nil
}

// calm makes a cluster without faults and runs it until it has a leader.
func calm(t *testing.T, seed int64, size int) (*sim, *simNode) {
	t.Helper()
	s := newSim(seed, size)
	s.faults, s.batch = false, 0
	for range 200 {
		if err := s.step(); err != nil {
			t.Fatal(err)
		}
		for _, n := range s.nodes {
			if n.node.Role() == Leader {
				return s, n
			}
		}
	}
	t.Fatal("no leader")
	return nil, nil
}

func TestALeaderThatIsCutOffStepsDown(t *testing.T) {
	s, leader := calm(t, 1, 3)
	s.split[leader.id] = 1
	for range 100 {
		if err := s.step(); err != nil {
			t.Fatal(err)
		}
	}
	if leader.node.Role() == Leader {
		t.Error("it still calls itself the leader")
	}
	// Alone it only asks for pre-votes, so it can't come back with a higher term and depose the new one.
	term := leader.node.Term()
	for range 200 {
		_ = s.step()
	}
	if leader.node.Term() != term {
		t.Errorf("its term went from %d to %d while alone", term, leader.node.Term())
	}
}

func TestANewLeaderCommitsWhatTheOldOneLeft(t *testing.T) {
	// Two nodes have the entry, nobody knows that it is committed, and nothing new is proposed.
	hard, entries := HardState{Term: 1, Joined: true}, []Entry{{Index: 1, Term: 1, Data: []byte("x")}}
	nodes := map[string]*Node{}
	for _, id := range []string{"a", "b"} {
		n, err := New(Config{ID: id, Nodes: []string{"a", "b", "c"}, ElectionTicks: 5, HeartbeatTicks: 1, Random: func(int) int { return len(nodes) * 4 }}, hard, Snapshot{}, entries)
		if err != nil {
			t.Fatal(err)
		}
		nodes[id] = n
	}
	var applied []string
	for range 40 {
		for _, id := range []string{"a", "b"} {
			nodes[id].Tick()
			r := nodes[id].Ready()
			for _, m := range r.Messages {
				if to := nodes[m.To]; to != nil {
					to.Step(m)
				}
			}
			for _, e := range r.Committed {
				if id == "a" && len(e.Data) > 0 {
					applied = append(applied, string(e.Data))
				}
			}
		}
	}
	if len(applied) != 1 || applied[0] != "x" {
		t.Errorf("applied %v, want the entry of the term before", applied)
	}
}

func TestANodeThatLostItsDiskCatchesUpWithTheSameLeader(t *testing.T) {
	s, leader := calm(t, 3, 3)
	for range 100 {
		_ = s.step()
	}
	var lost *simNode
	for _, n := range s.nodes {
		if n != leader {
			lost = n
		}
	}
	lost.node, lost.disk = nil, disk{}
	term := leader.node.Term()
	for range 100 {
		if err := s.step(); err != nil {
			t.Fatal(err)
		}
	}
	if leader.node.Role() != Leader || leader.node.Term() != term {
		t.Fatal("the leader changed: this test is about one that doesn't")
	}
	if lost.node.Joining() || lost.index+10 < leader.index {
		t.Errorf("joining %v, at %d of %d", lost.node.Joining(), lost.index, leader.index)
	}
}

func TestEveryFaultAtOnce(t *testing.T) {
	seeds, first := 600, int64(1)
	if v, err := strconv.Atoi(os.Getenv("RAFT_SEEDS")); err == nil {
		seeds = v
	}
	if v, err := strconv.ParseInt(os.Getenv("RAFT_SEED"), 10, 64); err == nil {
		seeds, first = 1, v
	}
	total := newSim(0, 1).stats
	var mu sync.Mutex
	var wg sync.WaitGroup
	next := make(chan int64)
	for range runtime.GOMAXPROCS(0) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for seed := range next {
				s := newSim(seed, []int{3, 5, 3, 4, 2, 1}[seed%6])
				err := s.run()
				mu.Lock()
				if err != nil {
					t.Errorf("seed %d, %d nodes, step %d: %v", seed, len(s.nodes), s.now, err)
				}
				total.elections += s.stats.elections
				total.crashes += s.stats.crashes
				total.wipes += s.stats.wipes
				total.snapshots += s.stats.snapshots
				total.commits += s.stats.commits
				total.handed += s.stats.handed
				mu.Unlock()
			}
		}()
	}
	for seed := first; seed < first+int64(seeds) && !t.Failed(); seed++ {
		next <- seed
	}
	close(next)
	wg.Wait()
	t.Logf("%d clusters: %+v", seeds, total)
	if seeds > 100 && (total.elections < seeds || total.crashes < seeds || total.snapshots < seeds/10 || total.wipes < seeds/20 || total.handed < seeds/2) {
		t.Errorf("the faults hardly happened: %+v", total)
	}
}
