# Undeliverable alerts, an incident feed, a faster compose job

Date: 2026-12-22. One branch, one commit per change.

## 1. An alert when alerts can't be delivered

Problem: a revoked webhook or a wrong SMTP password only shows in Alertmanager's log.

- Prometheus scrapes Alertmanager, found by the same DNS name it sends alerts to.
- `PulsewatchNotificationsFailing` (Alertmanager gave up on a notification) and
  `PulsewatchAlertmanagerDown` (none answers), with promtool tests, annotations and runbook.
- Plain words on who is told when the broken channel is the only one, and a Pulsewatch target
  that closes that gap.

Accepted when: plain `docker compose up` has neither alert; in CI, stopping Mailpit gets the
first alert to the webhook and stopping Alertmanager makes the second fire.

## 2. An Atom feed of incidents

Problem: a visitor has to open the page to learn of an outage.

- `incidents.atom`: an entry when a target goes down, one when it's resolved, one when a one-off
  maintenance window starts and one when it's over. From the history already kept, no new state.
- Served, and written by `-once -site`; linked from the page (visibly and for feed readers).

Accepted when: well-formed XML for any target name or message; ids and bytes that don't change
between runs without news; at most 50 entries; 304 for an unchanged feed; an existing data
file works as it is.

![The link to the feed, next to the incident history](../incident-feed.png)

## 3. The compose CI job

Problem: 7 to 8 minutes. Accepted when it is clearly shorter with every check kept, with
measured times before and after per step.

## Out of scope

A dead man's switch at an outside service (needs an account), feeds per target, a release.
