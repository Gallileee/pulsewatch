package config

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const secret = "0123456789abcdef-secret"

func heartbeat(lines string) string {
	return "targets:\n  - name: Backup\n    type: heartbeat\n" + lines
}

func TestAHeartbeat(t *testing.T) {
	t.Setenv("BACKUP_SECRET", secret)
	cfg, err := Parse([]byte(heartbeat("    period: 24h\n    secret: ${BACKUP_SECRET}\n    max_run: 2h\n")))
	if err != nil {
		t.Fatal(err)
	}
	target := cfg.Targets[0]
	if time.Duration(target.Grace) != time.Hour || time.Duration(target.Interval) != time.Minute || time.Duration(target.MaxRun) != 2*time.Hour {
		t.Errorf("grace %v, interval %v, max_run %v", target.Grace, target.Interval, target.MaxRun)
	}
	if target.SecretSum != sha256.Sum256([]byte(secret)) {
		t.Error("not the secret's sum")
	}
	if text := fmt.Sprintf("%+v", cfg); strings.Contains(text, secret) {
		t.Error("the config still has the secret in clear")
	}
}

func TestASecretFromAFile(t *testing.T) {
	path := filepath.ToSlash(filepath.Join(t.TempDir(), "secret"))
	if err := os.WriteFile(path, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DIRECTORY", filepath.ToSlash(filepath.Dir(path)))
	cfg, err := Parse([]byte(heartbeat("    period: 1h\n    secret_file: ${DIRECTORY}/secret\n")))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Targets[0].SecretSum != sha256.Sum256([]byte(secret)) {
		t.Error("not the file's secret")
	}
}

func TestHeartbeatProblems(t *testing.T) {
	long := filepath.ToSlash(filepath.Join(t.TempDir(), "long"))
	if err := os.WriteFile(long, []byte(strings.Repeat("x", 5000)), 0o600); err != nil {
		t.Fatal(err)
	}
	good := "    period: 1h\n    secret: " + secret + "\n"
	for lines, want := range map[string]string{
		"    secret: " + secret + "\n":                          "period is missing",
		"    period: 10s\n    secret: " + secret + "\n":         "period must be between 30s and 366 days",
		"    period: 1h\n":                                      "secret is missing",
		"    period: 1h\n    secret: short\n":                   "secret needs at least 16 characters",
		"    period: 1h\n    secret: 0123456789 abcdef " + "\n": "without spaces",
		"    period: 1h\n    secret_file: /no/such/file\n":      "secret_file: ",
		"    period: 1h\n    secret_file: " + long + "\n":       "too long for a secret",
		good + "    secret_file: x\n":                           "secret or secret_file, not both",
		good + "    grace: 0s\n":                                "grace must be more than 0",
		good + "    max_run: 0s\n":                              "max_run must be more than 0",
		"    period: 1h\n    secret_file: " + secret + "\n":     "secret_file: ",
		good + "    grace: -1m\n":                               "grace must be more than 0",
		good + "    max_run: -1m\n":                             "max_run must be more than 0",
		good + "    interval: 1m\n":                             "interval is for targets that Pulsewatch checks",
		good + "    url: http://example.com\n":                  "are for http targets",
	} {
		_, err := Parse([]byte(heartbeat(lines)))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", lines, err, want)
			continue
		}
		if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "short") {
			t.Errorf("%q: the error tells the secret: %v", lines, err)
		}
	}
	_, err := Parse([]byte("targets:\n  - {name: Web, url: http://example.com, period: 1h}\n"))
	if err == nil || !strings.Contains(err.Error(), "are for heartbeat targets") {
		t.Errorf("a period on an http target: %v", err)
	}
}
