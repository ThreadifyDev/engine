# Pinned runtime build input

Threadify uses `harnest-0.3.1+threadify.1-py3-none-any.whl` for its agent and
tests. This is a local build of [Harnest v0.3.1](https://github.com/Usefused/harnest/tree/f2194b12cea3e185dbdd7aeee93b77a2ce6c33b2)
with the unreleased Python fixes for ADK tool scheduling, SubAgent session
identity, credential cleanup and combined-store deletion. The wheel includes
the Python sources and Apache-2.0 license metadata.

The wheel SHA-256 is `b573b78e800f6ed9e26909dc95dd162c09a6968ddf407867837a60efea729fe9`.
The upstream Go compiler revision is `f2194b12cea3e185dbdd7aeee93b77a2ce6c33b2`.

## Build the matching CLI

The [Engine workflow](../../../.github/workflows/engine-ci.yml) embeds this
wheel in the v0.3.1 Go CLI and takes the version from its filename. Use that
same CLI for frozen sync, tests and compilation. A stock CLI can rewrite the
locks to select its own embedded runtime.

For macOS on Apple silicon, run from the Threadify repository root with Go,
Python 3.12 and uv available. The CLI stays local to this project.

```bash
compiler=$(mktemp -d)
git clone --depth 1 --branch v0.3.1 https://github.com/Usefused/harnest.git "$compiler"
cp threadify-agent/runtime/vendor/*.whl "$compiler/internal/runtimewheel/assets/"
mkdir -p threadify-agent/.harnest/bin
export PATH="$PWD/threadify-agent/.harnest/bin:$PATH"
output="$PWD/threadify-agent/.harnest/bin/harnest"
(
  cd "$compiler" && python3 scripts/prepare_uv_assets.py --target darwin-arm64 &&
  mkdir -p internal/agentlauncher/assets &&
  go build -trimpath -ldflags="-s -w" -o internal/agentlauncher/assets/agent_darwin_arm64 ./cmd/harnest-agent &&
  go build -tags harnest_release -ldflags="-X main.version=0.3.1+threadify.1" -o "$output" ./cmd/harnest
)
harnest --version
```

For the next upstream release containing these fixes, update the wheel and
compiler revision together, refresh both profile locks, then rebuild the
runtime archives and embedded manifest. The portable runtime uses CPython
3.12.14 installed by uv and hash-pinned third-party dependencies.
