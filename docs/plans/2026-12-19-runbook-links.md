# A runbook link on every alert

Date: 2026-12-19. Next step 1 of the 2026-12-14 entry in PROGRESS.md.

## Problem

An alert message says what broke (summary, description) and links to the status page, but
not what to do about it. Whoever gets paged at night has to work out the checks on their own,
and the description has room for one sentence at most.

## Change

- `docs/alerts.md`: one section per rule of `examples/prometheus/rules.yml`, headed by the
  alert's name, saying what it means, what to check first, and how to fix or silence it.
- Every rule gets a `runbook_url` annotation (the name Prometheus's own mixins use) pointing
  to its section: `https://github.com/Gallileee/pulsewatch/blob/main/docs/alerts.md#<alert in
  lower case>` (GitHub's anchor for a `## PulsewatchTargetDown` heading). A fixed URL, not an
  external label: the runbook belongs to this repo's version of the rules.
- `pulsewatch.body` prints `Runbook: <url>` under the status page line; `webhook-log.py`
  prints `runbook: <url>`.

## Acceptance criteria

1. Every rule's `runbook_url` is the base URL + `#` + its name in lower case (Go test).
2. `docs/alerts.md` has exactly one `## <Alert>` heading per rule and no heading for an alert
   that doesn't exist (Go test), so renaming or adding a rule without a runbook fails.
3. The templates show `runbook_url` (TestTemplatesUseRuleAnnotations requires it).
4. amtool renders `Runbook: ...` for the firing and resolved samples and for both scrape
   alerts; webhook-log prints `runbook: ...` (alertmanager-test.sh, exact text).
5. promtool rule tests expect the annotation on every alert they check.
6. The CI compose smoke sees the runbook line for the real Closed port alert.
7. README and CHANGELOG mention it.

## Out of scope

A runbook URL configurable per deployment, links in Pulsewatch's own (non-Prometheus) alerts.
