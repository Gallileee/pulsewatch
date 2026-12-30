// Package raft keeps a log the same on several nodes, as long as a majority of them is there
// (Ongaro and Ousterhout, "In Search of an Understandable Consensus Algorithm").
//
// A Node is only the algorithm: it has no goroutines, clocks, files or sockets. Messages, ticks and
// proposals go in, and Ready says what to do about them, in this order: save, send, apply. That makes
// every run repeatable, which is how sim_test.go can try thousands of them with every fault at once.
//
// Beyond the paper's core it has pre-votes and a leader that steps down when it can't reach a
// majority (chapters 6 and 9 of Ongaro's thesis): a node with a bad connection can't depose a leader
// the others can hear, and a leader that is cut off stops calling itself one. A leader that is about to
// stop can hand over (chapter 3.10), so the others needn't notice its silence first. The members are fixed.
//
// A node without saved state may be new, or may have lost its disk and with it entries it had
// confirmed: with its vote, a node that lacks them could win. So it doesn't vote until a leader has
// brought it up to date, or until every other node says that its log is empty too, and that it knows of
// no election (the first start). And the leader has to be one that a majority still follows without
// counting this node: one that slept through an election doesn't know what was committed since.
//
// Two nodes are a case of their own: nothing was ever committed without both, so the one that kept its
// disk has it all, and the other one may vote for it at once.
package raft

import (
	"errors"
	"fmt"
	"slices"
)

// Entry is one position of the log.
type Entry struct {
	Index uint64 `json:"i"`
	Term  uint64 `json:"t"`
	// Data is what was proposed; empty for the entry a new leader starts its term with.
	Data []byte `json:"d,omitempty"`
}

// Snapshot stands for the log up to and including Index.
type Snapshot struct {
	Index uint64 `json:"i"`
	Term  uint64 `json:"t"`
	Data  []byte `json:"d,omitempty"`
}

// HardState must survive a crash: forgetting a vote could give one term two leaders.
type HardState struct {
	Term uint64 `json:"term"`
	Vote string `json:"vote,omitempty"`
	// Joined is false until the node may vote (see the package comment).
	Joined bool `json:"joined,omitempty"`
}

// Type is what a message is.
type Type string

// Message types.
const (
	PreVote       Type = "prevote"
	PreVoteAnswer Type = "prevote-answer"
	Vote          Type = "vote"
	VoteAnswer    Type = "vote-answer"
	Append        Type = "append" // also the heartbeat
	AppendAnswer  Type = "append-answer"
	Install       Type = "install" // a snapshot
	Hello         Type = "hello"   // from a node without saved state: is your log empty too?
	HelloAnswer   Type = "hello-answer"
	TakeOver      Type = "take-over" // from the leader: start an election, at once
)

// Message goes from one node to another. It may be lost, late, repeated or out of order.
type Message struct {
	Type Type   `json:"type"`
	From string `json:"from"`
	To   string `json:"to"`
	Term uint64 `json:"term"`
	// Index and LogTerm are a position: the candidate's last entry, or the one before Entries. In an
	// answer to Append, Index is the last entry that matches, or where to look next if Reject.
	Index   uint64  `json:"index,omitempty"`
	LogTerm uint64  `json:"log_term,omitempty"`
	Entries []Entry `json:"entries,omitempty"`
	Commit  uint64  `json:"commit,omitempty"`
	Reject  bool    `json:"reject,omitempty"`
	// Joining: the sender doesn't have what it confirmed before, if it did.
	Joining bool `json:"joining,omitempty"`
	// Round counts the leader's broadcasts; an answer has that of the message it answers. In a hello it is
	// a random number.
	Round uint64 `json:"round,omitempty"`
	// Sure, to a joining node: since it asked, a majority without it has followed this leader.
	Sure bool `json:"sure,omitempty"`
	// Handed, with a vote: the leader asked for this election, so who hears it needn't stay with it.
	Handed   bool      `json:"handed,omitempty"`
	Snapshot *Snapshot `json:"snapshot,omitempty"`
}

// Role is what a node is at the moment.
type Role string

// Roles.
const (
	Follower     Role = "follower"
	PreCandidate Role = "pre-candidate"
	Candidate    Role = "candidate"
	Leader       Role = "leader"
)

// Ready is what has to be done since the last one: first save HardState, Snapshot and Entries (synced
// to the disk), then send Messages, then apply Snapshot and Committed.
type Ready struct {
	HardState *HardState
	// Snapshot replaces the whole log and the state.
	Snapshot *Snapshot
	// Entries go into the log at their index; what was there from the first one on is gone.
	Entries   []Entry
	Messages  []Message
	Committed []Entry
}

