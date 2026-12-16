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

echo "Checking threadify-go/tests" >&2
(cd tests && golangci-lint run ./...)

# The standalone integration tests have their own module.
echo "Checking threadify-go/tests dependencies" >&2
if ! go -C tests mod tidy -diff; then
    echo "Check the error above. To update the test module, run 'go -C threadify-go/tests mod tidy' from the repository root." >&2
    exit 1
fi

# Sibling modules are checked when present beside the target threadify-go directory.
if [ -f ../threadify-agent/native/.golangci.yml ]; then
    if [ -f ../threadify-agent/.harnest/sdk/go/go.mod ] && [ -f ../threadify-agent/native/guidance.json.gz ]; then
        echo "Checking threadify-agent/native" >&2
        (cd ../threadify-agent/native && golangci-lint run ./...)
    else
        echo "Skipping threadify-agent/native (generated runtime deps not synced; linted in agent-runtime CI)" >&2
    fi
fi

if [ -f ../examples/order-fulfillment-jobs/.golangci.yml ]; then
    echo "Checking examples/order-fulfillment-jobs" >&2
    (cd ../examples/order-fulfillment-jobs && golangci-lint run ./...)
fi
