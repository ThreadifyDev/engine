"""Protect runtime imports, metadata and shared build inputs during pruning."""
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from prune import prune_runtime, trim_native_libraries


class PruneRuntimeTests(unittest.TestCase):
    def test_posix_and_windows_layouts(self):
        for executable, library in (("python/bin/python3.12", "python/lib/python3.12"),
                                    ("python/python.exe", "python/Lib")):
            with self.subTest(executable=executable), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                removed = [
                    "python/include/Python.h", "python/Include/Python.h", "python/libs/python312.lib",
                    "python/lib/libpython3.12.a", "python/lib/pkgconfig/python.pc",
                    "python/bin/python", "python/bin/python3", "python/bin/pip3.12",
                    "python/bin/python3.12-config", "python/share/man/python.1", "python/Scripts/pip.exe",
                    library + "/ensurepip/_bundled/pip.whl",
                    library + "/site-packages/pip/__init__.py",
                    library + "/site-packages/pip-1.dist-info/METADATA",
                    library + "/site-packages/setuptools/__init__.py",
                    library + "/site-packages/_distutils_hack/__init__.py",
                    library + "/site-packages/distutils-precedence.pth",
                    library + "/test/test_json.py", "packages/provider/tests/fixture.json",
                    "packages/provider/__pycache__/runtime.pyc", "packages/.cache/index.json",
                    "packages/bin/installer", "packages/Scripts/installer.exe",
                    "packages/litellm/proxy/_experimental/out/index.html",
                    "packages/litellm/proxy/swagger/swagger-ui-bundle.js",
                    "packages/litellm/proxy/_lazy_openapi_snapshot.json",
                    "packages/google/adk/cli/browser/main.js",
                    "packages/botocore/data/s3/2006-03-01/service-2.json.gz",
                    "packages/botocore/data/ec2/2016-11-15/examples-1.json",
                    library + "/idlelib/editor.py", library + "/tkinter/__init__.py",
                    "python/lib/libtcl9.0.dylib", "python/lib/tk9.0/tk.tcl",
                    "python/DLLs/_tkinter.pyd", "python/tcl/tcl8.6/init.tcl",
                ]
                kept = [
                    executable, library + "/json/__init__.py", library + "/_sysconfigdata.py",
                    "python/lib/libpython3.12.so", "python/python312.dll",
                    "python/share/licenses/LICENSE", "packages/provider/runtime.py",
                    "packages/provider/test_client.py", "packages/provider/models/index.json",
                    "packages/provider/native.so", "packages/provider/native.pyd",
                    "packages/provider-1.dist-info/METADATA", "packages/provider-1.dist-info/entry_points.txt",
                    "packages/provider-1.dist-info/licenses/LICENSE", "packages/packaging/__init__.py",
                    "packages/botocore/data/endpoints.json", "packages/botocore/session.py",
                    "packages/litellm/model_prices_and_context_window_backup.json",
                    "packages/litellm/litellm_core_utils/tokenizers/deepseek_tokenizer.json",
                    "packages/google/adk/cli/__init__.py", "packages/litellm/proxy/__init__.py",
                ]
                for name in removed + kept:
                    path = root / name
                    path.parent.mkdir(parents=True, exist_ok=True)
                    path.write_text("fixture")
                prune_runtime(root, executable)
                for name in removed:
                    self.assertFalse((root / name).exists(), name)
                for name in kept:
                    self.assertEqual((root / name).read_text(), "fixture", name)
                prune_runtime(root, executable)  # Repeatable, including absent optional paths.

    @patch("prune.platform.system", return_value="Linux")
    def test_keep_libpython_when_referenced(self, _system):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            executable = "python/bin/python3.12"
            interpreter = root / executable
            library = root / "python/lib/libpython3.12.so.1.0"
            extension = root / "packages/provider.so"
            for path in (interpreter, library, extension):
                path.parent.mkdir(parents=True)
                path.write_bytes(b"fixture")
            for consumer in (extension, interpreter):
                consumer.write_bytes(b"linked to libpython3.12.so.1.0")
                trim_native_libraries(root, executable)
                self.assertTrue(library.exists())
                consumer.write_bytes(b"fixture")
            trim_native_libraries(root, executable)
            self.assertFalse(library.exists())

    def test_native_tools_never_edit_shared_inputs(self):
        for system, magic, tool in (("Darwin", b"\xca\xfe\xba\xbe", "lipo"), ("Linux", b"\x7fELF", "strip")):
            with self.subTest(system=system), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                original = root / "cache"
                original.write_bytes(magic + b"original")
                extension = root / "packages/provider.so"
                extension.parent.mkdir()
                os.link(original, extension)

                def rewrite(args, check):
                    self.assertTrue(check)
                    self.assertEqual(args[0], tool)
                    Path(args[-1]).write_bytes(b"trimmed")

                with patch("prune.platform.system", return_value=system), patch("prune.subprocess.run", rewrite):
                    trim_native_libraries(root, "python/bin/python3.12")
                self.assertEqual(extension.read_bytes(), b"trimmed")
                self.assertEqual(original.read_bytes(), magic + b"original")


if __name__ == "__main__":
    unittest.main()