// Empty is true when there is nothing to do.
func (r Ready) Empty() bool {
	return r.HardState == nil && r.Snapshot == nil && len(r.Entries)+len(r.Messages)+len(r.Committed) == 0
}

// Config describes a node.
type Config struct {
	ID string
	// Nodes are all of them, this one too.
	Nodes []string
	// ElectionTicks without a word from a leader start an election, at the latest after twice as many.
	ElectionTicks int
	// HeartbeatTicks is how often a leader is heard, a fraction of ElectionTicks.
	HeartbeatTicks int
	// MaxBatch is how many entries go in one message (0: 256).
	MaxBatch int
	// Commit is an index that was known to be committed before the start, or 0: the node needs no leader
	// to apply that much.
	Commit uint64
	// Random gives a number from 0 to n-1, so elections don't start at the same time for ever.
	Random func(n int) int
}

// ErrNotLeader is Propose's answer on any other node.
var ErrNotLeader = errors.New("not the leader")

// ErrHandingOver is Propose's answer on a leader that is about to be none.
var ErrHandingOver = errors.New("handing over to another leader")

type progress struct {
	match uint64 // the last entry known to be there
	next  uint64 // the next one to send
	heard bool   // since the last count of who is there
	round uint64 // the latest broadcast it answered
	asked uint64 // while it is joining: the first broadcast after the leader learned of it
}

// Node is one member. It isn't safe for concurrent use.
type Node struct {
	cfg  Config
	role Role
	hard HardState
	lead string // the leader of this term, if known

	snap Snapshot // the log before it is compacted into this
	log  []Entry  // log[0].Index == snap.Index+1

	commit, applied uint64
	peers           map[string]*progress // on the leader
	votes           map[string]bool

	elapsed, timeout int // ticks since the leader was heard, and until an election
	beat             int // ticks since the last heartbeat
	round            uint64
	proposed         bool // since the last Ready, which sends it all at once

	handing   uint64 // on a leader that hands over: the broadcast it began with, else 0
	handed    int    // ticks since then
	successor string // who was told to take over

	empty    map[string]bool // while joining: who said that its log is empty
	greeting uint64          // while joining: a number for this start, which the answers have to have

	savedHard HardState
	unsaved   uint64 // the first index changed since the last Ready (0: none)
	newSnap   *Snapshot
	out       []Message
}

// New makes a node from what was saved, which is empty the first time.
func New(cfg Config, hard HardState, snap Snapshot, entries []Entry) (*Node, error) {
	if cfg.MaxBatch == 0 {
		cfg.MaxBatch = 256
	}
	if !slices.Contains(cfg.Nodes, cfg.ID) {
		return nil, fmt.Errorf("node %q isn't one of the nodes", cfg.ID)
	}
	for i, e := range entries {
		if e.Index != snap.Index+uint64(i)+1 {
			return nil, fmt.Errorf("the log has entry %d where %d should be", e.Index, snap.Index+uint64(i)+1)
		}
	}
	n := &Node{cfg: cfg, role: Follower, hard: hard, savedHard: hard, snap: snap, log: slices.Clone(entries), applied: snap.Index}
	n.commit = max(snap.Index, min(cfg.Commit, n.last()))
	n.resetTimeout()
	if !hard.Joined {
		n.empty, n.greeting = map[string]bool{}, 1+uint64(cfg.Random(1<<30))
		n.sayHello()
	}
	return n, nil
}

// Joining is true while the node may not vote.
func (n *Node) Joining() bool { return !n.hard.Joined }

func (n *Node) sayHello() {
	if len(n.cfg.Nodes) == 1 {
		n.hard.Joined = true
	}
	for _, id := range n.cfg.Nodes {
		if id != n.cfg.ID {
			n.send(Message{Type: Hello, To: id, Round: n.greeting})
		}
	}
}

// Role is what the node is now.
func (n *Node) Role() Role { return n.role }

// Term is the node's term.
func (n *Node) Term() uint64 { return n.hard.Term }

// Leader is the leader of this term as far as the node knows, or "".
func (n *Node) Leader() string { return n.lead }

// StepDown is for a leader that slept: the others may have another one by now.
func (n *Node) StepDown() {
	if n.role == Leader {
		n.follow(n.hard.Term, "")
	}
}

