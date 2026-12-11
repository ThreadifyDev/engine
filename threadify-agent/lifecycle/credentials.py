from harnest.credentials import CredentialProvider
from harnest import lifecycle


_AUDIENCES = {
    "threadify-graphql": frozenset({"graphql:query"}),
    "threadify-management": frozenset({"rulebooks:read"}),
    "threadify-process": frozenset({"process:design"}),
}


class ThreadifyCredentialProvider(CredentialProvider):
    """Forward caller credentials only to the declared Threadify tool audiences."""

    async def resolve(self, request):
        allowed = _AUDIENCES.get(request.audience)
        if allowed is None:
            return None
        if not set(request.scopes).issubset(allowed):
            return None
        return request.principal.credentials.get("threadify_bearer")


@lifecycle.credential_provider
def credential_provider():
    return ThreadifyCredentialProvider()
