"""Focused E2E: Cross-language SDK parity (Python -> Node/JS -> Go) over one durable threadKey."""

from __future__ import annotations

import json
import os
import shutil
import subprocess
import tempfile
import time
from pathlib import Path
from typing import Any

from engine_client import EngineClient, REPO_ROOT, ensure_sdk_python, run_py_snippet

_PY_STEP = """
import asyncio, json, os
from threadify import Threadify, ThreadOptions

async def main():
    conn = await Threadify.connect(os.environ["E2E_URL"], os.environ["E2E_KEY"], service_name="parity-python")
    try:
        t = await conn.thread(
            os.environ["E2E_THREAD_KEY"],
            ThreadOptions(label="Cross-SDK parity", refs={"parity_id": os.environ["E2E_REF"]}),
        )
        async with t.step("py_step") as ctx:
            ctx.add_context({"lang": "python"})
        print("JSON_OUT:" + json.dumps({"thread_id": t.thread_id}))
    finally:
        await conn.close()

asyncio.run(main())
"""

_JS_STEP = """
import { Threadify } from '__JS_SDK_INDEX__';

const conn = await Threadify.connect(process.env.E2E_URL, process.env.E2E_KEY, 'parity-node');
try {
  const t = await conn.thread(process.env.E2E_THREAD_KEY);
  await t.step('js_step', (ctx) => {
    ctx.addContext({ lang: 'javascript' });
  });
  console.log('JSON_OUT:' + JSON.stringify({ thread_id: t.threadId }));
} finally {
  await conn.close();
}
"""

_GO_STEP_MAIN = """package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	threadify "github.com/threadify/sdk-go"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := threadify.Connect(ctx, os.Getenv("E2E_URL"), os.Getenv("E2E_KEY"), threadify.WithServiceName("parity-go"))
	if err != nil {
		panic(err)
	}
	defer conn.Close()

	t, err := conn.Thread(ctx, os.Getenv("E2E_THREAD_KEY"))
	if err != nil {
		panic(err)
	}
	err = t.Step("go_step").Run(ctx, func(sc *threadify.StepContext) error {
		sc.AddContext(map[string]any{"lang": "go"})
		return nil
	})
	if err != nil {
		panic(err)
	}
	out, _ := json.Marshal(map[string]string{"thread_id": t.ThreadID})
	fmt.Println("JSON_OUT:" + string(out))
}
"""


def _extract_json_out(stdout: str, label: str) -> dict[str, Any]:
    line = next((ln[len("JSON_OUT:"):] for ln in stdout.splitlines() if ln.startswith("JSON_OUT:")), None)
    assert line is not None, f"{label} produced no JSON_OUT:\n{stdout}"
    return json.loads(line)


