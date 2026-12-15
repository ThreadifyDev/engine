#!/usr/bin/env python3
"""Reject incomplete agent runtime inputs before producing an Engine release."""
import hashlib
import json
from pathlib import Path
import tarfile

ROOT = Path(__file__).resolve().parents[1]
PLATFORMS = {"linux/amd64", "linux/arm64", "darwin/arm64", "windows/amd64"}


def check(root=ROOT):
    assets = root / "internal/agentbundle/assets"
    manifest = json.loads((assets / "runtimes.json").read_text())
    if set(manifest) != PLATFORMS:
        raise ValueError("agent release requires pinned runtimes for Linux AMD64, Linux ARM64, macOS ARM64 and Windows AMD64")
    for platform, entry in manifest.items():
        name = f"runtime-{platform.replace('/', '-')}.tar.gz"
        python = "python/python.exe" if platform.startswith("windows/") else "python/bin/python3.12"
        if entry.get("archive") != name or entry.get("python") != python:
            raise ValueError(f"invalid runtime layout: {platform}")
        hasher = hashlib.sha256()
        with (root / "agent-release" / name).open("rb") as stream:
            for chunk in iter(lambda: stream.read(1024 * 1024), b""):
                hasher.update(chunk)
        if hasher.hexdigest() != entry.get("sha256"):
            raise ValueError(f"runtime archive differs from embedded checksum: {platform}")
        agent = assets / f"agent-{platform.replace('/', '-')}.tar.gz"
        if hashlib.sha256(agent.read_bytes()).hexdigest() != entry.get("agent_sha256"):
            raise ValueError(f"agent archive differs from embedded checksum: {platform}")
        with tarfile.open(agent, "r:gz") as archive:
            files = {member.name.removeprefix("./") for member in archive.getmembers() if member.isfile()}
            if not {"harnest-manifest.json", "launch.py", "source/tools/get_developer_reference.unit",
                    "source/.harnest/units/go/threadify-tools.exe"}.issubset(files):
                raise ValueError(f"compiled agent is missing required entry points: {platform}")
            units = {Path(name).stem for name in files if name.startswith("source/tools/") and name.endswith(".unit")}
            if len(units) != 16 or any(f"source/tools/{name}.py" in files for name in units):
                raise ValueError(f"expected 16 compiled server tools: {platform}")
    print("All four native agents and pinned runtime archives verified")


if __name__ == "__main__":
    try:
        check()
    except (OSError, ValueError, tarfile.TarError) as error:
        raise SystemExit(f"Agent release inputs incomplete: {error}. Run the native runtime matrix and stage-engine-agent.py first.") from error
