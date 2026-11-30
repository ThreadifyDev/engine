"""The Engine origin the agent talks to. Rulebook reads are GraphQL queries (see tools/)."""
import os
from urllib.parse import urlsplit


def engine_url() -> str:
    value = os.getenv("THREADIFY_ENGINE_URL", "http://127.0.0.1:8081").rstrip("/")
    parsed = urlsplit(value)
    if parsed.scheme not in {"http", "https"} or not parsed.netloc or parsed.path or parsed.query or parsed.fragment or parsed.username is not None or parsed.password is not None:
        raise ValueError("THREADIFY_ENGINE_URL must be an HTTP(S) origin without credentials")
    return value
