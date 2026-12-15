#!/bin/sh
set -eu

if ! command -v golangci-lint >/dev/null 2>&1; then
    echo "Install golangci-lint v2 and make sure it is on PATH." >&2
    exit 1
fi

cd "$1"
echo "Checking threadify-go/shared" >&2
(cd shared && golangci-lint run ./...)
echo "Checking threadify-go" >&2
golangci-lint run ./...
