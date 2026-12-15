import asyncio

from harnest import lifecycle
from harnest.credentials import Credential
from harnest.lib.native import hook
from harnest.runtime_auth import AuthPrincipal, AuthenticationError


@lifecycle.authenticate
async def authenticate(connection, principal):
    """Authenticate a Threadify bearer token and retain it only as a credential."""

    if principal is not None:
        return None

    authorization = connection.headers.get("authorization", "")
    try:
        identity = await asyncio.to_thread(hook, "authenticate", authorization=authorization)
    except ValueError:
        identity = None
    if identity is None:
        raise AuthenticationError("A valid Threadify bearer token is required")

    return AuthPrincipal(
        user_id=identity["user_id"],
        claims=identity["claims"],
        credentials={"threadify_bearer": Credential(authorization)},
    )
