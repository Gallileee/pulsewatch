package raft

import (
	"errors"
	"testing"
)

// orders are the nodes that a leader told to take over.
func orders(r Ready) (to []string) {
	for _, m := range r.Messages {
		if m.Type == TakeOver {
			to = append(to, m.To)
		}
	}
	return to
}

// answers are what a leader of term 4 hears from a follower that has the log up to index.
func answers(n *Node, from string, index uint64) {
	n.Step(Message{Type: AppendAnswer, From: from, To: "a", Term: 4, Index: index, Round: n.round})
}

func leaderOfFive(t *testing.T) *Node {
	t.Helper()
	return elected(t, HardState{Term: 3, Joined: true}, []Entry{{Index: 1, Term: 1}, {Index: 2, Term: 2}})
}

func TestALeaderHandsOverToOneThatHasEverything(t *testing.T) {
	n := leaderOfFive(t)
	n.HandOver()
	n.Ready()
	answers(n, "b", 2) // it lacks the last entry
	n.Step(Message{Type: AppendAnswer, From: "c", To: "a", Term: 4, Index: 3, Round: n.round, Joining: true})
	answers(n, "d", 3)
	if to := orders(n.Ready()); to != nil {
		t.Fatalf("with two of five there, it told %v to take over", to)
	}
	answers(n, "e", 3)
	if to := orders(n.Ready()); len(to) != 1 || to[0] == "b" || to[0] == "c" {
		t.Fatalf("it told %v to take over, want d or e", to)
	}
}

func TestTheOrderToTakeOverIsRepeatedToTheSameNodeOnly(t *testing.T) {
	n := leaderOfFive(t)
	n.HandOver()
	n.Ready()
	for _, id := range []string{"b", "c", "d"} {
		answers(n, id, 3)
	}
	first := orders(n.Ready())
	if len(first) != 1 {
		t.Fatalf("it told %v to take over", first)
	}
	for _, id := range []string{"b", "c", "d", "e"} { // two candidates would split the votes
		answers(n, id, 3)
	}
	if again := orders(n.Ready()); len(again) != 1 || again[0] != first[0] {
		t.Errorf("first it told %v, then %v", first, again)
	}
}

func TestAnAnswerFromBeforeSaysNothingAboutWhoIsThereNow(t *testing.T) {
	n := leaderOfFive(t)
	before := n.round
	n.HandOver()
	n.Ready()
	for _, id := range []string{"b", "c", "d", "e"} {
		n.Step(Message{Type: AppendAnswer, From: id, To: "a", Term: 4, Index: 3, Round: before})
	}
	if to := orders(n.Ready()); to != nil {
		t.Errorf("it told %v to take over", to)
	}
}

func TestAHandOverThatNobodyTakesIsGivenUp(t *testing.T) {
	n := leaderOfFive(t)
	n.HandOver()
	if _, err := n.Propose([]byte("x")); !errors.Is(err, ErrHandingOver) {
		t.Errorf("a proposal during it: %v", err)
	}
	for range 4 {
		n.Tick()
		for _, id := range []string{"b", "c", "d"} {
			answers(n, id, 3)
		}
		n.HandOver() // asking again doesn't make it longer
	}
	if !n.HandingOver() {
		t.Fatal("given up before the time")
	}
	n.Tick()
	if n.HandingOver() || n.Role() != Leader {
		t.Fatalf("handing over: %v, a %s", n.HandingOver(), n.Role())
	}
	if _, err := n.Propose([]byte("x")); err != nil {
		t.Errorf("a proposal after it: %v", err)
	}
}

