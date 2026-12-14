#!/usr/bin/env python3
"""Complete Harnest's pinned dependency locks for every runtime platform."""
from pathlib import Path
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[1]
WHEEL_MARKER = "__HARNEST_RELEASE_WHEEL_URI__"


def main():
    wheel_uri = next((ROOT / "runtime/vendor").glob("*.whl")).as_uri()
    resolved = {}
    with tempfile.TemporaryDirectory(prefix="threadify-agent-lock-") as temporary:
        work = Path(temporary)
        for profile in ("runtime", "development"):
            path = ROOT / f"harnest-{profile}.lock"
            header, fingerprint, body = path.read_text().split("\n", 2)
            if header != "# harnest-runtime-lock: 1" or body.count(WHEEL_MARKER) != 1:
                raise ValueError(f"Invalid Harnest lock: {path}")
            requirements = work / f"{profile}.in"
            output = work / f"{profile}.txt"
            requirements.write_text(body.replace(WHEEL_MARKER, wheel_uri))
            # Existing versions stay pinned; universal resolution adds conditional dependencies.
            subprocess.run([
                "uv", "pip", "compile", str(requirements), "--universal",
                "--find-links", str(ROOT / "runtime/sdk"),
                "--python-version", "3.12", "--generate-hashes", "--no-header",
                "--no-annotate", "--output-file", str(output),
            ], check=True)
            resolved[path] = "\n".join((header, fingerprint, output.read_text().replace(wheel_uri, WHEEL_MARKER)))
        for path, contents in resolved.items():
            path.write_bytes(contents.encode())


if __name__ == "__main__":
    main()
