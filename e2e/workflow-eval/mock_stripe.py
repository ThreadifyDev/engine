"""Local mock Stripe HTTP server for E2E hosted-job verification."""

from __future__ import annotations

import json
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any


class MockStripeServer:
    """In-process threaded HTTP server recording POST /v1/receipts calls."""

    def __init__(self, host: str = "127.0.0.1", port: int = 0) -> None:
        self.requests: list[dict[str, Any]] = []
        self._lock = threading.Lock()
        self._counter = 0

        outer = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, format: str, *args: Any) -> None:  # noqa: A002
                return

            def do_POST(self) -> None:  # noqa: N802
                length = int(self.headers.get("Content-Length", "0"))
                raw = self.rfile.read(length).decode("utf-8", errors="replace")
                try:
                    parsed = json.loads(raw) if raw else {}
                except json.JSONDecodeError:
                    parsed = {"raw": raw}

                with outer._lock:
                    outer._counter += 1
                    rcpt_id = f"rcpt_e2e_{outer._counter}"
                    outer.requests.append(
                        {
                            "path": self.path,
                            "idempotency_key": self.headers.get("Idempotency-Key", ""),
                            "body": parsed,
                        }
                    )

                resp = json.dumps({"id": rcpt_id, "status": "sent"}).encode("utf-8")
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(resp)))
                self.end_headers()
                self.wfile.write(resp)

        self._server = ThreadingHTTPServer((host, port), Handler)
        self._thread = threading.Thread(target=self._server.serve_forever, daemon=True)

    @property
    def receipts_url(self) -> str:
        host, port = self._server.server_address[:2]
        return f"http://{host}:{port}/v1/receipts"

    def start(self) -> MockStripeServer:
        self._thread.start()
        return self

    def stop(self) -> None:
        self._server.shutdown()
        self._server.server_close()
        self._thread.join(timeout=5)

    def __enter__(self) -> MockStripeServer:
        return self.start()

    def __exit__(self, *_: Any) -> None:
        self.stop()
