#!/usr/bin/env python3
"""Build the portable runtime and official compiled production agent artifact."""
import argparse
import gzip
import hashlib
import json
import os
from pathlib import Path
import platform
import shutil
import subprocess
import sys
import tarfile
import tempfile
import zipfile
from prune import prune_runtime, trim_native_libraries

ROOT = Path(__file__).resolve().parents[1]
PYTHON = "3.12.14"
TOOLS = Path("bin/threadify-tools.exe")


def build_tools(python, env):
    """Build the prebuilt Harnest program with the SDK from the pinned wheel."""
    # The standalone CLI resolves a host-only lock. Use the frozen interpreter
    # directly so Windows dependencies stay in the universal lock on Unix.
    subprocess.run([python, "-m", "harnest.cli", "units", "sync", "--project", str(ROOT)],
                   env=env, check=True)
    subprocess.run([python, str(ROOT / "runtime/pack_guidance.py")], env=env, check=True)
    subprocess.run(["go", "build", "-trimpath", "-ldflags=-s -w", "-o", str(ROOT / TOOLS), "."],
                   cwd=ROOT / "native", env=dict(os.environ, CGO_ENABLED="0", GOWORK="off"), check=True)


def stage_source(source):
    """Stage only the production agent's runtime inputs."""
    (source / TOOLS.parent).mkdir(parents=True)
    shutil.copy2(ROOT / TOOLS, source / TOOLS)
    names = (
        "agent.py", "agent-card.yaml", "config.yaml", "instructions.md", "pyproject.toml",
        "harnest.lock", "harnest-runtime.lock", "lib", "lifecycle", "tools",
        "models", "subagents", "agent-plugins", "mcp", "sandbox",
    )
    for name in names:
        path = ROOT / name
        if path.is_dir():
            shutil.copytree(path, source / name, ignore=shutil.ignore_patterns("__pycache__", "*.pyc"))
        elif path.exists():
            shutil.copy2(path, source / name)


def archive(source, output):
    """Write portable regular-file archives with stable metadata."""
    with output.open("wb") as raw, gzip.GzipFile(filename="", fileobj=raw, mode="wb", compresslevel=5, mtime=0) as gz:
        with tarfile.open(fileobj=gz, mode="w") as tar:
            for path in sorted(source.rglob("*")):
                if "__pycache__" in path.parts or path.suffix == ".pyc":
                    continue
                info = tar.gettarinfo(str(path), str(path.relative_to(source)))
                info.uid = info.gid = info.mtime = 0
                info.uname = info.gname = ""
                if path.is_file():
                    # Dereference interpreter aliases: installer rejects archive links.
                    info.type = tarfile.REGTYPE
                    info.linkname = ""
                    info.size = path.stat().st_size
                    with path.open("rb") as stream:
                        tar.addfile(info, stream)
                elif path.is_dir():
                    info.type = tarfile.DIRTYPE
                    info.linkname = ""
                    tar.addfile(info)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--output", type=Path)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--tools-only", action="store_true", help="Prepare native tools for testing or serving")
    mode.add_argument("--compile-only", action="store_true")
    parser.add_argument("--python", help="Existing build interpreter for --compile-only")
    args = parser.parse_args()
    if not args.tools_only and not args.output:
        parser.error("--output is required for agent builds")
    if args.tools_only:
        build_tools(sys.executable, os.environ)
        return
    output = args.output.resolve()
    output.mkdir(parents=True, exist_ok=True)
    target = {"Darwin": "darwin", "Linux": "linux", "Windows": "windows"}[platform.system()]
    arch = {"arm64": "arm64", "aarch64": "arm64", "x86_64": "amd64", "AMD64": "amd64"}[platform.machine()]
    wheel = next((ROOT / "runtime/vendor").glob("*.whl"))
    with tempfile.TemporaryDirectory(prefix="threadify-agent-build-") as temporary:
        work = Path(temporary)
        runtime = work / "runtime"
        packages = runtime / "packages"
        packages.mkdir(parents=True)
        if args.compile_only:
            python = args.python or sys.executable
            with zipfile.ZipFile(wheel) as z:
                z.extractall(packages)
        else:
            env = dict(os.environ, UV_PYTHON_INSTALL_DIR=str(work / "python-install"))
            subprocess.run(["uv", "python", "install", PYTHON], env=env, check=True)
            installed = subprocess.check_output(["uv", "python", "find", "--managed-python", PYTHON], env=env, text=True).strip()
            home = Path(installed).resolve().parent
            if target != "windows":
                home = home.parent
            if target == "windows":
                shutil.move(str(home), str(runtime / "python"))
            else:
                shutil.copytree(home, runtime / "python", symlinks=False)
            executable = "python/python.exe" if target == "windows" else "python/bin/python3.12"
            python = str(runtime / executable)
            lock = (ROOT / "harnest-runtime.lock").read_text()
            requirements = work / "requirements.txt"
            requirements.write_text(lock.replace("__HARNEST_RELEASE_WHEEL_URI__", wheel.as_uri()))
            subprocess.run([
                "uv", "pip", "sync", "--python", python, "--target", str(packages),
                "--require-hashes", str(requirements),
            ], check=True)
        env = dict(os.environ, PYTHONPATH=str(packages), PYTHONDONTWRITEBYTECODE="1", LITELLM_LOCAL_MODEL_COST_MAP="True")
        build_tools(python, env)
        source = work / "source"
        stage_source(source)
        compiled = work / "compiled"
        # Compile with the installed runtime so no second environment resolves dependencies.
        subprocess.run([python, "-m", "harnest.cli", "compile", str(source), "--output", str(compiled)],
                       env=env, check=True)
        if (compiled / "source/harnest-runtime.lock").read_bytes() != (ROOT / "harnest-runtime.lock").read_bytes():
            raise RuntimeError("Compiled agent dependencies differ from the packaged runtime lock")
        shutil.copy2(ROOT / "runtime/launch.py", compiled / "launch.py")
        agent = output / f"agent-{target}-{arch}.tar.gz"
        archive(compiled, agent)
        if not args.compile_only:
            prune_runtime(runtime, executable)
            trim_native_libraries(runtime, executable)
            subprocess.run([python, "-I", str(ROOT / "runtime/smoke.py"), str(packages), str(compiled)], check=True)
            runtime_archive = output / f"runtime-{target}-{arch}.tar.gz"
            archive(runtime, runtime_archive)
            print(f"{runtime_archive.name}: {runtime_archive.stat().st_size / (1 << 20):.1f} MiB")
            entry = {"sha256": hashlib.sha256(runtime_archive.read_bytes()).hexdigest(),
                     "agent_sha256": hashlib.sha256(agent.read_bytes()).hexdigest(),
                     "archive": runtime_archive.name, "python": executable}
            (output / f"manifest-{target}-{arch}.json").write_text(json.dumps({f"{target}/{arch}": entry}, indent=2) + "\n")


if __name__ == "__main__":
    main()
