#!/usr/bin/env bash
# Regenerate lightweight public SDK type stubs under
# threadify-go/skills/sdk-guidance/references/, or verify them with --check.
set -euo pipefail

repo_root=$(cd "$(dirname "$0")/.." && pwd)
exec python3 "$repo_root/scripts/sync-sdk-types.py" "$@"