// Leads is true on a leader that knows all that was committed before its term. Until then it may lack
// the last of what the leader before it did, and must not act on what it has.
func (n *Node) Leads() bool {
	term, _ := n.term(n.commit)
	return n.role == Leader && term == n.hard.Term
}

// Commit is the last index known to be committed.
func (n *Node) Commit() uint64 { return n.commit }

// Log is what isn't compacted.
func (n *Node) Log() []Entry { return slices.Clone(n.log) }

// LogSize is how many entries are kept, for deciding when to Compact.
func (n *Node) LogSize() int { return len(n.log) }

func (n *Node) pair() bool { return len(n.cfg.Nodes) == 2 }

func (n *Node) majority() int { return len(n.cfg.Nodes)/2 + 1 }

func (n *Node) last() uint64 { return n.snap.Index + uint64(len(n.log)) }

// term gives the term of the entry at index; false when it isn't in the log (compacted, or not yet there).
func (n *Node) term(index uint64) (uint64, bool) {
	switch {
	case index == n.snap.Index:
		return n.snap.Term, true
	case index < n.snap.Index || index > n.last():
		return 0, false
	}
	return n.log[index-n.snap.Index-1].Term, true
}

func (n *Node) from(index uint64, limit int) []Entry {
	if index > n.last() {
		return nil
	}
	part := n.log[index-n.snap.Index-1:]
	part = part[:min(len(part), limit)]
	return slices.Clone(part)
}

func (n *Node) send(m Message) {
	m.From = n.cfg.ID
	if m.Term == 0 {
		m.Term = n.hard.Term
	}
	n.out = append(n.out, m)
}

func (n *Node) resetTimeout() {
	n.elapsed = 0
	n.timeout = n.cfg.ElectionTicks + n.cfg.Random(n.cfg.ElectionTicks)
}

// Propose adds data to the log. It is committed once it comes back in Ready.Committed, and it may
// never be: a new leader can replace it. The index is where it is if it is.
func (n *Node) Propose(data []byte) (uint64, error) {
	if n.role != Leader {
		return 0, ErrNotLeader
	}
	if n.HandingOver() {
		return 0, ErrHandingOver
	}
	n.append(data)
	n.proposed = true
	return n.last(), nil
}

func (n *Node) append(data []byte) {
	n.put(Entry{Index: n.last() + 1, Term: n.hard.Term, Data: data})
	n.advance() // alone, it is a majority
}

// put adds an entry at the end and marks it as not saved.
func (n *Node) put(e Entry) {
	n.log = append(n.log, e)
	if n.unsaved == 0 || e.Index < n.unsaved {
		n.unsaved = e.Index
	}
}

// HandOver makes another node the leader, if this one is it, and if the others are a majority without it.
// Until that is done, or given up after ElectionTicks, it takes no proposals, so the others can catch up.
func (n *Node) HandOver() {
	if n.role != Leader || n.HandingOver() || len(n.cfg.Nodes)-1 < n.majority() {
		return
	}
	n.broadcast() // to learn who is there now
	n.handing, n.handed = n.round, 0
}

// HandingOver is true from HandOver until another node leads, or this one goes on.
func (n *Node) HandingOver() bool { return n.handing > 0 }

func (n *Node) endHandOver() { n.handing, n.successor = 0, "" }

// appoint tells one node to take over, once a majority without this one is there. It has to have the whole
// log, or it would lose. It stays the only one, since two would split the votes, and is told again with
// each of its answers, as a message may get lost.
func (n *Node) appoint(answered string) {
	there, ready := 0, ""
	for _, id := range n.cfg.Nodes {
		p := n.peers[id]
		if p == nil || p.asked > 0 || p.round < n.handing {
			continue
		}
		there++
		if ready == "" && p.match == n.last() {
			ready = id
		}
	}
	if n.successor == "" && there >= n.majority() && ready != "" {
		n.successor = ready
	} else if n.successor == "" || n.successor != answered {
		return
	}
	n.send(Message{Type: TakeOver, To: n.successor})
}

// Tick is one step of time.
func (n *Node) Tick() {
	n.elapsed++
	if n.Joining() {
		if n.elapsed >= n.cfg.ElectionTicks {
			n.elapsed, n.lead = 0, ""
			n.sayHello()
		}
		return
	}
	if n.role == Leader {
		if n.handed++; n.HandingOver() && n.handed >= n.cfg.ElectionTicks {
			n.endHandOver()
		}
		if n.beat++; n.beat >= n.cfg.HeartbeatTicks {
			n.beat = 0
			n.broadcast()
		}
		if n.elapsed >= n.cfg.ElectionTicks {
			n.elapsed = 0
			heard := 1
			for _, p := range n.peers {
				if p.heard {
					heard++
				}
				p.heard = false
			}
			if heard < n.majority() {
				n.follow(n.hard.Term, "") // cut off: another one may be elected already
			}
		}
		return
	}
	if n.elapsed >= n.timeout {
		n.campaign(PreCandidate, false)
	}
}

