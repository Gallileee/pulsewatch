# TCP and JSON checks, a week of response times, `-check-config`

Date: 2026-12-24.

## Problem

- A database, a mail server or any other port that isn't HTTP can't be watched. A health endpoint
  that answers `200` with `{"status":"degraded"}` looks fine; `expect_body` depends on spacing.
- The page shows the response times of the last 60 checks only: an hour or less at one check a
  minute. The hourly totals keep a sum, so a median or p95 can't be read from them.
- The only way to check a config is to start Pulsewatch with it. A stray argument is ignored,
  a typo in a key is reported in the YAML library's words, and other problems have no line.

## Change

- `type: tcp` with `host: name:port`: up when the port accepts a connection, `degraded_after` works.
- `expect_json` on http targets: dotted path to an exact value (text, number, true, false, null).
- `store.Hour` gets a histogram of the good checks' latencies in 10 % wide buckets, kept for a
  week. The page draws the median and the 95th percentile of every 3 hours; `status.json` has
  the week's. Until there are two such points, the line of the last 60 checks stays.
- `-check-config` reads the config, lists its targets or every problem with its line, and exits.
- The demo has a TCP and a JSON target, and starts with a generated week of history.

## Acceptance criteria

1. A public message names no port, path, expected value or answer. The log's `detail` may name
   the JSON path (it's from the config), never a value.
2. JSON: types must match (`"1"` isn't `1`), integers are compared exactly, `1.0` equals `1`;
   an answer that isn't one JSON document is down.
3. Percentiles are within 5 % of the exact ones. Failed checks aren't in them. An older history
   file loads, and gaps in the data are gaps in the chart.
4. `-check-config` exits 0 or 1, opens no port, runs no check and writes nothing.
5. An unknown key names the likely one; alert URLs and passwords are never printed.

## Out of scope

JSON comparisons other than equality, keys with a dot in them, TCP payloads (banners).
