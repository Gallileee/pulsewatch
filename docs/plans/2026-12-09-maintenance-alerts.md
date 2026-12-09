# Plan: alerts when maintenance starts and ends (2026-12-09)

Why: PROGRESS next step 2. Windows now repeat without anyone editing the config, so nobody is
reminded that one is starting. A team channel that gets "🔴 down" alerts should also hear
"maintenance started, failures of X won't alert until 03:00" and "maintenance ended, failures
count again". Opt-in per window: most windows don't need a message.

## Acceptance criteria

1. `notify: true` on a maintenance window sends an alert to every configured alert target when
   one of its times starts and when it ends. Windows without it send nothing (today's behaviour).
2. Each time is announced once: a second check during the same time, a restart with a data file,
   and the next `-once` run (GitHub Actions) don't repeat it. A repeating window is announced
   again at its next time.
3. The change is noticed by the next check after it, so the alert says the planned times
   ("02:00–03:00 UTC"), not when it was noticed.
4. "Ended" goes out when a check sees the time is over, or the window was taken out of the
   config (or lost `notify`) during it: either way, failures count again.
5. A time that falls entirely between two checks is not announced (nothing noticed it).
6. Chat text, webhook JSON (`kind` `maintenance_started` / `maintenance_ended`, a
   `maintenance` object, no empty `incident`) and email (subject + body) for both kinds.
7. Config: `notify` on a window without any `alerts` is a config error (it could never be sent).

## Tasks

1. `config.Maintenance.Notify` + validation. Test first.
2. `notify.Alert.Maintenance` (+ `MaintenanceInfo`), `Text()`, `Message()`, webhook JSON. Tests.
3. `store`: the announced times (`Announced`/`SetAnnounced`), saved in the data file
   (`"announced"`, omitted when empty; file version unchanged). Test round trip + old file.
4. `monitor`: after each check, compare the windows with `notify` going on at the check's
   time with the announced ones; send started/ended, save. Mutex: checks run concurrently.
5. README, example config, CHANGELOG, PROGRESS.

Smallest change: no new goroutine or ticker (checks already run at least every interval),
no page changes, no per-window recipients.
