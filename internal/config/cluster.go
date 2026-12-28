package config

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
)

// Cluster says which nodes there are. It is the same on all of them but for Node (and perhaps Listen
// and DataDir), which can come from the environment.
type Cluster struct {
	// Node is the name of the node this is.
	Node string `yaml:"node"`
	// Listen is the address for the other nodes, not the web server's.
	Listen string `yaml:"listen"`
	// Secret signs what the nodes tell each other: the same on all of them.
	Secret string `yaml:"secret"`
	// DataDir keeps the history and the votes; every node has its own.
	DataDir string `yaml:"data_dir"`
	// Nodes are all of them, this one too.
	Nodes []Node `yaml:"nodes"`
}

// Node is one member of a cluster.
type Node struct {
	// Name is where it is, like prague: it's on the status page and in alerts.
	Name string `yaml:"name"`
	// URL is where the others reach its cluster.listen.
	URL string `yaml:"url"`
}

// MinSecret is the shortest cluster secret, in characters.
const MinSecret = 16

var nodeName = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,30}[a-z0-9])?$`)

// problems lists what's wrong. The secret is never part of a message.
func (c *Cluster) problems() []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if host, port, err := net.SplitHostPort(c.Listen); err != nil || !isPort(port) || strings.ContainsAny(host, "/ ") {
		add("listen %q isn't an address like :8081", c.Listen)
	}
	if len(c.Secret) < MinSecret {
		add("secret needs at least %d characters, the same on all nodes (openssl rand -hex 32 makes one)", MinSecret)
	}
	if c.DataDir == "" {
		add("data_dir is missing: a node must remember its votes")
	}
	if len(c.Nodes) < 2 {
		add("nodes: list them all, this one too; three are the fewest that can lose one")
	}
	names, urls := map[string]bool{}, map[string]bool{}
	for i, n := range c.Nodes {
		where := fmt.Sprintf("nodes[%d]", i)
		if !nodeName.MatchString(n.Name) {
			add("%s: name %q isn't one like prague or eu-west-1 (up to 32 lower case letters, digits and dashes)", where, n.Name)
		} else {
			where = fmt.Sprintf("node %q", n.Name)
			if names[n.Name] {
				add("%s: is there twice", where)
			}
		}
		names[n.Name] = true
		u, err := url.Parse(n.URL)
		switch {
		case err != nil || !isHTTPURL(n.URL):
			add("%s: url isn't an http(s) URL", where) // not shown: it may hold a password
		case u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(u.Path, "/"):
			add("%s: url must be like http://10.0.0.1:8081, without a user, a ? or a slash at the end", where)
		case urls[n.URL]:
			add("%s: another node has the same url", where)
		}
		urls[n.URL] = true
	}
	if !names[c.Node] {
		add("node %q isn't in nodes: it says which of them this one is", c.Node)
	}
	return problems
}
