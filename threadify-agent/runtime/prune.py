"""Trim the headless, gateway-only runtime before packaging."""
from pathlib import Path
import platform
import shutil
import subprocess
import tempfile


def trim_native_libraries(root: Path, executable: str):
    """Keep the current CPU and dynamic symbols without modifying uv cache links."""
    system = platform.system()
    if system not in {"Darwin", "Linux"}:
        return
    packages = root / "packages"
    lib = root / "python/lib"
    # The pinned POSIX interpreters contain CPython. Only embedders need the
    # separate shared library. Keep it if any runtime binary references it.
    shared = list(lib.glob("libpython*.so*")) + list(lib.glob("libpython*.dylib"))
    libraries = [p for folder in (packages, lib) for pattern in ("*.so", "*.so.*", "*.dylib")
                 for p in folder.rglob(pattern) if p.is_file() and p not in shared]
    if shared and not any(b"libpython" in p.read_bytes() for p in [root / executable, *libraries]):
        for path in shared:
            path.unlink()

    for path in libraries:
        if path.suffix != ".so" or packages not in path.parents:
            continue
        with path.open("rb") as stream:
            magic = stream.read(4)
        if system == "Darwin" and magic in (b"\xca\xfe\xba\xbe", b"\xca\xfe\xba\xbf"):
            command = ["lipo", str(path), "-thin", platform.machine(), "-output"]
        elif system == "Linux" and magic == b"\x7fELF":
            command = ["strip", "--strip-unneeded", str(path), "-o"]
        else:
            continue
        with tempfile.TemporaryDirectory(dir=path.parent) as directory:
            output = Path(directory) / path.name
            subprocess.run([*command, str(output)], check=True)
            shutil.copymode(path, output)
            output.replace(path)


def prune_runtime(root: Path, executable: str):
    def remove(path):
        if path.is_symlink() or path.is_file():
            path.unlink()
        elif path.is_dir():
            shutil.rmtree(path)

    python = root / "python"
    packages = root / "packages"
    # The Engine owns the UI and connects only to an OpenAI-compatible gateway.
    # Keep SDK code, shared endpoint metadata, tokenizers and model prices.
    for name in ("google/adk/cli/browser", "litellm/proxy/_experimental/out",
                 "litellm/proxy/swagger", "litellm/proxy/_lazy_openapi_snapshot.json"):
        remove(packages / name)
    for service in (packages / "botocore/data").glob("*"):
        if service.is_dir():
            remove(service)

    # A headless service never starts the Tcl/Tk desktop or IDLE.
    for pattern in ("lib/libtcl*", "lib/tcl*", "lib/tk*", "lib/itcl*", "lib/thread3.*",
                    "lib/python3.12/lib-dynload/_tkinter*", "tcl", "DLLs/_tkinter.pyd",
                    "DLLs/tcl*.dll", "DLLs/tk*.dll"):
        for path in python.glob(pattern):
            remove(path)
    # CPython's bootstrap installers are unrelated to the locked --target packages.
    for path in (python / "include", python / "Include", python / "libs",
                 python / "share/man", python / "share/doc", python / "Scripts",
                 root / "packages/bin", root / "packages/Scripts"):
        remove(path)
    for library in (python / "lib/python3.12", python / "Lib"):
        for name in ("idlelib", "tkinter", "turtle.py", "turtledemo"):
            remove(library / name)
        remove(library / "ensurepip")
        for pattern in ("pip", "pip-*.dist-info", "setuptools", "setuptools-*.dist-info",
                        "pkg_resources", "_distutils_hack", "distutils-precedence.pth",
                        "wheel", "wheel-*.dist-info"):
            for path in (library / "site-packages").glob(pattern):
                remove(path)
    # The launcher uses this exact interpreter, so copied aliases need not each
    # occupy a full executable in our link-free archives.
    binary = root / executable
    for path in (python / "bin").glob("*"):
        if path != binary and (path.name in ("python", "python3") or
                               path.name.endswith("-config") or
                               path.name.startswith(("pip", "idle", "pydoc", "2to3"))):
            remove(path)
    for path in sorted(root.rglob("*"), key=lambda p: len(p.parts), reverse=True):
        if path.is_dir() and path.name in {
            "test", "tests", "__pycache__", ".pytest_cache", ".mypy_cache",
            ".ruff_cache", ".cache", "pkgconfig",
        }:
            remove(path)
        elif path.is_file() and path.suffix in {".pyc", ".pyo", ".a"}:
            remove(path)