// campaign asks for votes. A pre-vote changes nothing yet: it asks whether an election could be won.
// handed is for one that the leader asked for.
func (n *Node) campaign(role Role, handed bool) {
	n.role, n.lead, n.votes = role, "", map[string]bool{n.cfg.ID: true}
	n.resetTimeout()
	kind, term := PreVote, n.hard.Term+1
	if role == Candidate {
		n.hard.Term, n.hard.Vote = term, n.cfg.ID
		kind = Vote
	}
	if n.won() {
		return
	}
	lastTerm, _ := n.term(n.last())
	for _, id := range n.cfg.Nodes {
		if id != n.cfg.ID {
			n.send(Message{Type: kind, To: id, Term: term, Index: n.last(), LogTerm: lastTerm, Handed: handed})
		}
	}
}

// won goes on to the next stage once a majority said yes.
func (n *Node) won() bool {
	yes := 0
	for _, v := range n.votes {
		if v {
			yes++
		}
	}
	if yes < n.majority() {
		return false
	}
	if n.role == PreCandidate {
		n.campaign(Candidate, false)
		return true
	}
	n.role, n.lead, n.elapsed, n.beat = Leader, n.cfg.ID, 0, 0
	n.peers = map[string]*progress{}
	for _, id := range n.cfg.Nodes {
		if id != n.cfg.ID {
			n.peers[id] = &progress{next: n.last() + 1}
		}
	}
	// Entries of earlier terms are only committed together with one of this term, so it needs one.
	n.append(nil)
	n.broadcast()
	return true
}

func (n *Node) follow(term uint64, leader string) {
	if term > n.hard.Term {
		n.hard.Term, n.hard.Vote = term, ""
	}
	n.role, n.lead, n.peers, n.votes = Follower, leader, nil, nil
	n.endHandOver()
	n.resetTimeout()
}

func (n *Node) broadcast() {
	n.round++
	n.proposed = false
	for _, id := range n.cfg.Nodes {
		if id != n.cfg.ID {
			n.sendLog(id)
		}
	}
}

// sendLog sends what a node lacks as far as known, or just a heartbeat.
func (n *Node) sendLog(id string) {
	p := n.peers[id]
	before, ok := n.term(p.next - 1)
	sure := p.asked > 0 && n.Leads() && n.followed(p.asked)
	if !ok { // compacted away
		snap := n.snap
		n.send(Message{Type: Install, To: id, Snapshot: &snap, Commit: n.commit, Round: n.round, Sure: sure})
		// A big snapshot takes a while. Until it is there, the node should hear that there is a leader,
		// and its answer (that this doesn't match) says that it is there.
		n.send(Message{Type: Append, To: id, Index: n.snap.Index, LogTerm: n.snap.Term, Commit: n.commit, Round: n.round})
		return
	}
	n.send(Message{Type: Append, To: id, Index: p.next - 1, LogTerm: before, Entries: upTo(n.from(p.next, n.cfg.MaxBatch), maxBytes), Commit: n.commit, Round: n.round, Sure: sure})
}

// maxBytes of entries go in one message, or one entry: big ones would keep the heartbeats waiting.
const maxBytes = 128 << 10

func upTo(entries []Entry, bytes int) []Entry {
	for i, e := range entries {
		if bytes -= len(e.Data); bytes < 0 && i > 0 {
			return entries[:i]
		}
	}
	return entries
}

// followed is whether a majority, joining nodes not counted, answered a broadcast from round on.
func (n *Node) followed(round uint64) bool {
	count := 1
	for _, p := range n.peers {
		if (p.asked == 0 || n.pair()) && p.round >= round {
			count++
		}
	}
	return count >= n.majority()
}

