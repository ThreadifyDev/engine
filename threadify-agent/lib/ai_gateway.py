"""Load the Engine's local AI settings and own one isolated model transport."""
from __future__ import annotations

import os
import ssl
from dataclasses import dataclass, field
from pathlib import Path

import httpx
from harnest.lib.native import hook
from harnest.model import LiteLLMLifecycle, LiteLLMModel
from openai import AsyncOpenAI


@dataclass(frozen=True)
class GatewaySettings:
    base_url: str
    model: str
    api_key: str = field(default="", repr=False)
    tls: ssl.SSLContext = field(default_factory=ssl.create_default_context, repr=False)
    installation_id: str = field(default="", repr=False)


def load_gateway(path: str | Path) -> GatewaySettings:
    settings = hook("gateway", path=str(Path(path).expanduser().resolve()))
    try:
        tls = ssl.create_default_context(cafile=settings.pop("ca_file", None))
        if "cert_file" in settings:
            tls.load_cert_chain(settings.pop("cert_file"), settings.pop("key_file"), password="")
    except (OSError, ssl.SSLError):
        raise ValueError("ai.gateway.tls certificate files are unreadable or invalid") from None
    return GatewaySettings(tls=tls, **settings)


class GatewayLifecycle(LiteLLMLifecycle):
    """Own TLS and credentials per model, without modifying global SDK settings."""

    def __init__(self, settings: GatewaySettings):
        self.settings = settings

    async def create_transport(self, context):
        async def remove_unused_auth(request: httpx.Request):
            # The SDK requires a key value; an unauthenticated/mTLS-only gateway
            # should receive neither a placeholder bearer nor ambient credentials.
            if not self.settings.api_key:
                request.headers.pop("Authorization", None)
            if self.settings.installation_id:
                request.headers["X-Threadify-Installation-ID"] = self.settings.installation_id

        http = httpx.AsyncClient(verify=self.settings.tls, trust_env=False,
                                follow_redirects=False, timeout=120,
                                event_hooks={"request": [remove_unused_auth]})
        return AsyncOpenAI(base_url=self.settings.base_url,
                           api_key=self.settings.api_key or "unused",
                           organization="", project="", max_retries=0,
                           http_client=http)

    async def close(self, context):
        if context.transport is not None:
            await context.transport.close()


class UnconfiguredGatewayLifecycle(LiteLLMLifecycle):
    """Allow compile-time and non-inference startup without a gateway while failing closed on calls."""

    def create_transport(self, context):
        """Reject model invocation when no Engine AI gateway configuration was supplied."""
        # Raise synchronously so both sync and async completion paths fail closed
        # before contacting any provider or reading ambient environment credentials.
        raise ValueError("THREADIFY_CONFIG_PATH must name the Engine configuration YAML")


def configured_model() -> LiteLLMModel:
    """Load the configured gateway model from THREADIFY_CONFIG_PATH, or defer failure until inference when unset."""
    path = os.environ.get("THREADIFY_CONFIG_PATH")
    # Offline packaging (`harnest compile`) and non-model runtime smoke tests import agent.py
    # without an Engine YAML; return a fail-closed connector instead of an Ollama fallback.
    if path is None:
        return LiteLLMModel(model="openai/unconfigured", api_key="unused",
                            lifecycle=UnconfiguredGatewayLifecycle())
    # An explicitly set but blank THREADIFY_CONFIG_PATH indicates misconfiguration and fails immediately.
    if not path.strip():
        raise ValueError("THREADIFY_CONFIG_PATH must name the Engine configuration YAML")
    settings = load_gateway(path)
    return LiteLLMModel(model=f"openai/{settings.model}", api_base=settings.base_url,
                        api_key=settings.api_key or "unused", lifecycle=GatewayLifecycle(settings))
