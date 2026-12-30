package raft

import (
	"fmt"
	"testing"
)

// elected makes "a" the leader of five, from a saved state.
func elected(t *testing.T, hard HardState, entries []Entry) *Node {
	t.Helper()
	n, err := New(Config{ID: "a", Nodes: []string{"a", "b", "c", "d", "e"}, ElectionTicks: 5, HeartbeatTicks: 1, Random: func(int) int { return 0 }}, hard, Snapshot{}, entries)
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		n.Tick()
	}
	for _, kind := range []Type{PreVoteAnswer, VoteAnswer} {
		for _, id := range []string{"b", "c"} {
			n.Step(Message{Type: kind, From: id, To: "a", Term: hard.Term + 1})
		}
	}
	if n.Role() != Leader {
		t.Fatalf("it is a %s", n.Role())
	}
	n.Ready()
	return n
}

func TestAnEntryOfAnEarlierTermIsntCommittedByCounting(t *testing.T) {
	// Figure 8 of the paper: a majority has entry 2 of term 2, and a node with an entry of term 3 there
	// could still be elected and replace it. Only an entry of this term settles it.
	n := elected(t, HardState{Term: 3, Joined: true}, []Entry{{Index: 1, Term: 1}, {Index: 2, Term: 2}})
	for _, id := range []string{"b", "c"} {
		n.Step(Message{Type: AppendAnswer, From: id, To: "a", Term: 4, Index: 2})
	}
	if n.Commit() != 0 || n.Leads() {
		t.Fatalf("committed up to %d, leads: %v", n.Commit(), n.Leads())
	}
	for _, id := range []string{"b", "c"} {
		n.Step(Message{Type: AppendAnswer, From: id, To: "a", Term: 4, Index: 3})
	}
	if n.Commit() != 3 || !n.Leads() {
		t.Errorf("committed up to %d, want 3 with the entry of this term", n.Commit())
	}
}

func TestNoVoteForALogThatIsBehind(t *testing.T) {
	for _, c := range []struct {
		term, index uint64
		yes         bool
	}{{2, 2, true}, {2, 3, true}, {3, 1, true}, {2, 1, false}, {1, 9, false}} {
		n, err := New(Config{ID: "a", Nodes: []string{"a", "b", "c"}, ElectionTicks: 5, HeartbeatTicks: 1, Random: func(int) int { return 0 }},
			HardState{Term: 3, Joined: true}, Snapshot{}, []Entry{{Index: 1, Term: 1}, {Index: 2, Term: 2}})
		if err != nil {
			t.Fatal(err)
		}
		n.Step(Message{Type: Vote, From: "b", To: "a", Term: 4, LogTerm: c.term, Index: c.index})
		r := n.Ready()
		if len(r.Messages) != 1 || r.Messages[0].Reject == c.yes {
			t.Errorf("last entry %d of term %d: %+v", c.index, c.term, r.Messages)
		}
		if voted := r.HardState != nil && r.HardState.Vote == "b"; voted != c.yes {
			t.Errorf("the saved vote is %+v", r.HardState)
		}
	}
}

func TestTheLeaderForgetsWhatANodeWithoutItsDiskHad(t *testing.T) {
	n := elected(t, HardState{Term: 3, Joined: true}, []Entry{{Index: 1, Term: 1}, {Index: 2, Term: 2}})
	n.Step(Message{Type: AppendAnswer, From: "b", To: "a", Term: 4, Index: 3})
	n.Ready()
	// An old no from before is ignored, one from a node that lost its disk isn't.
	n.Step(Message{Type: AppendAnswer, From: "b", To: "a", Term: 4, Reject: true, Index: 0})
	if r := n.Ready(); len(r.Messages) != 0 {
		t.Fatalf("it answered an old message: %+v", r.Messages)
	}
	n.Step(Message{Type: AppendAnswer, From: "b", To: "a", Term: 4, Reject: true, Index: 0, Joining: true})
	if r := n.Ready(); len(r.Messages) != 1 || len(r.Messages[0].Entries) != 3 {
		t.Fatalf("it doesn't send the log again: %+v", r.Messages)
	}
	// What it had doesn't count any more: with c that is two of five.
	n.Step(Message{Type: AppendAnswer, From: "c", To: "a", Term: 4, Index: 3})
	if n.Commit() != 0 {
		t.Errorf("committed up to %d", n.Commit())
	}
}

