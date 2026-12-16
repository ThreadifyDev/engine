#!/usr/bin/env bash
# Regenerate the shared SDK wire contract, or verify committed generated files.
# Consumers install generated code; only maintainers need these generators.
set -euo pipefail
protocol_root=$(cd "$(dirname "$0")/.." && pwd)
protocol_mode=${1:-}
if [[ -n "$protocol_mode" && "$protocol_mode" != --check ]]; then
  printf 'Usage: %s [--check]\n' "$0" >&2
  exit 2
fi
protocol_schema="$protocol_root/proto/threadify/v1/sdk.proto"
protocol_tmp=$(mktemp -d "${TMPDIR:-/tmp}/threadify-protocol.XXXXXX")
trap 'rm -rf "$protocol_tmp"' EXIT
protocol_protoc=${PROTOC:-protoc}
protocol_python=${THREADIFY_PROTO_PYTHON:-"$protocol_root/threadify-sdk-python/.venv/bin/python"}
if [[ ! -x "$protocol_python" ]]; then
  printf 'Set THREADIFY_PROTO_PYTHON to Python with grpcio-tools==1.86.0 installed.\n' >&2
  exit 1
fi
# The Engine pins protobuf v1.36.12; installing in its module avoids resolving
# a moving latest version. All generator output is written to a temporary dir.
(cd "$protocol_root/threadify-go" && GOBIN="$protocol_tmp" go install google.golang.org/protobuf/cmd/protoc-gen-go)
if [[ $("$protocol_tmp/protoc-gen-go" --version) != 'protoc-gen-go v1.36.12' ]]; then
  printf 'Expected protoc-gen-go v1.36.12; coordinate the generator upgrade across SDKs.\n' >&2
  exit 1
fi
mkdir -p "$protocol_tmp/engine"
"$protocol_protoc" -I "$protocol_root/proto" \
  --plugin="protoc-gen-go=$protocol_tmp/protoc-gen-go" \
  --go_out="$protocol_tmp/engine" --go_opt=module=github.com/threadify/engine \
  "$protocol_schema"
if [[ "$protocol_mode" == --check ]]; then
  cmp "$protocol_tmp/engine/internal/sdkpb/sdk.pb.go" "$protocol_root/threadify-go/internal/sdkpb/sdk.pb.go"
else
  mkdir -p "$protocol_root/threadify-go/internal/sdkpb"
  cp "$protocol_tmp/engine/internal/sdkpb/sdk.pb.go" "$protocol_root/threadify-go/internal/sdkpb/sdk.pb.go"
fi
# Empty arrays trip nounset in macOS's Bash 3.2; positional arguments remain
# safe with both zero arguments (generation) and --check.
set --
if [[ "$protocol_mode" == --check ]]; then set -- --check; fi
PROTOC_GEN_GO="$protocol_tmp/protoc-gen-go" bash "$protocol_root/threadify-sdk-go/scripts/generate-proto.sh" "$@" "$protocol_schema"
PROTOC_GEN_GO="$protocol_tmp/protoc-gen-go" bash "$protocol_root/threadify-cli/scripts/generate-proto.sh" "$@" "$protocol_schema"
PROTOC_GEN_GO="$protocol_tmp/protoc-gen-go" bash "$protocol_root/threadify-cli/otel/scripts/generate-proto.sh" "$@" "$protocol_schema"
"$protocol_python" "$protocol_root/threadify-sdk-python/scripts/generate_proto.py" "$@" "$protocol_schema"
THREADIFY_PROTO_ROOT="$protocol_root/proto" node "$protocol_root/threadify-sdk/scripts/generate-grpc.js" "$@"
printf 'SDK protocol %s completed.\n' "${protocol_mode:---generate}"
