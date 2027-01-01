# Alert runbook

What to do when one of the Prometheus alerts in
[examples/prometheus/rules.yml](../examples/prometheus/rules.yml) fires. Every alert links to
its section here (the `runbook_url` annotation), and the message templates print the link
under the status page link. A test keeps one section per rule, named exactly like the alert.

Commands below assume the Compose setup from the README; with a plain binary, read its log
wherever you run it and swap `docker compose kill -s HUP pulsewatch` for
`kill -HUP $(pidof pulsewatch)`.

To see why a check failed, the target's entry on the status page (the alert's *Status page*
link) shows the latest result, and Pulsewatch logs every check that isn't up:

```bash
docker compose logs pulsewatch | grep 'target=<id>'
# level=INFO msg=check target=closed-port status=down message="dial: connect: connection refused"
```

The status page and the alerts leave out hosts, addresses and JSON paths. When one of those is
what failed (a DNS name, a certificate, a value in a JSON answer), the log line of a running
Pulsewatch has it as `detail`.

## PulsewatchTargetDown

**Means:** every check of the target has failed for 5 minutes, outside any maintenance
window. Users of that service most likely can't reach it.

**Check:**
1. The `message` of the latest checks (log, or the status page entry): a refused connection,
   a timeout, a DNS error, a status code, a missing `expect_body` text or a wrong JSON value (the
   log has its path as `detail`) each point somewhere
   else.
2. Open the URL yourself, from another network if you can. If it works there, the problem is
   between Pulsewatch and the target (firewall, DNS on the Pulsewatch host, a proxy).
3. Was there a deploy or a config change on the target in the last hour?

