"""A small client for the running API, using only the standard library and PyJWT."""

import hashlib
import hmac
import json
import time
import urllib.error
import urllib.request
import uuid
from dataclasses import dataclass
from typing import Any

import jwt

ISSUER = "identity.example.test"
AUDIENCE = "payout-review-api"


@dataclass(frozen=True)
class Response:
    status: int
    body: Any


class Client:
    def __init__(
        self, base_url: str, token_secret: str, provider_secret: str, roles: dict[str, str]
    ) -> None:
        if not base_url.startswith(("http://", "https://")):
            raise ValueError(f"Expected an http(s) URL, got {base_url!r}")
        self.base_url = base_url.rstrip("/")
        self.token_secret = token_secret
        self.provider_secret = provider_secret
        self.roles = roles

    def token(self, user_id: str) -> str:
        now = int(time.time())
        claims = {
            "sub": user_id,
            "role": self.roles[user_id],
            "iss": ISSUER,
            "aud": AUDIENCE,
            "iat": now,
            "exp": now + 3600,
        }
        return jwt.encode(claims, self.token_secret, algorithm="HS256")

    def call(
        self,
        user_id: str,
        method: str,
        path: str,
        body: Any = None,
        headers: dict[str, str] | None = None,
    ) -> Response:
        request_headers = {"Authorization": f"Bearer {self.token(user_id)}", **(headers or {})}
        return self._send(method, path, body, request_headers)

    def upload(self, user_id: str, path: str, files: dict[str, tuple[str, bytes]]) -> Response:
        """POST a multipart form: each part is (filename, bytes). A CSV reply comes back as text."""
        boundary = f"----synthetic{uuid.uuid4().hex}"
        body = b""
        for name, (filename, content) in files.items():
            body += (
                f'--{boundary}\r\nContent-Disposition: form-data; name="{name}"; '
                f'filename="{filename}"\r\nContent-Type: application/octet-stream\r\n\r\n'
            ).encode()
            body += content + b"\r\n"
        body += f"--{boundary}--\r\n".encode()
        headers = {
            "Authorization": f"Bearer {self.token(user_id)}",
            "Content-Type": f"multipart/form-data; boundary={boundary}",
        }
        return self._send("POST", path, body, headers)

    def provider_callback(self, event: dict[str, Any]) -> Response:
        raw = json.dumps(event).encode()
        signature = hmac.new(self.provider_secret.encode(), raw, hashlib.sha256).hexdigest()
        return self._send("POST", "/provider/events", raw, {"X-Provider-Signature": signature})

    def processor_event(self, adapter: str, header: str, event: dict[str, Any]) -> Response:
        """A webhook signed the simulator's way: t=<unix>,v1=hex(HMAC(key, "t.body"))."""
        raw = json.dumps(event).encode()
        t = str(int(time.time()))
        mac = hmac.new(self.provider_secret.encode(), t.encode() + b"." + raw, hashlib.sha256)
        signature = f"t={t},v1={mac.hexdigest()}"
        return self._send("POST", f"/processors/{adapter}/events", raw, {header: signature})

    def alert(self, alert: dict[str, Any]) -> Response:
        """An alert signed as POST /alerts expects: t=<unix>,v1=hex(HMAC(key, "t.body")). Without
        ALERT_WEBHOOK_KEYS the service checks alerts against the provider secret."""
        raw = json.dumps(alert).encode()
        t = str(int(time.time()))
        mac = hmac.new(self.provider_secret.encode(), t.encode() + b"." + raw, hashlib.sha256)
        return self._send(
            "POST", "/alerts", raw, {"X-Alert-Signature": f"t={t},v1={mac.hexdigest()}"}
        )

    def _send(self, method: str, path: str, body: Any, headers: dict[str, str]) -> Response:
        data = (
            body
            if isinstance(body, bytes)
            else (json.dumps(body).encode() if body is not None else None)
        )
        request = urllib.request.Request(  # noqa: S310  Scheme checked in __init__.
            self.base_url + path,
            data=data,
            method=method,
            headers={"Content-Type": "application/json"} | headers,
        )
        try:
            # The base URL's scheme is checked in __init__, so only http(s) is ever opened.
            with urllib.request.urlopen(request, timeout=120) as response:  # noqa: S310
                raw = response.read()
                if response.headers.get_content_type() == "text/csv":
                    return Response(response.status, raw.decode())
                return Response(response.status, json.loads(raw or b"null"))
        except urllib.error.HTTPError as error:
            return Response(error.code, json.loads(error.read() or b"null"))
