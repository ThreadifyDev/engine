#!/usr/bin/env python3
"""Verify native CI runtime artifacts and stage the Engine's embedded release inputs."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile

PLATFORMS = {
    "linux/amd64": "ubuntu-latest",
    "linux/arm64": "ubuntu-24.04-arm",
    "darwin/arm64": "macos-15",
    "windows/amd64": "windows-latest",
}

SERVER_TOOLS = {
    "get_developer_reference", "search_threads", "get_oldest_thread", "get_thread",
    "get_rulebook_violations", "get_rulebook", "list_rulebooks", "get_entity_profile",
    "list_entity_profile_types", "list_entity_profiles",
}
INSTRUCTION_FILE = "source/instructions.md"
INSTRUCTION_PLACEHOLDER = b"Threadify supplies the agent instructions at startup."
REQUIRED_AGENT_FILES = {INSTRUCTION_FILE, "harnest-manifest.json", "launch.py", "source/.harnest/units/go/threadify-tools.exe",
                        *(f"source/tools/{tool}.unit" for tool in SERVER_TOOLS)}
PYTHON_BINDINGS = {
    "source/agent.py", "source/lib/ai_gateway.py", "source/lib/native.py", "source/lifecycle/authentication.py",
    "source/lifecycle/credentials.py", "source/lifecycle/storage.py", "source/lifecycle/skills.py",
    "source/lifecycle/surface_policy.py", "source/tools/propose_code_change.py",
    "source/tools/get_page_context.py",
    "source/tools/get_engine_settings.py", "source/tools/ask_question.py", "source/tools/open_rulebook_draft.py",
    "source/tools/get_chat_drafts.py", "source/tools/navigate_ui.py", "source/tools/preview_draft.py",
    "source/tools/propose_rulebook.py", "source/tools/read_pdf.py", "source/tools/repo_list_files.py", "source/tools/repo_read_file.py",
    "source/tools/repo_search.py", "source/tools/test_rulebook_draft.py",
}
RELEASE_WORKFLOW = ".github/workflows/engine-release.yml"
# Include the compiler revision, tool versions, smoke tests and packaging steps.
BUILD_INPUTS = ("threadify-agent", ".gitattributes", ".github/workflows/engine-ci.yml",
                RELEASE_WORKFLOW, ".github/scripts/stage-engine-agent.py")


def matching_release(run, repository):
    """Only a successful main push in this repo can supply a release input."""
    if not run or (run.get("event"), run.get("head_branch"), run.get("conclusion"), run.get("path")) != (
            "push", "main", "success", RELEASE_WORKFLOW):
        return False
    if any((run.get(key) or {}).get("full_name") != repository for key in ("repository", "head_repository")):
        return False
    commit = run.get("head_sha") or ""
    if not re.fullmatch(r"[0-9a-f]{40}", commit) or not isinstance(run.get("id"), int):
        return False
    return (subprocess.run(["git", "merge-base", "--is-ancestor", commit, "HEAD"]).returncode == 0
            and subprocess.run(["git", "diff", "--quiet", "--no-renames", commit, "HEAD",
                                "--", *BUILD_INPUTS]).returncode == 0)


def verify_runtime(directory: Path, platform: str):
    target = platform.replace("/", "-")
    manifest = json.loads((directory / f"manifest-{target}.json").read_text())
    if not isinstance(manifest, dict) or set(manifest) != {platform}:
        raise ValueError(f"unexpected manifest platforms for {target}")
    entry = manifest[platform]
    name = f"runtime-{target}.tar.gz"
    expected_python = "python/python.exe" if platform.startswith("windows/") else "python/bin/python3.12"
    if not isinstance(entry, dict) or entry.get("archive") != name or entry.get("python") != expected_python:
        raise ValueError(f"unexpected runtime layout for {target}")
    with (directory / name).open("rb") as stream:
        hasher = hashlib.sha256()
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            hasher.update(chunk)
    if hasher.hexdigest() != entry.get("sha256"):
        raise ValueError(f"runtime checksum mismatch for {target}")
    agent = directory / f"agent-{target}.tar.gz"
    if hashlib.sha256(agent.read_bytes()).hexdigest() != entry.get("agent_sha256"):
        raise ValueError(f"agent checksum mismatch for {target}")
    with tarfile.open(agent, "r:gz") as archive:
        names = {member.name.removeprefix("./") for member in archive.getmembers() if member.isfile()}
        if not REQUIRED_AGENT_FILES.issubset(names):
            raise ValueError(f"compiled agent is missing required entry points for {target}")
        bindings = {name for name in names if name.startswith("source/") and name.endswith(".py")}
        if bindings != PYTHON_BINDINGS:
            raise ValueError(f"unexpected Python bindings for {target}: {sorted(bindings ^ PYTHON_BINDINGS)}")
        if any(name.endswith(".go") for name in names):
            raise ValueError(f"compiled agent contains Go source for {target}")
        for member in archive.getmembers():
            if not member.isfile():
                continue
            name = member.name.removeprefix("./")
            if name == INSTRUCTION_FILE:
                if member.size > 128 or archive.extractfile(member).read().strip() != INSTRUCTION_PLACEHOLDER:
                    raise ValueError(f"expected instruction placeholder for {target}")
            elif name.endswith((".md", "guidance.json.gz")) or name.startswith(("source/skills/", "source/guidance/")):
                raise ValueError(f"unexpected loose agent guidance for {target}: {name}")
    return entry


def runtime_plan(previous=None):
    """Schedule native builds only for targets without a verified artifact."""
    builds, reuse = [], []
    for platform, runner in PLATFORMS.items():
        target = platform.replace("/", "-")
        if previous is not None:
            try:
                verify_runtime(previous / f"agent-runtime-{target}", platform)
            except (OSError, ValueError, tarfile.TarError, EOFError) as exc:
                print(f"Rebuilding {target} after verification failed: {exc}", file=sys.stderr)
            else:
                reuse.append(target)
                continue
        builds.append({"os": runner, "target": target})
    return {"include": builds}, reuse


def stage(source: Path, assets: Path, releases: Path):
    manifests = {}
    for platform in PLATFORMS:
        target = platform.replace("/", "-")
        directory = source / f"agent-runtime-{target}"
        manifests[platform] = verify_runtime(directory, platform)
    assets.mkdir(parents=True, exist_ok=True)
    releases.mkdir(parents=True, exist_ok=True)
    for platform, entry in manifests.items():
        target = platform.replace("/", "-")
        directory = source / f"agent-runtime-{target}"
        shutil.copy2(directory / entry["archive"], releases / entry["archive"])
        shutil.copy2(directory / f"agent-{target}.tar.gz", assets)
    (assets / "runtimes.json").write_text(json.dumps(manifests, indent=2, sort_keys=True) + "\n")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--input", type=Path)
    mode.add_argument("--previous-run", type=Path)
    mode.add_argument("--plan", action="store_true")
    parser.add_argument("--previous-dir", type=Path)
    parser.add_argument("--assets", type=Path, default=Path("threadify-go/internal/agentbundle/assets"))
    parser.add_argument("--release-dir", type=Path, default=Path("threadify-go/agent-release"))
    args = parser.parse_args()
    if args.previous_run:
        previous = json.loads(args.previous_run.read_text())
        if matching_release(previous, os.environ["GITHUB_REPOSITORY"]):
            print(f"run_id={previous['id']}")
    elif args.plan:
        matrix, reuse = runtime_plan(args.previous_dir)
        print(f"matrix={json.dumps(matrix)}")
        print(f"build_required={str(bool(matrix['include'])).lower()}")
        print(f"reuse={json.dumps(reuse)}")
    else:
        stage(args.input, args.assets, args.release_dir)
