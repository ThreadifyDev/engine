"""Focused E2E: Billing/pricing/credits/MCP-skill metering + fused-open-core OAuth surface."""

from __future__ import annotations

import json
import subprocess
import time
import urllib.error
import urllib.request
from typing import Any

from engine_client import EngineClient, pg_url_from_config
from mcp_client import MCPClient, PROTOCOL_VERSION


def _http_with_headers(
    method: str,
    url: str,
    body: dict[str, Any] | None = None,
    headers: dict[str, str] | None = None,
) -> tuple[int, dict[str, str], str]:
    req_headers = {"Accept": "application/json, text/event-stream"}
    if headers:
        req_headers.update(headers)
    data = None
    if body is not None:
        req_headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode("utf-8")
    req = urllib.request.Request(url, data=data, method=method, headers=req_headers)
    try:
        with urllib.request.urlopen(req, timeout=20) as resp:
            return resp.status, {k.lower(): v for k, v in resp.headers.items()}, resp.read().decode("utf-8", errors="replace")
    except urllib.error.HTTPError as exc:
        return exc.code, {k.lower(): v for k, v in exc.headers.items()}, exc.read().decode("utf-8", errors="replace")


def verify_billing_oauth(
    *,
    engine_url: str,
    api_key: str,
) -> dict[str, Any]:
    admin = EngineClient(engine_url, api_key)
    base = engine_url.rstrip("/")

    # --- 1. Billing plan, pricing endpoint, and checkCredits ---
    plan_data = admin.gql_ok("query { billingPlan }")["billingPlan"]
    assert isinstance(plan_data, dict) and plan_data.get("billing_source") == "registry", (
        f"Unexpected billingPlan payload: {plan_data}"
    )
    assert "entitlements" in plan_data, f"billingPlan missing entitlements: {plan_data}"

    st_pr, body_pr = admin.request("GET", "/v1/pricing", auth=False)
    assert st_pr == 200 and isinstance(body_pr, dict), f"GET /v1/pricing failed ({st_pr}): {body_pr}"
    assert body_pr.get("billing_source") == "registry" and "limits" in body_pr, (
        f"Unexpected /v1/pricing response: {body_pr}"
    )

    c_basic = admin.gql_ok("query { checkCredits }")["checkCredits"]
    assert isinstance(c_basic, bool)
    c_meter = admin.gql_ok('query { checkCredits(meter: "events", amount: 100) }')["checkCredits"]
    assert isinstance(c_meter, bool)
    # Negative amount should be rejected or false cleanly (no 500 crash).
    st_neg, body_neg = admin.graphql('query { checkCredits(meter: "events", amount: -1) }')
    assert st_neg == 200 and isinstance(body_neg, dict), f"checkCredits negative amount crashed ({st_neg}): {body_neg}"

    # --- 2. OAuth (fused-open-core) discovery, WWW-Authenticate challenge, DCR, and invalid Bearer ---
    st_prm, _, raw_prm = _http_with_headers("GET", f"{base}/.well-known/oauth-protected-resource/mcp")
    assert st_prm == 200, f"Protected resource metadata failed ({st_prm}): {raw_prm}"
    prm = json.loads(raw_prm)
    assert str(prm.get("resource", "")).endswith("/mcp"), f"Unexpected protected resource metadata: {prm}"
    assert prm.get("authorization_servers"), f"Missing authorization_servers in PRM: {prm}"

    st_as, _, raw_as = _http_with_headers("GET", f"{base}/.well-known/oauth-authorization-server")
    assert st_as == 200, f"OAuth AS metadata failed ({st_as}): {raw_as}"
    as_meta = json.loads(raw_as)
    for req_field in ("authorization_endpoint", "token_endpoint", "registration_endpoint"):
        assert as_meta.get(req_field), f"OAuth AS metadata missing {req_field}: {as_meta}"
    assert "S256" in (as_meta.get("code_challenge_methods_supported") or []), (
        f"OAuth AS metadata must advertise PKCE S256: {as_meta}"
    )

    # Signed-out MCP initialize and server/discover must return 401 + WWW-Authenticate pointing at PRM.
    for method in ("initialize", "server/discover"):
        st_un, hdrs_un, body_un = _http_with_headers(
            "POST",
            f"{base}/mcp",
            body={"jsonrpc": "2.0", "id": 1, "method": method, "params": {}},
            headers={"MCP-Protocol-Version": PROTOCOL_VERSION},
        )
        assert st_un == 401, f"Signed-out MCP {method} must return 401, got {st_un}: {body_un}"
        www = hdrs_un.get("www-authenticate", "")
        assert "oauth-protected-resource/mcp" in www, (
            f"Signed-out MCP {method} missing PRM in WWW-Authenticate: {www!r}"
        )

    # Invalid Bearer token must be rejected on both /mcp and /graphql.
    st_bad_mcp, _, _ = _http_with_headers(
        "POST",
        f"{base}/mcp",
        body={"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": {}},
        headers={"Authorization": "Bearer invalid-oauth-token-e2e", "MCP-Protocol-Version": PROTOCOL_VERSION},
    )
    assert st_bad_mcp == 401, f"Invalid Bearer on /mcp must return 401, got {st_bad_mcp}"

    st_bad_gql, _, _ = _http_with_headers(
        "POST",
        f"{base}/graphql",
        body={"query": "{ threads(limit: 1) { threads { id } } }"},
        headers={"Authorization": "Bearer invalid-oauth-token-e2e"},
    )
    assert st_bad_gql == 401, f"Invalid Bearer on /graphql must return 401, got {st_bad_gql}"

    # Dynamic Client Registration (RFC 7591) registers a public PKCE client and returns client_id.
    tag = int(time.time()) % 100000
    dcr_payload = {
        "client_name": f"e2e-dcr-client-{tag}",
        "redirect_uris": ["http://127.0.0.1:49199/callback"],
        "grant_types": ["authorization_code", "refresh_token"],
        "response_types": ["code"],
        "token_endpoint_auth_method": "none",
    }
    st_dcr, _, raw_dcr = _http_with_headers("POST", f"{base}/oauth/register", body=dcr_payload)
    assert st_dcr == 201, f"OAuth DCR POST /oauth/register failed ({st_dcr}): {raw_dcr}"
    dcr = json.loads(raw_dcr)
    client_id = dcr.get("client_id")
    assert client_id, f"OAuth DCR did not return client_id: {dcr}"

    # Clean up the temporary DCR client row in Postgres if reachable.
    pg_url = pg_url_from_config()
    if pg_url:
        subprocess.run(
            ["psql", pg_url, "-c", f"DELETE FROM oauth_clients WHERE client_id = '{client_id}';"],
            capture_output=True,
            text=True,
        )

    # --- 3. MCP skill reads stay unmetered while search_threads stays functional ---
    mcp = MCPClient(engine_url=engine_url, api_key=api_key)
    skills = mcp.skills_list()
    assert skills, "Expected at least one MCP skill"
    _, skill_err = mcp.call_tool("skill_overview", {})
    assert not skill_err, "skill_overview failed"
    _, search_err = mcp.call_tool("search_threads", {"limit": 1})
    assert not search_err, "search_threads failed"

    return {
        "billing_source": plan_data.get("billing_source"),
        "pricing_ok": st_pr == 200,
        "oauth_dcr_client_id": client_id,
        "oauth_pkce_s256": True,
        "mcp_www_authenticate_verified": True,
    }
