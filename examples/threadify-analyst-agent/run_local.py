#!/usr/bin/env python3
"""Start the analyst with the key matching the dedicated local Threadify instance."""
import json
import os
from pathlib import Path
import subprocess
import sys

agent = Path(__file__).resolve().parent
state = agent.parents[1] / ".threadify-local"
environment = os.environ.copy()
default_credentials = state / "analyst-credentials.json"
if not default_credentials.exists():
    default_credentials = state / "credentials.json"
credentials = json.loads(Path(environment.get("THREADIFY_CREDENTIALS_FILE", str(default_credentials))).read_text())
environment["THREADIFY_API_KEY"] = credentials["api_key"]
environment["THREADIFY_GRAPHQL_URL"] = credentials["engine_url"] + "/graphql"
# Keep the local demo on Ollama and never forward unrelated OpenAI credentials.
base = environment.get("OLLAMA_BASE_URL", "http://127.0.0.1:11434").rstrip("/")
environment["OPENAI_BASE_URL"] = base.removesuffix("/v1") + "/v1"
environment["OPENAI_MODEL"] = environment.get("OLLAMA_MODEL") or environment.get("OLLAMA_ANSWER_MODEL", "qwen3.5:cloud")
environment["OPENAI_API_KEY"] = environment.get("OLLAMA_API_KEY", "")
environment.setdefault("LITELLM_LOCAL_MODEL_COST_MAP", "True")
arguments = sys.argv[1:] or ["serve", "--host", "127.0.0.1", "--port", "8121"]
if arguments[0] not in {"serve", "test", "compile"}:
    raise SystemExit("Usage: run_local.py [serve|test|compile] [options]")
command = ["harnest", arguments[0], str(agent), *arguments[1:]]
if arguments[0] == "compile" and "--output" not in arguments and "-o" not in arguments:
    command.extend(["--output", str(agent / ".harnest/build")])
raise SystemExit(subprocess.call(command, env=environment))