def verify_sdk_parity(
    *,
    engine_url: str,
    api_key: str,
    local_python_sdk: Path | None,
) -> dict[str, Any]:
    admin = EngineClient(engine_url, api_key)
    tag = f"sdkpar_{int(time.time()) % 100000}"
    tkey = f"parity:{tag}"
    ref_val = f"PAR-{tag}"
    venv_py = ensure_sdk_python(local_python_sdk)

    use_published = os.environ.get("E2E_USE_PUBLISHED_SDKS") == "1"
    js_index = REPO_ROOT / "threadify-sdk" / "src" / "index.js"
    go_sdk_dir = REPO_ROOT / "threadify-sdk-go"
    has_local_js = not use_published and js_index.exists()
    has_local_go = not use_published and (go_sdk_dir / "go.mod").exists()

    workdir = Path(tempfile.mkdtemp(prefix="threadify-e2e-parity-"))
    thread_id = ""
    try:
        shared_env = {
            **os.environ,
            "E2E_URL": engine_url,
            "E2E_KEY": api_key,
            "E2E_THREAD_KEY": tkey,
            "E2E_REF": ref_val,
        }

        # 1. Python SDK opens the thread and records `py_step`.
        py_res = run_py_snippet(venv_py, _PY_STEP, env=shared_env)
        thread_id = py_res["thread_id"]

        # 2. Node/JS SDK resumes the same threadKey and records `js_step`.
        js_import = str(js_index) if has_local_js else str(_ensure_published_js_sdk())
        js_file = workdir / "step.mjs"
        js_file.write_text(_JS_STEP.replace("__JS_SDK_INDEX__", js_import), encoding="utf-8")
        js_proc = subprocess.run(["node", str(js_file)], env=shared_env, capture_output=True, text=True, timeout=60)
        assert js_proc.returncode == 0, f"Node SDK step failed:\n{js_proc.stdout}\n{js_proc.stderr}"
        js_res = _extract_json_out(js_proc.stdout, "Node SDK")
        assert js_res["thread_id"] == thread_id, f"Node SDK threadKey mismatch: py={thread_id} js={js_res['thread_id']}"

        # 3. Go SDK resumes the same threadKey and records `go_step`.
        go_dir = workdir / "goparity"
        go_dir.mkdir()
        if has_local_go:
            go_mod_name = _read_go_module(go_sdk_dir / "go.mod")
            (go_dir / "go.mod").write_text(
                f"module e2eparity\n\ngo 1.24\n\nrequire {go_mod_name} v0.0.0\n\nreplace {go_mod_name} => {go_sdk_dir}\n",
                encoding="utf-8",
            )
            if (go_sdk_dir / "go.sum").exists():
                shutil.copy2(go_sdk_dir / "go.sum", go_dir / "go.sum")
        else:
            go_mod_name = "github.com/ThreadifyDev/go-sdk"
            (go_dir / "go.mod").write_text("module e2eparity\n\ngo 1.24\n", encoding="utf-8")
        (go_dir / "main.go").write_text(
            _GO_STEP_MAIN.replace("github.com/threadify/sdk-go", go_mod_name),
            encoding="utf-8",
        )
        if not has_local_go:
            go_get = subprocess.run(
                ["go", "get", f"{go_mod_name}@latest"],
                cwd=str(go_dir),
                env=shared_env,
                capture_output=True,
                text=True,
                timeout=120,
            )
            assert go_get.returncode == 0, f"go get {go_mod_name}@latest failed:\n{go_get.stdout}\n{go_get.stderr}"
        go_proc = subprocess.run(
            ["go", "run", "-mod=mod", "."],
            cwd=str(go_dir),
            env=shared_env,
            capture_output=True,
            text=True,
            timeout=90,
        )
        assert go_proc.returncode == 0, f"Go SDK step failed:\n{go_proc.stdout}\n{go_proc.stderr}"
        go_res = _extract_json_out(go_proc.stdout, "Go SDK")
        assert go_res["thread_id"] == thread_id, f"Go SDK threadKey mismatch: py={thread_id} go={go_res['thread_id']}"

        # 4. Verify all 3 steps landed on the same thread in Postgres/GraphQL.
        deadline = time.monotonic() + 10.0
        steps: list[str] = []
        while time.monotonic() < deadline:
            gql = admin.gql_ok("query($id: ID!) { thread(id: $id) { steps { stepName status } } }", {"id": thread_id})
            steps = [s["stepName"] for s in (gql["thread"]["steps"] or [])]
            if {"py_step", "js_step", "go_step"}.issubset(set(steps)):
                break
            time.sleep(0.3)
        assert {"py_step", "js_step", "go_step"}.issubset(set(steps)), (
            f"Missing cross-SDK steps on {thread_id}: got {steps}"
        )

        return {"thread_id": thread_id, "steps": steps}
    finally:
        if thread_id:
            admin.delete_threads([thread_id], include_running=True)
        shutil.rmtree(workdir, ignore_errors=True)


def _ensure_published_js_sdk() -> Path:
    cache_dir = Path(tempfile.gettempdir()) / "threadify-e2e-js-sdk"
    entry = cache_dir / "node_modules" / "@threadify" / "sdk" / "src" / "index.js"
    if entry.exists():
        return entry
    cache_dir.mkdir(parents=True, exist_ok=True)
    pkg = cache_dir / "package.json"
    if not pkg.exists():
        pkg.write_text('{"name":"threadify-e2e-js-sdk","private":true,"type":"module"}\n', encoding="utf-8")
    proc = subprocess.run(
        ["npm", "install", "--no-audit", "--no-fund", "@threadify/sdk@latest"],
        cwd=str(cache_dir),
        capture_output=True,
        text=True,
        timeout=120,
    )
    assert proc.returncode == 0, f"npm install @threadify/sdk@latest failed:\n{proc.stdout}\n{proc.stderr}"
    assert entry.exists(), f"Expected @threadify/sdk entry at {entry}"
    return entry


def _read_go_module(go_mod: Path) -> str:
    for line in go_mod.read_text(encoding="utf-8").splitlines():
        line = line.strip()
        if line.startswith("module "):
            return line.split()[1].strip()
    raise RuntimeError(f"Could not parse module path from {go_mod}")
