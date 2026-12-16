import asyncio
import unicodedata

from harnest import lifecycle
from harnest.credentials import Credential
from harnest.lib.native import hook
from harnest.runtime_auth import AuthPrincipal, AuthenticationError


def _header(headers, name: str) -> str:
    value = headers.get(name)
    if value is not None:
        return value
    target = name.lower()
    for key, val in headers.items():
        if key.lower() == target:
            return val
    return ""


def _valid_cli_model(value: str) -> bool:
    if not value or len(value) > 200:
        return False
    return not any(
        ord(ch) <= 32
        or ord(ch) == 127
        or ch.isspace()
        or unicodedata.category(ch).startswith("C")
        for ch in value
    )


@lifecycle.authenticate
async def authenticate(connection, principal):
    """Authenticate a Threadify bearer token or CLI API key and retain it only as a credential."""

    if principal is not None:
        return None

    authorization = _header(connection.headers, "authorization")
    api_key = _header(connection.headers, "x-api-key")
    try:
        identity = await asyncio.to_thread(
            hook, "authenticate", authorization=authorization, api_key=api_key
        )
    except ValueError:
        identity = None
    if identity is None:
        raise AuthenticationError("A valid Threadify bearer token is required")

    claims = dict(identity["claims"])
    if claims.get("client_surface") == "cli":
        requested_model = _header(connection.headers, "x-threadify-agent-model").strip()
        if _valid_cli_model(requested_model):
            claims["cli_model"] = requested_model

    credentials = (
        {"threadify_bearer": Credential(authorization)}
        if authorization
        else {"threadify_api_key": Credential(api_key)}
    )

    return AuthPrincipal(
        user_id=identity["user_id"],
        claims=claims,
        credentials=credentials,
    )
