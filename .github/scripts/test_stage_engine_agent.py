"""Release staging rejects missing or substituted platform runtimes."""
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import unittest

spec = importlib.util.spec_from_file_location("stage_agent", Path(__file__).with_name("stage-engine-agent.py"))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
check_spec = importlib.util.spec_from_file_location("check_agent", Path(__file__).resolve().parents[2] / "threadify-go/scripts/check-agent-bundle.py")
checker = importlib.util.module_from_spec(check_spec)
check_spec.loader.exec_module(checker)


class ReleaseSourceTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.addCleanup(os.chdir, os.getcwd())
        os.chdir(temp.name)
        self.git("init", "-q")
        self.git("config", "user.name", "Release test")
        self.git("config", "user.email", "release@example.test")
        self.commit("threadify-agent/agent.py")
        self.repo = "ThreadifyDev/engine"
        self.run = dict(id=123, event="push", head_branch="main", conclusion="success",
                        path=module.RELEASE_WORKFLOW, head_sha=self.git("rev-parse", "HEAD"),
                        repository={"full_name": self.repo}, head_repository={"full_name": self.repo})

    def git(self, *args):
        return subprocess.check_output(["git", *args], text=True).strip()

    def commit(self, path):
        file = Path(path)
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text("change\n")
        self.git("add", path)
        self.git("commit", "-qm", path)

    def test_engine_changes_reuse_but_agent_or_build_changes_rebuild(self):
        self.commit("threadify-go/server.go")
        self.assertTrue(module.matching_release(self.run, self.repo))
        self.commit("threadify-agent/tests/unit/test_agent.py")
        self.assertTrue(module.matching_release(self.run, self.repo))
        self.commit("threadify-agent/README.md")
        self.assertTrue(module.matching_release(self.run, self.repo))
        for path in ("threadify-agent/runtime/vendor/harnest.whl", "threadify-agent/harnest-runtime.lock",
                     "threadify-agent/runtime/smoke.py", ".github/workflows/engine-ci.yml",
                     module.RELEASE_WORKFLOW, ".github/scripts/stage-engine-agent.py"):
            with self.subTest(path=path):
                self.run["head_sha"] = self.git("rev-parse", "HEAD")
                self.commit(path)
                self.assertFalse(module.matching_release(self.run, self.repo))

    def test_accepts_only_successful_main_releases_from_this_repo(self):
        self.assertFalse(module.matching_release(None, self.repo))
        for key, value in (("event", "pull_request"), ("conclusion", "failure"),
                           ("id", None), ("head_sha", "HEAD"), ("head_repository", None),
                           ("head_branch", "other"), ("path", ".github/workflows/other.yml"),
                           ("head_repository", {"full_name": "fork/engine"}),
                           ("repository", {"full_name": "other/engine"})):
            with self.subTest(key=key):
                self.assertFalse(module.matching_release({**self.run, key: value}, self.repo))

    def test_newer_source_is_not_reused_for_an_older_tag(self):
        base = self.run["head_sha"]
        self.commit("threadify-go/server.go")
        self.run["head_sha"] = self.git("rev-parse", "HEAD")
        self.git("checkout", "-q", "--detach", base)
        self.assertFalse(module.matching_release(self.run, self.repo))


class StageTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.root = Path(self.temp.name)
        self.inputs = self.root / "inputs"
        self.assets = self.root / "internal/agentbundle/assets"
        self.releases = self.root / "agent-release"
        for platform in module.PLATFORMS:
            target = platform.replace("/", "-")
            directory = self.inputs / f"agent-runtime-{target}"
            directory.mkdir(parents=True)
            archive = directory / f"runtime-{target}.tar.gz"
            archive.write_bytes(platform.encode())
            agent = directory / f"agent-{target}.tar.gz"
            with tarfile.open(agent, "w:gz") as bundle:
                for name in module.REQUIRED_AGENT_FILES | module.PYTHON_BINDINGS:
                    content = module.INSTRUCTION_PLACEHOLDER if name == module.INSTRUCTION_FILE else platform.encode()
                    info = tarfile.TarInfo(name)
                    info.size = len(content)
                    bundle.addfile(info, io.BytesIO(content))
            manifest = {platform: {"archive": archive.name, "sha256": hashlib.sha256(archive.read_bytes()).hexdigest(),
                                   "agent_sha256": hashlib.sha256(agent.read_bytes()).hexdigest(),
                                   "python": "python/python.exe" if platform.startswith("windows/") else "python/bin/python3.12"}}
            (directory / f"manifest-{target}.json").write_text(json.dumps(manifest))

    def tearDown(self):
        self.temp.cleanup()

    def stage(self):
        module.stage(self.inputs, self.assets, self.releases)

    def test_workflow_skips_matrix_only_on_full_reuse(self):
        for args, required in (([], True), (["--previous-dir", self.inputs], False)):
            result = subprocess.check_output([sys.executable, module.__file__, "--plan", *args], text=True)
            outputs = dict(line.split("=", 1) for line in result.splitlines())
            self.assertEqual(outputs["build_required"], str(required).lower())
            self.assertEqual(bool(json.loads(outputs["matrix"])["include"]), required)
            self.assertEqual(len(json.loads(outputs["reuse"])), 0 if required else len(module.PLATFORMS))

    def test_verified_runtimes_skip_all_native_builds(self):
        matrix, reuse = module.runtime_plan(self.inputs)
        self.assertEqual(matrix["include"], [])
        self.assertCountEqual(reuse, ["linux-amd64", "linux-arm64", "windows-amd64", "darwin-arm64"])
        self.stage()

    def test_no_previous_artifacts_builds_every_platform(self):
        matrix, reuse = module.runtime_plan()
        self.assertEqual(reuse, [])
        self.assertEqual(len(matrix["include"]), 4)
        self.assertEqual(module.runtime_plan(self.root / "missing"), (matrix, reuse))

    def test_partial_reuse_rebuilds_only_missing_or_corrupt_targets(self):
        (self.inputs / "agent-runtime-linux-arm64/manifest-linux-arm64.json").unlink()
        (self.inputs / "agent-runtime-windows-amd64/runtime-windows-amd64.tar.gz").write_bytes(b"corrupt")
        matrix, reuse = module.runtime_plan(self.inputs)
        self.assertCountEqual(reuse, ["linux-amd64", "darwin-arm64"])
        self.assertCountEqual(matrix["include"], [
            {"os": "ubuntu-24.04-arm", "target": "linux-arm64"},
            {"os": "windows-latest", "target": "windows-amd64"},
        ])

    def test_bad_manifest_rebuilds_only_affected_target(self):
        for manifest in ("{", "[]", '{"linux/amd64":null}', '{"linux/arm64":{}}'):
            (self.inputs / "agent-runtime-linux-amd64/manifest-linux-amd64.json").write_text(manifest)
            matrix, reuse = module.runtime_plan(self.inputs)
            self.assertEqual(matrix["include"], [{"os": "ubuntu-latest", "target": "linux-amd64"}])
            self.assertNotIn("linux-amd64", reuse)

    def test_stages_the_matching_agent_for_each_platform(self):
        self.stage()
        self.assertEqual(set(json.loads((self.assets / "runtimes.json").read_text())), set(module.PLATFORMS))
        self.assertEqual(len(list(self.releases.glob("*.tar.gz"))), len(module.PLATFORMS))
        for platform in module.PLATFORMS:
            target = platform.replace("/", "-")
            name = f"agent-{target}.tar.gz"
            self.assertEqual((self.assets / name).read_bytes(), (self.inputs / f"agent-runtime-{target}" / name).read_bytes())

    def test_substituted_mac_agent_forces_rebuild_and_blocks_staging(self):
        mac = self.inputs / "agent-runtime-darwin-arm64"
        linux = self.inputs / "agent-runtime-linux-amd64/agent-linux-amd64.tar.gz"
        (mac / "agent-darwin-arm64.tar.gz").write_bytes(linux.read_bytes())
        matrix, reuse = module.runtime_plan(self.inputs)
        self.assertEqual(matrix["include"], [{"os": "macos-15", "target": "darwin-arm64"}])
        self.assertNotIn("darwin-arm64", reuse)
        with self.assertRaisesRegex(ValueError, "agent checksum"):
            self.stage()
        self.assertFalse(self.assets.exists())

    def test_release_gate_rejects_substitution_after_staging(self):
        self.stage()
        (self.assets / "agent-windows-amd64.tar.gz").write_bytes(b"wrong")
        with self.assertRaisesRegex(ValueError, "agent archive"):
            checker.check(self.root)

    def test_release_gate_accepts_complete_stage_and_rejects_missing_archive(self):
        self.stage()
        checker.check(self.root)
        (self.releases / "runtime-windows-amd64.tar.gz").unlink()
        with self.assertRaises(FileNotFoundError):
            checker.check(self.root)

    def test_release_gate_rejects_partial_platform_manifest(self):
        self.stage()
        manifest = self.assets / "runtimes.json"
        contents = json.loads(manifest.read_text())
        del contents["linux/amd64"]
        manifest.write_text(json.dumps(contents))
        with self.assertRaisesRegex(ValueError, "requires pinned runtimes"):
            checker.check(self.root)

    def test_tampered_runtime_is_rejected_before_staging(self):
        (self.inputs / "agent-runtime-darwin-arm64/runtime-darwin-arm64.tar.gz").write_bytes(b"substituted")
        with self.assertRaisesRegex(ValueError, "checksum mismatch"):
            self.stage()
        self.assertFalse(self.assets.exists())

    def test_missing_platform_is_rejected(self):
        (self.inputs / "agent-runtime-windows-amd64/manifest-windows-amd64.json").unlink()
        with self.assertRaises(FileNotFoundError):
            self.stage()
        self.assertFalse(self.assets.exists())

    def test_substituted_archive_path_is_rejected(self):
        path = self.inputs / "agent-runtime-linux-amd64/manifest-linux-amd64.json"
        manifest = json.loads(path.read_text())
        manifest["linux/amd64"]["archive"] = "../../outside.tar.gz"
        path.write_text(json.dumps(manifest))
        with self.assertRaisesRegex(ValueError, "runtime layout"):
            self.stage()

    def replace_linux_agent(self, names, instructions=module.INSTRUCTION_PLACEHOLDER):
        directory = self.inputs / "agent-runtime-linux-amd64"
        agent = directory / "agent-linux-amd64.tar.gz"
        with tarfile.open(agent, "w:gz") as bundle:
            for name in names:
                data = instructions if name == module.INSTRUCTION_FILE else b""
                info = tarfile.TarInfo(name)
                info.size = len(data)
                bundle.addfile(info, io.BytesIO(data))
        path = directory / "manifest-linux-amd64.json"
        manifest = json.loads(path.read_text())
        manifest["linux/amd64"]["agent_sha256"] = hashlib.sha256(agent.read_bytes()).hexdigest()
        path.write_text(json.dumps(manifest))

    def test_plaintext_guidance_is_rejected(self):
        valid = module.REQUIRED_AGENT_FILES | module.PYTHON_BINDINGS
        self.replace_linux_agent(valid, instructions=b"private instructions")
        with self.assertRaisesRegex(ValueError, "placeholder"):
            self.stage()
        for name in ("source/skills/process-design/SKILL.md", "source/guidance.json.gz"):
            self.replace_linux_agent(valid | {name})
            with self.assertRaisesRegex(ValueError, "loose agent guidance"):
                self.stage()

    def test_incomplete_agent_is_rejected(self):
        self.replace_linux_agent(["harnest-manifest.json", "launch.py"])
        with self.assertRaisesRegex(ValueError, "entry points"):
            self.stage()

    def test_partial_native_migration_is_rejected(self):
        self.replace_linux_agent((module.REQUIRED_AGENT_FILES | module.PYTHON_BINDINGS) -
                                 {"source/tools/get_rulebook.unit"})
        with self.assertRaisesRegex(ValueError, "entry points"):
            self.stage()

    def test_server_python_is_rejected(self):
        self.replace_linux_agent(module.REQUIRED_AGENT_FILES | module.PYTHON_BINDINGS | {"source/lib/process_design.py"})
        with self.assertRaisesRegex(ValueError, "Python bindings"):
            self.stage()

    def test_agent_containing_go_source_is_rejected_even_with_matching_checksum(self):
        self.replace_linux_agent(module.REQUIRED_AGENT_FILES | module.PYTHON_BINDINGS | {"source/native/main.go"})
        with self.assertRaisesRegex(ValueError, "Go source"):
            self.stage()


if __name__ == "__main__":
    unittest.main()