// Step takes a message.
func (n *Node) Step(m Message) {
	if m.To != n.cfg.ID || m.From == n.cfg.ID || !slices.Contains(n.cfg.Nodes, m.From) {
		return
	}
	switch m.Type {
	case PreVote, Vote:
		n.vote(m)
		return
	case Hello:
		n.send(Message{Type: HelloAnswer, To: m.From, Index: n.last(), Round: m.Round})
		return
	case HelloAnswer:
		// Not once there was an election, though nothing came of it yet: this node may have voted in it. Nor
		// if the answer is to a hello from before it lost its disk.
		if n.Joining() && m.Index == 0 && m.Term == 0 && m.Round == n.greeting && n.last() == 0 {
			n.empty[m.From] = true
			if len(n.empty) == len(n.cfg.Nodes)-1 {
				n.hard.Joined = true // the first start: nobody has anything to lose
				n.resetTimeout()
			}
		}
		return
	case PreVoteAnswer:
		// A yes carries the term that would begin, a no the other node's own.
		if m.Reject && m.Term > n.hard.Term {
			n.follow(m.Term, "")
		} else if !m.Reject && n.role == PreCandidate && m.Term == n.hard.Term+1 {
			n.votes[m.From] = true
			n.won()
		}
		return
	}
	if m.Term > n.hard.Term {
		n.follow(m.Term, "")
	}
	if m.Term < n.hard.Term {
		// An old leader: the answer tells it so. An old answer is just old.
		if m.Type == Append || m.Type == Install {
			n.send(Message{Type: AppendAnswer, To: m.From, Reject: true, Index: n.last()})
		}
		return
	}
	switch m.Type {
	case VoteAnswer:
		if n.role == Candidate {
			n.votes[m.From] = !m.Reject
			n.won()
		}
	case Append, Install:
		if n.role == Leader {
			return // there is one leader in a term; a message that says otherwise is forged or a bug
		}
		n.follow(m.Term, m.From)
		if m.Type == Append {
			n.accept(m)
		} else if m.Snapshot != nil {
			n.install(*m.Snapshot)
			n.send(Message{Type: AppendAnswer, To: m.From, Index: n.commit, Joining: n.Joining(), Round: m.Round})
			n.caughtUp(m)
		}
	case AppendAnswer:
		if n.role == Leader {
			n.answered(m)
			if n.HandingOver() {
				n.appoint(m.From)
			}
		}
	case TakeOver:
		if n.role == Follower && !n.Joining() {
			n.campaign(Candidate, true)
		}
	}
}

// vote answers a request for a vote or a pre-vote.
func (n *Node) vote(m Message) {
	answer := VoteAnswer
	if m.Type == PreVote {
		answer = PreVoteAnswer
	}
	// Whoever hears a leader keeps it: the one asking has a problem of its own, unless the leader sent it.
	content := !m.Handed && (n.role == Leader || (n.lead != "" && n.elapsed < n.cfg.ElectionTicks))
	if m.Term < n.hard.Term || (content && m.Term > n.hard.Term) || (n.Joining() && !n.pair()) {
		n.send(Message{Type: answer, To: m.From, Reject: true})
		return
	}
	lastTerm, _ := n.term(n.last())
	// The new leader must have everything committed: its log can't be behind a voter's.
	current := m.LogTerm > lastTerm || (m.LogTerm == lastTerm && m.Index >= n.last())
	if m.Type == PreVote {
		if !current || m.Term == n.hard.Term {
			// With this node's own term: the asked for one hasn't begun anywhere.
			n.send(Message{Type: answer, To: m.From, Reject: true})
			return
		}
		n.send(Message{Type: answer, To: m.From, Term: m.Term})
		return
	}
	if m.Term > n.hard.Term {
		n.follow(m.Term, "")
	}
	yes := current && (n.hard.Vote == "" || n.hard.Vote == m.From) && n.role == Follower
	if yes {
		n.hard.Vote = m.From
		n.resetTimeout()
	}
	n.send(Message{Type: answer, To: m.From, Reject: !yes})
}

// accept takes entries from the leader if they join up with the log.
func (n *Node) accept(m Message) {
	if m.Index < n.commit { // late or repeated; what is committed matches
		n.send(Message{Type: AppendAnswer, To: m.From, Index: n.commit, Joining: n.Joining(), Round: m.Round})
		n.caughtUp(m)
		return
	}
	if term, ok := n.term(m.Index); !ok || term != m.LogTerm {
		// Skip the rest of a term that doesn't match instead of trying entry by entry.
		hint := min(m.Index-1, n.last())
		for hint > n.commit {
			if t, _ := n.term(hint); t <= m.LogTerm && (!ok || t != term) {
				break
			}
			hint--
		}
		n.send(Message{Type: AppendAnswer, To: m.From, Reject: true, Index: hint, Joining: n.Joining(), Round: m.Round})
		return
	}
	for _, e := range m.Entries {
		if term, ok := n.term(e.Index); ok {
			if term == e.Term {
				continue // already there: cutting the log here could lose later entries
			}
			n.log = n.log[:e.Index-n.snap.Index-1]
		}
		n.put(e)
	}
	matched := m.Index + uint64(len(m.Entries))
	n.commitTo(min(m.Commit, matched))
	n.send(Message{Type: AppendAnswer, To: m.From, Index: matched, Joining: n.Joining(), Round: m.Round})
	n.caughtUp(m)
}

