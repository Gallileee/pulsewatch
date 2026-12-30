# The leader hands over before it stops

Date: 2026-12-30.

## Problem

Updating a cluster means restarting its nodes one after another. When the leader goes, the others notice only by its
silence: an election starts 2 to 4 seconds later. Meanwhile there is no verdict, no alert, and a job's call waits.
A crash can't be known in advance. A normal stop can.

## Change

- `internal/raft`: `Node.HandOver()` starts it, `Node.HandingOver()` says whether it is still going on (leadership
  transfer, section 3.10 of Ongaro's thesis). A new message, `take-over`, and `Message.Handed` on the votes that follow it.
- `internal/cluster`: `Run` hands over after the last alert is settled, and leaves when another node leads or after
  a time limit.
- A new leader gets the pings that nobody has answered yet at once, not at the next try 2 seconds later. This helps after
  a crash as well.

## Decisions

- **Only to a node that has the whole log,** or it would lose the election and nobody would lead for longer than without this.
  The leader takes no new entries while it hands over, so that a follower can catch up.
- **Only when the others are a majority without this node.** Otherwise the new leader could decide nothing. So a cluster of
  two never hands over. Who is there is asked anew: an answer from before says nothing about now.
- **One node is asked, and only that one.** Two would split the votes. The order is repeated with each answer of that
  node, since a message may get lost; it is void in a later term.
- **`Handed` skips the rule that whoever hears a leader refuses others.** That rule keeps a node with a bad connection
  from deposing a good leader; here the leader itself asked for it. All that makes a vote safe stays: one per term, and
  only for a log that isn't behind.
- **It is given up after an election timeout,** and the leader goes on. A node of an older version ignores the order, so
  the first update to this version is as slow as before, and nothing breaks: no change to the log's format.
- **Alerts first.** One that is being sent is waited for (up to 10 seconds, as before) and noted in the log, or the next
  leader would send it again.
- Not done: moving the leadership on demand, or to a chosen node. Nobody asked for it.

## Tasks

Each begins with the tests, which have to fail first.

1. **raft.** `raft_test.go`: a leader hands over to the one that has everything, not to one that is behind, joining or
   silent; not without a majority of others; it gives up and takes proposals again; a voter that hears its leader refuses a
   plain vote and gives a handed one; a lagging voter refuses a handed one too. `sim_test.go`: leaders hand over at random
   among all the other faults; in a calm cluster the term goes up by exactly one and nothing committed is lost.
2. **cluster.** `handover_test.go`: the leader is stopped and another one leads before an election could have begun; the stop
   of a follower, of a node of two and of the last one there takes no longer than before; an alert in flight comes once;
   a ping in the middle of it is taken once.
3. **Real processes.** `TestChaosRollingUpdate`: all three nodes restarted one after another by a normal stop during an outage,
   with a job calling all the time: one alert, no lost call, and the time without a leader is logged and bounded.
4. README, docs/cluster.md, CHANGELOG, PROGRESS.

## Acceptance criteria

1. After a normal stop of the leader the others follow a new one in less than the shortest election timeout (2 seconds).
2. The simulation of 30,000 failing clusters passes with handovers in it, and catches deliberate mistakes in them.
3. No alert twice, none lost, no ping lost in a rolling update of real processes.
4. A node of v0.14.0 in the cluster doesn't break: the stop takes 2 seconds longer at most.
