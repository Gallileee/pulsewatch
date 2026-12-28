# Conditions in `expect_json`: a backup that stopped running, a queue that grows

Date: 2026-12-28.

## Problem

`expect_json` compares for equality only. The two things a health endpoint is most often asked
can't be said with it: "did the nightly backup run?" (a time that must be recent) and "is the
queue under control?" (a number with a limit). Such a target stays green while the job is dead.

## Change

A value under `expect_json` may be a mapping of conditions, which must all hold:

- `at_least`, `at_most`: a number, limits included.
- `one_of`: a list of values, compared like a plain value.
- `newer_than`: a duration. The answer has an RFC 3339 time with a zone, or a Unix time in
  seconds or milliseconds, no older than that.

## Decisions

- No `above` / `below`: two inclusive limits cover it, and four names are easier to mix up.
- A time without a zone fails ("isn't a time"), as everywhere else in the config: no guessing.
- A time more than 5 minutes ahead of the clock fails. A wrong clock on the other side would
  otherwise keep a dead job green for as long as it is ahead.
- Numbers are compared as decimals, like equality: no rounding above 2^53.
- The public message stays `a JSON value isn't as expected`. The log's `detail` says which way
  it failed (`is too old`) without the limit or the value.

## Acceptance criteria

1. Limits are inclusive and exact, for negative numbers, fractions and integers over 2^53.
2. Text, null, objects and missing paths never satisfy a limit or `newer_than`.
3. `newer_than` holds at exactly the limit, fails a second later, and uses the checker's clock.
4. The config rejects, with the line and without the value: an unknown condition (naming the
   likely one), one given twice, an empty mapping or list, a limit that isn't a number,
   `at_least` over `at_most`, a duration that isn't positive.
5. `${VARIABLES}` work in `one_of`.
6. No limit, expected value or answer is in a public message or in the log.
7. The demo has a target with a `newer_than` condition.

## Steps

1. `internal/config`: tests, then `JSONCondition` and its parsing in `jsonvalue.go`.
2. `internal/check`: tests, then the comparison in `json.go`.
3. Demo, example config, README, CHANGELOG, PROGRESS.

## Out of scope

Regular expressions, conditions that only degrade, looking into every item of an array.