// caughtUp ends joining once the node has all that the leader knows to be committed. Its vote in this
// term goes to the leader: it may have given it before it lost its state.
func (n *Node) caughtUp(m Message) {
	if n.Joining() && m.Sure && n.commit >= m.Commit && m.Commit > 0 {
		n.hard.Joined, n.hard.Vote = true, m.From
	}
}

func (n *Node) install(s Snapshot) {
	if s.Index <= n.commit {
		return
	}
	if term, ok := n.term(s.Index); ok && term == s.Term {
		n.commitTo(s.Index) // the log has it all: no need to throw the rest away
		return
	}
	n.snap, n.log, n.unsaved = s, nil, 0
	n.commit, n.applied = s.Index, s.Index
	n.newSnap = &s
}

// answered takes a follower's answer to Append or Install.
func (n *Node) answered(m Message) {
	p := n.peers[m.From]
	p.heard = p.heard || !m.Joining || n.pair() // a leader that nobody else can follow isn't one
	p.round = max(p.round, m.Round)
	if !m.Joining {
		p.asked = 0
	} else if p.asked == 0 {
		p.asked = n.round + 1
	}
	if !m.Joining && !m.Reject && m.Index == p.match {
		n.advance() // it counts again
	}
	if m.Reject {
		if m.Joining {
			p.match = 0 // what it had is gone
		}
		if m.Index < p.match || m.Index+1 >= p.next {
			return // an old answer
		}
		p.next = m.Index + 1
		n.sendLog(m.From)
		return
	}
	if m.Index > n.last() {
		return
	}
	more := m.Index > p.match
	p.match = max(p.match, m.Index)
	p.next = max(p.next, p.match+1)
	if more {
		n.advance()
		if p.next <= n.last() {
			n.sendLog(m.From)
		}
	}
}

// advance commits what a majority has.
func (n *Node) advance() {
	matches := []uint64{n.last()}
	for _, p := range n.peers {
		if p.asked > 0 && !n.pair() {
			// It may have confirmed other entries to another leader, and forgotten it.
			matches = append(matches, 0)
			continue
		}
		matches = append(matches, p.match)
	}
	slices.Sort(matches)
	index := matches[len(matches)-n.majority()]
	// Only an entry of this term: one of an earlier term could still be replaced, though a majority has it
	// (figure 8 of the paper). It is committed along with the next one of this term.
	if term, _ := n.term(index); term == n.hard.Term {
		n.commitTo(index)
	}
}

func (n *Node) commitTo(index uint64) { n.commit = max(n.commit, min(index, n.last())) }

// Ready takes what there is to do; the caller does all of it before the next call into the node.
func (n *Node) Ready() Ready {
	if n.proposed && n.role == Leader {
		n.broadcast()
	}
	n.proposed = false
	r := Ready{Messages: n.out, Snapshot: n.newSnap}
	if n.hard != n.savedHard {
		hard := n.hard
		r.HardState = &hard
	}
	if n.unsaved != 0 {
		r.Entries = n.from(n.unsaved, len(n.log))
	}
	if n.commit > n.applied {
		r.Committed = n.from(n.applied+1, int(n.commit-n.applied))
		n.applied = n.commit
	}
	n.out, n.newSnap, n.savedHard, n.unsaved = nil, nil, n.hard, 0
	return r
}

// Compact replaces the log up to index, which must have been applied, with the state it led to.
func (n *Node) Compact(index uint64, state []byte) (Snapshot, error) {
	term, ok := n.term(index)
	if !ok || index > n.applied {
		return Snapshot{}, fmt.Errorf("can't compact up to %d: applied up to %d, compacted up to %d", index, n.applied, n.snap.Index)
	}
	n.log = slices.Clone(n.log[index-n.snap.Index:])
	n.snap = Snapshot{Index: index, Term: term, Data: state}
	return n.snap, nil
}