func TestOnlyALeaderHandsOver(t *testing.T) {
	n, err := New(Config{ID: "a", Nodes: []string{"a", "b", "c"}, ElectionTicks: 5, HeartbeatTicks: 1, Random: func(int) int { return 0 }}, HardState{Term: 3, Joined: true}, Snapshot{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n.HandOver(); n.HandingOver() || !n.Ready().Empty() {
		t.Error("a follower hands over")
	}
}

// follower is b of three, which has heard its leader a in term 3.
func follower(t *testing.T, joined bool) *Node {
	t.Helper()
	n, err := New(Config{ID: "b", Nodes: []string{"a", "b", "c"}, ElectionTicks: 5, HeartbeatTicks: 1, Random: func(int) int { return 0 }},
		HardState{Term: 3, Joined: joined}, Snapshot{}, []Entry{{Index: 1, Term: 1}, {Index: 2, Term: 3}})
	if err != nil {
		t.Fatal(err)
	}
	n.Step(Message{Type: Append, From: "a", To: "b", Term: 3, Index: 2, LogTerm: 3})
	n.Ready()
	return n
}

func TestWhoIsToldToTakeOverAsksForVotesAtOnce(t *testing.T) {
	n := follower(t, true)
	n.Step(Message{Type: TakeOver, From: "a", To: "b", Term: 2})
	if n.Role() != Follower {
		t.Fatal("it follows an order from an earlier term")
	}
	n.Step(Message{Type: TakeOver, From: "a", To: "b", Term: 3})
	r := n.Ready()
	if n.Role() != Candidate || n.Term() != 4 || r.HardState == nil || r.HardState.Vote != "b" || len(r.Messages) != 2 {
		t.Fatalf("a %s in term %d: %+v", n.Role(), n.Term(), r)
	}
	for _, m := range r.Messages {
		if m.Type != Vote || !m.Handed {
			t.Errorf("it sends %+v", m)
		}
	}
	n.Step(Message{Type: TakeOver, From: "a", To: "b", Term: 3})
	if n.Term() != 4 {
		t.Error("the same order twice makes two elections")
	}
}

func TestANodeThatMayNotVoteDoesntTakeOver(t *testing.T) {
	n := follower(t, false)
	n.Step(Message{Type: TakeOver, From: "a", To: "b", Term: 3})
	if n.Role() != Follower || n.Term() != 3 {
		t.Errorf("a %s in term %d", n.Role(), n.Term())
	}
}

func TestAVoterThatHearsItsLeaderFollowsAHandOverOnly(t *testing.T) {
	for _, c := range []struct {
		what   string
		vote   Message
		accept bool
	}{
		{"a plain vote", Message{Index: 2, LogTerm: 3}, false},
		{"a handed one", Message{Index: 2, LogTerm: 3, Handed: true}, true},
		{"a handed one for a log that is behind", Message{Index: 1, LogTerm: 1, Handed: true}, false},
	} {
		n := follower(t, true)
		c.vote.Type, c.vote.From, c.vote.To, c.vote.Term = Vote, "c", "b", 4
		n.Step(c.vote)
		r := n.Ready()
		if len(r.Messages) != 1 || r.Messages[0].Reject == c.accept {
			t.Errorf("%s: %+v", c.what, r.Messages)
		}
	}
}

func TestInAHandOverTheTermGoesUpByOneAndNothingIsLost(t *testing.T) {
	for seed := range int64(200) {
		s, old := calm(t, seed, 3+2*int(seed%2))
		for range 60 {
			if err := s.step(); err != nil {
				t.Fatal(err)
			}
		}
		if old.node.Role() != Leader {
			continue
		}
		term, before := old.node.Term(), len(s.committed)
		old.node.HandOver()
		steps := 0
		for ; old.node.Role() == Leader && steps < 60; steps++ {
			old.node.HandOver() // again, if the network was too slow for the first one
			if err := s.step(); err != nil {
				t.Fatalf("seed %d: %v", seed, err)
			}
		}
		if old.node.Role() == Leader || old.node.HandingOver() || old.node.Term() != term+1 {
			t.Fatalf("seed %d: after %d steps the old one is a %s in term %d, was in %d", seed, steps, old.node.Role(), old.node.Term(), term)
		}
		for range 30 {
			if err := s.step(); err != nil {
				t.Fatalf("seed %d: %v", seed, err)
			}
		}
		if s.leaders[term+1] == "" || s.leaders[term+1] == old.id || len(s.committed) <= before {
			t.Errorf("seed %d: %q leads term %d, %d entries, %d before", seed, s.leaders[term+1], term+1, len(s.committed), before)
		}
	}
}
