package web

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/Gallileee/pulsewatch/internal/cluster"
	"github.com/Gallileee/pulsewatch/internal/notify"
)

// ClusterView is the nodes on the page.
type ClusterView struct {
	cluster.Status
	// Notes say what someone should look at.
	Notes []string `json:"notes"`
}

// clockOff is how far apart two nodes' clocks may be before the page says so.
const clockOff = 5 * time.Second

func (p *Page) addCluster(c Cluster, now time.Time) {
	v := &ClusterView{Status: c.Status(), Notes: []string{}}
	p.Cluster = v
	for i := range p.Targets {
		p.Targets[i].Locations = c.Seen(p.Targets[i].ID)
	}
	if !v.Majority {
		// What the page has isn't wrong, but nobody checks whether it still is so.
		p.Overall = Overall{"unknown", "Not up to date"}
		note := fmt.Sprintf("%s can't reach a majority of the nodes, so this is how things were %s ago.", v.Node, notify.Duration(max(now.Sub(v.Since), 0)))
		up := 0
		for _, n := range v.Nodes {
			if n.Up {
				up++
			}
		}
		switch {
		case v.Joining:
			note = fmt.Sprintf("%s has no history yet and waits for the other nodes. The first start needs all of them.", v.Node)
		case up > len(v.Nodes)/2:
			note = fmt.Sprintf("%s has no leader to follow, so this is how things were %s ago.", v.Node, notify.Duration(max(now.Sub(v.Since), 0)))
		}
		v.Notes = append(v.Notes, note)
	}
	for _, n := range v.Nodes {
		if !n.Up || n.Name == v.Node {
			continue
		}
		if off := time.Duration(n.ClockOffset * float64(time.Second)); off.Abs() >= clockOff {
			v.Notes = append(v.Notes, fmt.Sprintf("The clocks of %s and %s are %s apart.", v.Node, n.Name, notify.Duration(off.Abs())))
		}
		if n.OtherTargets {
			v.Notes = append(v.Notes, fmt.Sprintf("%s and %s have different targets or intervals in their config files.", v.Node, n.Name))
		}
	}
}

// writeClusterMetrics adds the cluster to the Prometheus metrics.
func writeClusterMetrics(w io.Writer, s cluster.Status) error {
	var b strings.Builder
	gauge := func(name, help string) { fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n", name, help, name) }
	number := map[bool]int{true: 1}
	gauge("pulsewatch_cluster_majority", "Whether this node is in touch with a majority of the nodes: without one no check counts and no alert goes out.")
	fmt.Fprintf(&b, "pulsewatch_cluster_majority %d\n", number[s.Majority])
	gauge("pulsewatch_cluster_leader", "Whether this node leads the cluster.")
	fmt.Fprintf(&b, "pulsewatch_cluster_leader %d\n", number[s.Leader == s.Node])
	gauge("pulsewatch_cluster_alerts_waiting", "Alerts that haven't gone to everyone yet.")
	fmt.Fprintf(&b, "pulsewatch_cluster_alerts_waiting %d\n", s.Waiting)
	gauge("pulsewatch_cluster_node_up", "Whether this node hears the other one.")
	for _, n := range s.Nodes {
		fmt.Fprintf(&b, "pulsewatch_cluster_node_up{node=%q} %d\n", n.Name, number[n.Up])
	}
	gauge("pulsewatch_cluster_clock_offset_seconds", "How far the other node's clock is from this node's.")
	for _, n := range s.Nodes {
		fmt.Fprintf(&b, "pulsewatch_cluster_clock_offset_seconds{node=%q} %g\n", n.Name, cmp.Or(math.Round(n.ClockOffset*1000)/1000, 0))
	}
	_, err := io.WriteString(w, b.String())
	return err
}
