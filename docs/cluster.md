# Several Pulsewatches as one

One Pulsewatch is one place. When its machine dies, nobody hears about anything. When only its own
network fails, everything looks down and every alert is false. A cluster is three or more of them in
different places that check the same targets, agree on what they saw and keep one history.

![A cluster's status page](cluster.png)

## Setting one up

Give every node the same config file with a `cluster:` block, and tell each which one it is:

```yaml
cluster:
  node: ${PULSEWATCH_NODE}      # prague on one, frankfurt on another
  listen: ":8081"               # for the other nodes; not the status page's port
  secret: ${PULSEWATCH_SECRET}  # the same on all of them: openssl rand -hex 32
  data_dir: cluster             # each node's own; the history is in it
  nodes:
    - {name: prague, url: "http://10.0.0.1:8081"}
    - {name: frankfurt, url: "http://10.0.0.2:8081"}
    - {name: helsinki, url: "http://10.0.0.3:8081"}
```

Start them all: the first start needs every node, later ones only a majority. Then any node's status page
is the status page. [examples/cluster](../examples/cluster) runs three on one machine with Compose.

- **A Pulsewatch that you have becomes one of the nodes:** stop it, and leave its `data_file` in the config. The
  cluster takes the history over, with an outage that is going on, and every node has it. Its first verdicts wait
  for that, a few seconds, or longer with hundreds of targets and slow lines. The other nodes may have
  the same line without the file. This happens once: later the file isn't read any more, and can go. If several nodes
  have one, the first to come wins. A file that can't be read stops the node, so that the history isn't
  silently missing.
- `-once` doesn't work with it: the nodes have to keep running.
- The nodes may be reached under different URLs from different places, so `url` may differ in each file.

| Nodes | Work while | Can lose |
| --- | --- | --- |
| 2 | both are there | none: this only helps against false alerts |
| 3 | 2 are there | 1 |
| 5 | 3 are there | 2 |

## What it does

- **A target is down when a majority of all nodes saw it down.** If fewer did, it is degraded, with "down
  from 1 of 3 locations: ..." as the message, and nobody is woken up. The card shows what each node saw.
- **An outage makes one incident and one alert,** also when the leader dies in the middle of it. An alert
  waits in the shared history until it has gone out, so the next leader sends what the last one couldn't.
  It may come twice when a leader is killed, or cut off, after sending an alert and before the others know
  that it did. A webhook can tell by `kind` and `incident.id`, which are the same in both.
- **The nodes watch each other.** One that is silent for about a minute is an incident with an alert:
  "Pulsewatch in helsinki is down: no word from it".
- **A node that can't reach a majority says so.** Its page shows "Not up to date", `/healthz` answers 503,
  and after three minutes it sends an alert of its own, since by then outages go unnoticed.
- **A node that was away catches up,** also from an empty disk.

An alert that no server takes is tried again for an hour, and then given up. If the server only doesn't answer in
time, it may have taken it, and then the leader stops after four tries, as a single Pulsewatch does.

## Heartbeats

A cron job calls any one node ([Heartbeats](../README.md#heartbeats)). To go on when that one is away, let it try
the next:

```bash
ping() { curl -fsS -m 10 -H @/etc/pulsewatch-backup "https://$1/ping/nightly-backup/$code"; }
/usr/local/bin/backup.sh; code=$?
for wait in 0 5 10 20 40 60; do   # over two minutes, as curl --retry 7 does with one address
  sleep $wait
  ping prague.example.com || ping frankfurt.example.com || ping helsinki.example.com && break
done
```

- **The answer `ok` means that a majority of the nodes has the call,** so it can't get lost any more. The node
  hands it to the leader, who puts it into the log. If the leader dies on the way, the node hands it to the next one;
  should it get into the log twice, it counts once.
- **A node without a majority answers 503** and remembers nothing, so the job tries again there or goes to
  another one. While a new leader is chosen, a call waits, up to 8 seconds.
- **The leader alone judges the jobs,** by what is in the log: the other nodes asked nobody, so there is
  nothing to vote about, and the card shows no locations.
- **While there was no majority,** no node took calls. That time doesn't count against a job, as if a
  single Pulsewatch had been off: after more than 90 seconds without a majority a job has until its next run, and through
  a shorter time the tries above last. So a job should go on trying for two minutes.
- `period`, or `schedule` and `time_zone`, and `grace` should be the same in every config; while they differ, the page says so.

## Security

The nodes talk over HTTP. Every message is signed with the secret (HMAC-SHA256 over the sender, the
receiver, a number and the body), so nobody without it can take part, or send again what they recorded. The messages aren't encrypted: they hold what the
status page shows and the names of your targets. Over the internet, put them in a VPN such as WireGuard,
or behind a proxy with TLS and give its `https://` address as `url`.

The names of the nodes are public, on the status page. Their addresses aren't.

## Running it

- **A new config:** change it on one node after another (SIGHUP or a restart). The leader's config decides
  about thresholds, maintenance and alerts. While the targets or their intervals differ, the page says so; a target
  that only the leader lacks isn't judged until it has it. The history of a target is dropped when no node
  has it any more.
- **A new version:** update one node after another, and wait until each is back. The order doesn't matter: a leader that
  is stopped hands over first, which takes a few round trips between the nodes, so no check, alert or call is held up. It needs
  a normal stop (`systemctl stop`, `docker stop`, Ctrl+C); after `kill -9` or a crash the others choose a new leader
  within 2 to 4 seconds. If a version ever changes the log's format, its notes say so; an older node stops rather
  than misread it.
- **The first heartbeat:** update every node to a version that knows them first. An older one stops when it finds a
  call in the log.
- **The first `schedule`:** the same again. A version before v0.16.0 refuses a config with one, and stops when it finds one in the log.
- **More or fewer nodes:** one at a time. Stop all, change `nodes` in every file, and start them. A new node
  starts empty and catches up; wait until it shows the history before you add another.
- **A node lost its disk:** start it with an empty `data_dir`. It gets the history from the leader and doesn't
  vote until it has it. While another one of three is away too, it has to wait: the missing one may have what it
  forgot.
- **A majority lost their disks:** the ones that are left can't tell whether they have everything, so they
  don't go on by themselves, and send an alert after three minutes. To go on with what is left, stop all nodes,
  copy the `data_dir` of the one with the latest history to the others, and start them.
- **`the cluster's log: ... damaged`:** something changed the file. Move `data_dir` away and start the node
  empty, as above.
- **Different intervals:** a target that the nodes check at different intervals gets a verdict at the longest.
- **Clocks:** the nodes use the median of their clocks, so one wrong clock changes nothing. The page tells about
  one that is off by 5 seconds or more.

`/metrics` has `pulsewatch_cluster_majority`, `pulsewatch_cluster_leader`,
`pulsewatch_cluster_node_up{node}`, `pulsewatch_cluster_alerts_waiting` and
`pulsewatch_cluster_clock_offset_seconds{node}`. The counts of checks begin at zero with each start, and are the
cluster's verdicts, one per interval, not the node's own checks.

## How it works

`internal/raft` is the [Raft](https://raft.github.io/raft.pdf) algorithm: a log that is the same on all nodes as
long as a majority of them is there. It is written as a pure state machine. Ticks, messages and proposals go in;
what to save, send and apply comes out. It has no goroutines, clocks, files or sockets, so
[sim_test.go](../internal/raft/sim_test.go) can run thousands of clusters, each with its own weather of lost, late,
repeated and reordered messages, splits, crashes between two writes and wiped disks, and check after every step
that no two nodes ever disagree. A failure is a seed that fails again:

```bash
RAFT_SEEDS=20000 go test ./internal/raft -run EveryFault     # more clusters
RAFT_SEED=27 go test ./internal/raft -run EveryFault         # that one again
```

A leader that stops hands over (section 3.10 of [Ongaro's thesis](https://github.com/ongardie/dissertation)): it takes no
more entries, waits until a majority of the *others* answers and one of them has the whole log, and tells that one to
hold an election at once. The others vote for it although they still hear the old leader, which they otherwise never do.
If an alert is on its way, it is sent and noted in the log first, or the next leader would send it again.

The log doesn't hold what each node saw but the verdicts, about one per target and interval, each with all
that decides what follows from it: the thresholds, the maintenance, the time. Applying one is what a single
Pulsewatch does with a check, so all nodes come to the same history and incidents. Now and then the log is
replaced with a snapshot of the history.

The log is synced to the disk before a node confirms anything. A line that a crash cut short is dropped (nobody
was told about it); damage anywhere else stops the node, since voting with a log that lost confirmed entries
could change what was agreed on.

`PULSEWATCH_CHAOS=1 go test ./cmd/pulsewatch -run Chaos -v` starts three real processes and kills the leader in
an outage, takes its disk away, cuts a node off, removes the majority, and updates all nodes one after another. CI does it
for every change.
