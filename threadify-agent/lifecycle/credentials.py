from harnest import lifecycle
from harnest.credentials import CredentialProvider
from harnest.lib.native import hook

_AUDIENCES = hook("scopes")


class ThreadifyCredentialProvider(CredentialProvider):
    """Forward caller credentials only to the declared Threadify tool audiences."""

    async def resolve(self, request):
        allowed = _AUDIENCES.get(request.audience)
        if allowed is None:
            return None
        if not set(request.scopes).issubset({allowed}):
            return None
        return (
            request.principal.credentials.get("threadify_bearer")
            or request.principal.credentials.get("threadify_api_key")
        )


@lifecycle.credential_provider
def credential_provider():
    return ThreadifyCredentialProvider()
