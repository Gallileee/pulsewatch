# An alert that reaches an inbox, and a web server that is up before the first check

Date: 2026-12-22. Next steps 1 and 2 of the 2026-12-19 entry in PROGRESS.md.

## Problem

- The message templates are rendered by `amtool` in CI, but no receiver sends them: nothing
  proves that a real alert arrives as a readable email with working links.
- The monitor starts next to the web server, not after it. A target on Pulsewatch's own
  `/healthz` can fail its very first check, and when the port is taken Pulsewatch checks
  targets (and may send alerts) before it exits.

## Change

- Compose `alerts` profile: a `mailpit` service (a mail server that keeps every message and
  forwards none), its inbox on http://localhost:8025, 127.0.0.1 only.
- `alertmanager.yml`: SMTP settings once under `global:`, pointing to Mailpit, and an
  `email_configs` with the repo's templates on both receivers, next to the webhook.
- A real mail server: change the `global:` block (shown commented out) and put the password in
  `examples/alertmanager/secrets/smtp-password`. That directory is mounted, git-ignored and
  kept out of the Docker build context.
- CI: `alertmanager-smoke.sh on` reads the delivered email through Mailpit's API (firing),
  then opens the closed port and reads the resolved one. For that, CI shortens
  `group_interval`, which otherwise delays a resolved message by up to 5 minutes.
- `cmd/pulsewatch`: bind the address, then start serving, then start the monitor. A bind error
  ends Pulsewatch before any check, alert or save. SIGHUP is handled before the first request
  is answered. `-once` never listens.

## Acceptance criteria

1. Plain `docker compose up` starts neither Alertmanager nor Mailpit; with the profile, mail
   goes only to Mailpit and no credentials are needed (Go test).
2. CI compares the subject and the whole body (runbook link included) of the firing and the
   resolved email with the expected text, polling with a deadline; on a timeout it prints
   the inbox and the logs of Mailpit and Alertmanager.
3. `amtool check-config` passes with the real mail server block uncommented.
4. A taken port returns an error with no check made and the history file unchanged (Go test).
5. The first check of a target on Pulsewatch's own `/healthz` is up (Go test, CI log).
6. `-once` works while the configured port is taken (Go test).

## Out of scope

HTML email, tests against a public mail provider, a release (v0.9.0 waits for the owner).
