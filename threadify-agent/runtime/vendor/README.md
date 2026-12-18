# Pinned runtime build input

Threadify uses the unmodified upstream `harnest-0.5.0-py3-none-any.whl` built
from [Harnest v0.5.0](https://github.com/Usefused/harnest/tree/a4bd989718452e149fcf723b84e1526380e9cfa8).
No Threadify patches are carried on top of upstream Harnest; the wheel is
checked in only to provide a deterministic SHA-256 input for hash-locked
`uv pip sync` across all four release platforms.

The wheel SHA-256 is `43e0feee32913252560345646852edad22d8084bb8ec3abd9d69ccd6f9dfec41`.
The upstream Go compiler revision is `a4bd989718452e149fcf723b84e1526380e9cfa8`.

## Build the matching CLI

The [Engine workflow](../../../.github/workflows/engine-ci.yml) embeds this
wheel in the v0.5.0 Go CLI and takes the version from its filename. Use that
same CLI for frozen sync, tests and compilation.

For macOS on Apple silicon, run from the Threadify repository root with Go,
Python 3.12 and uv available. The CLI stays local to this project.

```bash
compiler=$(mktemp -d)
git clone --depth 1 --branch v0.5.0 https://github.com/Usefused/harnest.git "$compiler"
cp threadify-agent/runtime/vendor/*.whl "$compiler/internal/runtimewheel/assets/"
mkdir -p threadify-agent/.harnest/bin
export PATH="$PWD/threadify-agent/.harnest/bin:$PATH"
output="$PWD/threadify-agent/.harnest/bin/harnest"
(
  cd "$compiler" && python3 scripts/prepare_uv_assets.py --target darwin-arm64 &&
  mkdir -p internal/agentlauncher/assets &&
  go build -trimpath -ldflags="-s -w" -o internal/agentlauncher/assets/agent_darwin_arm64 ./cmd/harnest-agent &&
  go build -tags harnest_release -ldflags="-X main.version=0.5.0" -o "$output" ./cmd/harnest
)
harnest --version
```

To upgrade to a newer upstream release, build `uv build --wheel` from the target
tag, replace the wheel here, update the compiler revision in
`.github/workflows/engine-ci.yml`, refresh both profile locks, and rebuild the
runtime archives and embedded manifest.