// The leader a is suspended (a VM that is paused or moved). b and c elect b and commit an entry. c then
// loses its disk and restarts while b can't reach it, and a wakes up, still thinking that it leads.
func TestAWipedNodeBelievesAnOldLeader(t *testing.T) {
	ids := []string{"a", "b", "c"}
	nodes := map[string]*Node{}
	mk := func(id string, k int) *Node {
		n, err := New(Config{ID: id, Nodes: ids, ElectionTicks: 20, HeartbeatTicks: 3, Random: func(int) int { return k }}, HardState{}, Snapshot{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	for i, id := range ids {
		nodes[id] = mk(id, i*5)
	}
	off := map[string]bool{} // no messages, no ticks
	committed := map[uint64]map[string]string{}
	round := func() {
		for _, id := range ids {
			if !off[id] {
				nodes[id].Tick()
			}
		}
		for busy := true; busy; {
			busy = false
			for _, id := range ids {
				r := nodes[id].Ready()
				for _, e := range r.Committed {
					if committed[e.Index] == nil {
						committed[e.Index] = map[string]string{}
					}
					committed[e.Index][fmt.Sprintf("term %d %q", e.Term, e.Data)] += id
				}
				for _, m := range r.Messages {
					if !off[m.From] && !off[m.To] {
						busy = true
						nodes[m.To].Step(m)
					}
				}
			}
		}
	}
	for nodes["a"].Role() != Leader {
		round()
	}
	for range 5 {
		round()
	}
	off["a"] = true
	for nodes["b"].Role() != Leader && nodes["c"].Role() != Leader {
		round()
	}
	if nodes["b"].Role() != Leader {
		t.Fatal("c leads")
	}
	_, _ = nodes["b"].Propose([]byte("the outage of web"))
	for range 5 {
		round()
	}
	nodes["c"] = mk("c", 10) // its disk is gone
	off["a"], off["b"] = false, true
	resumed := 0
	for range 19 { // less than ElectionTicks: a hasn't counted yet who is there
		round()
		resumed++
	}
	t.Logf("a: %s term %d; c: joining %v, commit %d", nodes["a"].Role(), nodes["a"].Term(), nodes["c"].Joining(), nodes["c"].Commit())
	_, _ = nodes["a"].Propose([]byte("web is up"))
	for range 100 {
		round()
	}
	for i, m := range committed {
		if len(m) > 1 {
			t.Errorf("entry %d was committed as two different things: %v", i, m)
		}
	}
}

// A node votes in the first election of all and loses its disk before anything is committed. If it took that
// for the first start, it would vote again in the same term, and the term could have two leaders.
func TestANodeThatVotedInTheFirstElectionAndLostItsDiskDoesntVoteAgain(t *testing.T) {
	number := 0
	start := func(id string) *Node {
		number++
		n, err := New(Config{ID: id, Nodes: []string{"a", "b", "c"}, ElectionTicks: 5, HeartbeatTicks: 1, Random: func(int) int { return number }}, HardState{}, Snapshot{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	// hello is what node says to other, and what that answers.
	hello := func(node, other *Node) (answer Message) {
		for _, m := range node.Ready().Messages {
			if m.To == other.cfg.ID {
				other.Step(m)
			}
		}
		for _, m := range other.Ready().Messages {
			if m.Type == HelloAnswer {
				answer = m
			}
		}
		return answer
	}
	a, c := start("a"), start("c")
	late := hello(start("b"), a)

	b := start("b")
	b.Step(late)
	b.Step(Message{Type: HelloAnswer, From: "c", To: "b", Round: b.greeting})
	if !b.Joining() {
		t.Error("an answer to an earlier start of the node counts")
	}
	b = start("b")
	a.hard = HardState{Term: 1, Vote: "a", Joined: true} // it asked b for its vote, and the log is still empty
	b.Step(hello(b, a))
	b.Step(Message{Type: HelloAnswer, From: "c", To: "b", Round: b.greeting})
	if !b.Joining() {
		t.Error("it joins as if nobody had voted yet")
	}
	b = start("b")
	a.hard = HardState{}
	b.Step(hello(b, a))
	b.sayHello()
	b.Step(hello(b, c))
	if b.Joining() {
		t.Error("it doesn't join at the first start")
	}
}
