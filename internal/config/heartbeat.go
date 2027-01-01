package config

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"
)

// Limits of a heartbeat.
const (
	MinPeriod = 30 * time.Second
	MaxPeriod = 366 * 24 * time.Hour
	// MaxGrace also is the most a run may take.
	MaxGrace = 31 * 24 * time.Hour
)

// heartbeatDefaults also says how often a heartbeat is judged: often enough to notice silence soon.
func (t *Target) heartbeatDefaults() {
	period := time.Duration(t.Period)
	if t.Schedule != "" {
		if t.Cron, t.noSchedule = ParseSchedule(t.Schedule, t.TimeZone); t.Cron != nil {
			period = t.Cron.shortest()
		}
	}
	t.Interval = Duration(min(max(period/10, MinInterval), time.Minute))
	if t.Grace == 0 {
		t.Grace = Duration(min(max(period/10, time.Minute), time.Hour))
	}
}

// heartbeatProblems never have the secret in them.
func (t *Target) heartbeatProblems() []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	switch period := time.Duration(t.Period); {
	case t.Schedule != "" && period != 0:
		add("period or schedule, not both")
	case t.noSchedule != nil:
		add("%v", t.noSchedule)
	case t.Schedule != "":
	case t.TimeZone != "":
		add("time_zone is for a schedule; a period is a plain length of time")
	case period == 0:
		add("period is missing: how often the job runs, like 24h; or a schedule, like \"30 2 * * 1-5\"")
	case period < MinPeriod || period > MaxPeriod:
		add("period must be between %s and 366 days", MinPeriod)
	}
	if grace := time.Duration(t.Grace); t.zeroGrace || grace < 0 || grace > MaxGrace {
		add("grace must be more than 0 and at most 31 days")
	}
	if run := time.Duration(t.MaxRun); t.zeroMaxRun || run < 0 || run > MaxGrace {
		add("max_run must be more than 0 and at most 31 days")
	}
	switch {
	case t.Secret == "" && t.SecretFile != "": // readSecrets says why
	case t.Secret == "":
		add("secret is missing: the job shows it to be heard (openssl rand -hex 24 makes one)")
	case len(t.Secret) < MinSecret:
		add("secret needs at least %d characters (openssl rand -hex 24 makes one)", MinSecret)
	case strings.ContainsFunc(t.Secret, func(r rune) bool { return r <= ' ' || r > '~' }):
		add("secret must be letters, digits and punctuation, without spaces: it goes into an HTTP header")
	}
	return problems
}

// maxSecretFile is more than any secret needs; a wrong path may name something huge.
const maxSecretFile = 4 << 10

// readSecrets reads the secrets that are in files of their own, as Docker and systemd give them.
func (c *Config) readSecrets() error {
	var errs []error
	for i := range c.Targets {
		t := &c.Targets[i]
		if t.SecretFile == "" {
			continue
		}
		if t.Secret != "" {
			errs = append(errs, fmt.Errorf("target %q: secret or secret_file, not both", t.Name))
			continue
		}
		text, err := readSecret(t.SecretFile)
		if err != nil {
			errs = append(errs, fmt.Errorf("target %q: secret_file: %w", t.Name, err))
			continue
		}
		t.Secret = text
	}
	return errors.Join(errs...)
}

// readSecret's errors don't name the path: a secret_file: ${SECRET} by mistake has the secret there.
func readSecret(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", withoutPath(err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxSecretFile+1))
	switch text := strings.TrimSpace(string(data)); {
	case err != nil:
		return "", withoutPath(err)
	case len(data) > maxSecretFile:
		return "", errors.New("it is too long for a secret")
	case text == "":
		return "", errors.New("it is empty")
	default:
		return text, nil
	}
}

func withoutPath(err error) error {
	var at *fs.PathError
	if errors.As(err, &at) {
		return at.Err
	}
	return err
}

// hideSecrets leaves only the secrets' sums, so nothing that prints or saves a target can give one away.
func (c *Config) hideSecrets() {
	for i := range c.Targets {
		if t := &c.Targets[i]; t.Secret != "" {
			t.SecretSum, t.Secret = sha256.Sum256([]byte(t.Secret)), ""
		}
	}
}