For a `heartbeat` nothing was checked: the job didn't call, or said that it failed. The message says
which. Look at the job (`journalctl -u backup`, cron's mail), then at its last call: `curl -v` to
`/ping/<id>` from the job's machine, where `404` is a wrong secret or name, and
`docker compose logs pulsewatch | grep msg=ping` has what the job sent along. With a `schedule`, compare it and its `time_zone`
with the crontab and the zone of that machine (`timedatectl`). An alert goes away with the next good call.

**Fix:** bring the service back, or roll back the change. If the downtime is planned, add a
`maintenance` window covering the target and reload (`docker compose kill -s HUP pulsewatch`):
failures inside a window are not alerts. If the check itself is wrong (old URL, changed page
text in `expect_body`), fix the target in the config and reload.

## PulsewatchTargetDegraded

**Means:** the target answers, but its checks have been degraded for 15 minutes: slower than
its `degraded_after`, or (for a `tls` target) a certificate inside its `warn_days`.

**Check:**
1. If a certificate alert fires for the same target, the example Alertmanager silences this one: follow
   [PulsewatchCertificateExpiresSoon](#pulsewatchcertificateexpiressoon).
2. Otherwise, the check durations on the Grafana dashboard (*Check duration (p95)* panel): a slow
   climb (load, a growing table) or a jump at a deploy?
3. Is Pulsewatch's own host slow or far from the target? Compare with a request from
   elsewhere.

**Fix:** the slow part of the service. If the threshold is simply too tight for this target,
raise its `degraded_after` and reload.

## PulsewatchCertificateExpiresSoon

**Means:** the TLS certificate the target serves expires in less than 14 days. Nothing is
broken yet; at 3 days [PulsewatchCertificateExpiresVerySoon](#pulsewatchcertificateexpiresverysoon)
takes over.

**Check:**
1. Is renewal automatic (Let's Encrypt, a managed host)? Then it should have renewed 30 days
   before expiry: look at the renewal job's log (certbot, Caddy, Traefik, the host's panel).
2. Is the server still serving the old certificate after a renewal? Then it wasn't reloaded.
   `openssl s_client -connect <host>:443 -servername <host> </dev/null | openssl x509 -noout -enddate`
   shows what is being served.

**Fix:** renew the certificate, or reload the server so it serves the new one. The alert
resolves at the next check of the target (its `interval`; 1 hour in the example).

## PulsewatchCertificateExpiresVerySoon

**Means:** the certificate expires in less than 3 days, or already has (the time in the
summary is then negative). Browsers will refuse the site when it does.

**Check:** the same as [PulsewatchCertificateExpiresSoon](#pulsewatchcertificateexpiressoon),
now. If automatic renewal has failed, its log usually says why (a DNS record, a closed port
80 for the HTTP challenge, a rate limit).

**Fix:** renew by hand if the automation can't be fixed in time, deploy the certificate and
reload the server. Then fix the automation, so the next one renews on its own.

## PulsewatchChecksStalled

**Means:** Pulsewatch is running and scraped, but one target's latest check finished more
than 3 of its intervals ago (at least 2 minutes). Its down and degraded alerts are frozen at
that last check, so the example Alertmanager silences them: nothing else would tell you the target went down.

**Check:**
1. Pulsewatch's log: are there still `msg=check` lines for the target? Did a `config
   reloaded` or `config not reloaded` line appear around the time it stopped?
2. `/healthz` on Pulsewatch: it answers `503` and names every overdue target.
3. Do other targets stall too? Then Pulsewatch itself is stuck, not one check.

**Fix:** restart Pulsewatch (`docker compose restart pulsewatch`); the history is kept in its
data file. This is a bug in Pulsewatch: please open an issue with the log around the time the
checks stopped.

## PulsewatchScrapeFailing

**Means:** Prometheus has failed to scrape Pulsewatch's `/metrics` for 5 minutes. Pulsewatch
is down or unreachable, so no other alert can fire for any target.

**Check:**
1. `docker compose ps`: is the `pulsewatch` container running, or restarting?
2. Its log (`docker compose logs --tail 50 pulsewatch`): a config error at start, an
   unreadable history file?
3. From the Prometheus host, open `http://<instance>/metrics` (the instance is in the alert):
   a changed `listen` address needs a restart, not a reload.

**Fix:** start Pulsewatch again and fix what stopped it. A config with an error keeps it from
starting; the log lists every problem at once.

## PulsewatchMissing

**Means:** Prometheus has no `up{job="pulsewatch"}` series at all: the scrape job is gone or
was renamed, so nothing watches the targets (and PulsewatchScrapeFailing can't fire either).

**Check:** `scrape_configs` in Prometheus's config (examples/prometheus.yml in Compose), and
http://localhost:9090/targets. The rules expect the job to be named `pulsewatch`.

**Fix:** put the job back, or rename the job in rules.yml too, and reload Prometheus.

## PulsewatchNotificationsFailing

**Means:** Alertmanager gave up on at least one notification in the last 15 minutes. The
summary names the kind of channel (`email`, `webhook`, `slack`, ...). It retries for a
`group_interval` first (5 minutes in the example), a mail server that refuses the password
included; only an error it takes for final, such as a 4xx from a webhook, counts at once. So
this is not a hiccup, and an alert may be firing that nobody was told about.

**Who gets this alert:** it goes out through the same Alertmanager, to the `critical` receiver.
That receiver's *other* channels deliver it (in the example, the webhook when the email is
broken, and the other way round). **If the broken channel is your only one, nobody gets a
message.** The alert then only shows on Prometheus's Alerts page
(http://localhost:9090/alerts) and in Alertmanager (http://localhost:9093), for whoever looks.
To be told anyway, use a way out that doesn't pass through Alertmanager:
- a second, different channel on the `critical` receiver covers a broken channel, but not a
  broken Alertmanager;
- Pulsewatch's own alerts cover both, and a dead Prometheus: the commented-out *Alert delivery*
  target in [examples/pulsewatch.yaml](../examples/pulsewatch.yaml) goes down while this alert
  fires, and Pulsewatch reports it through its own `alerts:` (and on the status page). Give
  those a different mail server or service, or they break together.

**Check:**
1. http://localhost:9093: which alerts are active now? Deal with those first; you may be the
   first to see them.
2. `docker compose logs alertmanager | grep -i 'notify'`: the log names the receiver and the
   error. `connection refused` or a timeout is the server or the network, `535` a wrong password,
   a 4xx a webhook URL that was revoked.
3. Did the password, the webhook or `alertmanager.yml` change recently?

**Fix:** correct the server, password file or URL, then
`docker compose --profile alerts up -d --force-recreate alertmanager`. Alertmanager sends what
is still firing again at the next `group_interval`; an alert that fired and resolved meanwhile
is never sent. This alert resolves 15 minutes after the last failure.

## PulsewatchAlertmanagerDown

**Means:** Prometheus has had no answer from any Alertmanager for 5 minutes, though there was
one in the last hour. Alerts still fire in Prometheus, but none is delivered.

**Who gets this alert:** nobody gets a message: Alertmanager is what sends them. It shows on
http://localhost:9090/alerts only. The *Alert delivery* target described under
[PulsewatchNotificationsFailing](#pulsewatchnotificationsfailing) is how to be told.

An hour after Alertmanager was last seen in service discovery, or once Prometheus restarts
without finding it, Prometheus can't tell "gone" from "never had one" and the alert ends. The
*Alert delivery* target stays down.

**Check:**
1. `docker compose --profile alerts ps`: is the `alertmanager` container running, or restarting?
2. `docker compose logs --tail 50 alertmanager`: an error in `alertmanager.yml` or a template
   keeps it from starting (`amtool check-config` shows the same error).
3. http://localhost:9090/targets: the error of the `alertmanager` scrape.

**Fix:** fix the config and start it again (`docker compose --profile alerts up -d
alertmanager`). What is still firing is delivered then. If you removed Alertmanager on purpose,
the alert ends within the hour.
