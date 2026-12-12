"""A webhook receiver for the Compose Alertmanager: prints one line per alert it is sent.

    docker compose --profile alerts up
    docker compose logs -f webhook-log

Lines look like
    critical: FIRING PulsewatchTargetDown target=closed-port: Closed port is down
(the receiver, the alert's status, its name and target, and its summary). Python's standard
library only; it listens on port 8080 inside the Compose network and isn't published.
"""

import json
import signal
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


def lines(payload):
    """One line per alert of an Alertmanager webhook payload (version 4)."""
    receiver = payload.get("receiver", "?")
    for alert in payload.get("alerts", []):
        labels = alert.get("labels", {})
        where = f" target={labels['target']}" if "target" in labels else ""
        summary = alert.get("annotations", {}).get("summary", "")
        yield (f"{receiver}: {alert.get('status', '?').upper()} "
               f"{labels.get('alertname', '?')}{where}: {summary}")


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
        pass  # one line per alert is enough


def main():
    port = int(sys.argv[1]) if len(sys.argv) > 1 else 8080
    # As PID 1 in a container, Python ignores SIGTERM unless it handles it.
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
    print(f"webhook-log listening on :{port}", flush=True)
    ThreadingHTTPServer(("", port), Handler).serve_forever()


if __name__ == "__main__":
    main()
