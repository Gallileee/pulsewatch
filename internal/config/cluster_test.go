package config

import (
	"strings"
	"testing"
)

const clusterConfig = `
targets:
  - {name: Web, url: "https://example.com"}
cluster:
  node: ${NODE}
  listen: ":8081"
  secret: ${SECRET}
  data_dir: data
  nodes:
    - {name: prague, url: "http://10.0.0.1:8081"}
    - {name: frankfurt, url: "http://10.0.0.2:8081"}
    - {name: helsinki, url: "https://pulse.example.com/helsinki"}
`

func TestCluster(t *testing.T) {
	t.Setenv("NODE", "prague")
	t.Setenv("SECRET", "0123456789abcdef")
	cfg, err := Parse([]byte(clusterConfig))
	if err != nil {
		t.Fatal(err)
	}
	if c := cfg.Cluster; c.Node != "prague" || c.Secret != "0123456789abcdef" || len(c.Nodes) != 3 || c.Nodes[2].URL != "https://pulse.example.com/helsinki" {
		t.Errorf("%+v", cfg.Cluster)
	}
}

func TestClusterProblems(t *testing.T) {
	t.Setenv("NODE", "prague")
	t.Setenv("SECRET", "S3CRETS3CRETS3CRET")
	for want, change := range map[string][2]string{
		`node "vienna" isn't in nodes`:                {"${NODE}", "vienna"},
		`listen "8081" isn't an address`:              {`":8081"`, `"8081"`},
		`secret needs at least 16 characters`:         {"${SECRET}", "S3CRET"},
		`data_dir is missing`:                         {"data_dir: data", "data_dir: "},
		`node "prague": is there twice`:               {"frankfurt", "prague"},
		`name "Frank furt" isn't one like`:            {"frankfurt", "Frank furt"},
		`node "frankfurt": url isn't an http(s) URL`:  {"http://10.0.0.2:8081", "10.0.0.2:8081"},
		`node "frankfurt": url must be like`:          {"http://10.0.0.2:8081", "http://me:S3CRET@10.0.0.2:8081"},
		`node "frankfurt": another node has the same`: {"10.0.0.2", "10.0.0.1"},
		`data_file is for a single Pulsewatch`:        {"targets:", "data_file: x.json\ntargets:"},
	} {
		text := strings.Replace(clusterConfig, change[0], change[1], 1)
		if text == clusterConfig {
			t.Fatalf("%q isn't in the config", change[0])
		}
		_, err := Parse([]byte(text))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		} else if strings.Contains(err.Error(), "S3CRET") {
			t.Errorf("a secret in %v", err)
		}
	}
	few := clusterConfig[:strings.Index(clusterConfig, "    - {name: frankfurt")]
	if _, err := Parse([]byte(few)); err == nil || !strings.Contains(err.Error(), "three are the fewest") {
		t.Errorf("one node: %v", err)
	}
}
