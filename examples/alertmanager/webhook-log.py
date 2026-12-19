"""A webhook receiver for the Compose Alertmanager: prints each alert it is sent.

    docker compose --profile alerts up
    docker compose logs -f webhook-log

Each alert looks like
    critical: FIRING PulsewatchTargetDown target=closed-port: Closed port is down
      The latest checks of Closed port (target closed-port, tcp) have failed for 5 minutes, ...
      status page: http://localhost:8080#target-closed-port
      runbook: https://github.com/Gallileee/pulsewatch/blob/main/docs/alerts.md#pulsewatchtargetdown
(the receiver, the alert's status, its name and target, and its summary; then its
description, its status_page and its runbook_url annotation, each left out when empty). Python's standard
library only; it listens on port 8080 inside the Compose network and isn't published.
"""

import json
import signal
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


def lines(payload):
    """The lines for the alerts of an Alertmanager webhook payload (version 4)."""
    receiver = payload.get("receiver", "?")
    for alert in payload.get("alerts", []):
        labels = alert.get("labels", {})
        annotations = alert.get("annotations", {})
        where = f" target={labels['target']}" if "target" in labels else ""
        yield (f"{receiver}: {alert.get('status', '?').upper()} "
               f"{labels.get('alertname', '?')}{where}: {annotations.get('summary', '')}")
        if annotations.get("description"):
            yield f"  {annotations['description']}"
        if annotations.get("status_page"):
            yield f"  status page: {annotations['status_page']}"
        if annotations.get("runbook_url"):
            yield f"  runbook: {annotations['runbook_url']}"


class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        try:
            payload = json.loads(body)
        except ValueError:
            self.send_error(400, "not JSON")
            return
        for line in lines(payload):
            print(line, flush=True)
        self.send_response(200)
        self.end_headers()

    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Type", "text/plain")
        self.end_headers()
        self.wfile.write(b"POST Alertmanager webhooks here; they are printed to the log.\n")

    def log_message(self, format, *args):
        pass  # the alerts are enough


def main():
    port = int(sys.argv[1]) if len(sys.argv) > 1 else 8080
    # As PID 1 in a container, Python ignores SIGTERM unless it handles it.
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
    print(f"webhook-log listening on :{port}", flush=True)
    ThreadingHTTPServer(("", port), Handler).serve_forever()


if __name__ == "__main__":
    main()
