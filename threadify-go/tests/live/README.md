# Local management lifecycle checks

Run against an explicitly configured local Engine with a bearer token that can
manage disposable records:

```sh
THREADIFY_LIVE_BEARER_FILE=/absolute/path/to/token.txt \
THREADIFY_LIVE_ENGINE_URL=http://127.0.0.1:8083 \
python3 -m unittest discover -s threadify-go/tests/live -v
```

The six tests cover profile-type create/read/update/delete, service-account
create/read/update/delete, API-key create/list/revoke, rulebook
preview/create/read/version update/delete, account/team reads, and
unauthenticated request rejection. Fixtures have unique names and are
archived/deleted/revoked using the normal API; existing user records are not
edited. No billing endpoint is exercised, and normal request metering applies.

Tests skip unless `THREADIFY_LIVE_BEARER_FILE` is supplied. Target URLs must be
loopback addresses, and bearer tokens and newly generated API keys are never
printed. Registry sign-in, invitation activation, cross-account permissions, and
browser session checks are covered separately by `shared/auth` and the
compiled-binary E2E suite.
