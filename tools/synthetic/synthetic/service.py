"""The generator service: makes a new random batch on request, and serves its scored report.

    uv run python -m synthetic.service

POST /batches          generate a new random batch, send it through the API, score it
GET  /batches/current  the latest batch's report, which the demo console reads

It starts with one batch, so the console is never empty. Only this service knows the labels;
the payout service sees nothing but withdrawals arriving through its public API.
"""

import json
import os
import random
import socket
import sys
import threading
import time
import traceback
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any

from synthetic.api import Client
from synthetic.batch import run_batch
from synthetic.evaluate import tidy_queue
from synthetic.settings import Settings, staff_roles

PORT = int(os.environ.get("GENERATOR_PORT", "8001"))
# "::" listens on IPv6, which Fly's private network needs; the default suits Docker Compose.
HOST = os.environ.get("GENERATOR_HOST", "0.0.0.0")  # noqa: S104  Never published; internal only.
# The demo is public, so batches are rate-limited to keep anyone from flooding the database.
COOLDOWN_SECONDS = int(os.environ.get("BATCH_COOLDOWN_SECONDS", "20"))


class TooSoon(Exception):
    pass


class Server(ThreadingHTTPServer):
    address_family = socket.AF_INET6 if ":" in HOST else socket.AF_INET


class Generator:
    def __init__(self, settings: Settings) -> None:
        self.settings = settings
        self.lock = threading.Lock()  # One batch at a time.
        self.current: dict[str, Any] | None = None
        self.last_batch_at = 0.0

    def new_batch(self) -> dict[str, Any]:
        with self.lock:
            wait = COOLDOWN_SECONDS - (time.monotonic() - self.last_batch_at)
            if self.current is not None and wait > 0:
                raise TooSoon(f"A new batch was made moments ago; try again in {int(wait) + 1}s.")
            self.last_batch_at = time.monotonic()
            seed = random.SystemRandom().randrange(2**31)
            # Close what earlier batches left, so waits look like a working day, not a backlog.
            settings = self.settings
            client = Client(
                settings.api_url, settings.token_secret, settings.provider_secret, staff_roles()
            )
            tidied = tidy_queue(client)
            report = run_batch(self.settings, seed, size=None, activity=True)
            report["tidied"] = tidied
            self.current = report
            summary = report["summary"]
            print(
                f"batch {report['batch']} seed {seed}: {summary['withdrawals']} withdrawals, "
                f"{summary['false_approvals']} false approvals",
                flush=True,
            )
            return report


def handler_for(generator: Generator) -> type[BaseHTTPRequestHandler]:
    class Handler(BaseHTTPRequestHandler):
        def do_GET(self) -> None:
            if self.path != "/batches/current":
                return self.reply(404, {"error": "not found"})
            if generator.current is None:
                return self.reply(404, {"error": "no batch yet"})
            return self.reply(200, generator.current)

        def do_POST(self) -> None:
            if self.path != "/batches":
                return self.reply(404, {"error": "not found"})
            try:
                report = generator.new_batch()
            except TooSoon as error:
                return self.reply(429, {"error": str(error)})
            except Exception as error:
                traceback.print_exc()
                return self.reply(500, {"error": str(error)})
            return self.reply(
                201,
                {"batch": report["batch"], "seed": report["seed"], "summary": report["summary"]},
            )

        def reply(self, status: int, body: dict[str, Any]) -> None:
            payload = json.dumps(body).encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)

    return Handler


def wait_for_api(api_url: str) -> None:
    for _ in range(60):
        try:
            # The URL comes from our own settings, and is checked to be http(s) by Client.
            with urllib.request.urlopen(f"{api_url}/health", timeout=2):  # noqa: S310
                return
        except OSError:
            time.sleep(1)
    raise SystemExit(f"API at {api_url} never became healthy")


def main() -> int:
    settings = Settings.from_env()
    if not settings.api_url.startswith(("http://", "https://")):
        raise SystemExit(f"API_URL must be http(s), got {settings.api_url!r}")
    generator = Generator(settings)
    wait_for_api(settings.api_url)
    generator.new_batch()
    server = Server((HOST, PORT), handler_for(generator))
    print(f"generator listening on {HOST} port {PORT}", flush=True)
    server.serve_forever()
    return 0


if __name__ == "__main__":
    sys.exit(main())
