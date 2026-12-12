# SDK releases. Pick the SDK with SDK=js, SDK=python or SDK=go.
SDK ?=

.PHONY: help sdk-version sdk-check sdk-release sdk-release-dry-run sdk-status sdk-protocol sdk-protocol-check

help:
	@echo "SDK releases (SDK=js, python or go):"
	@echo "  make sdk-version SDK=python V=0.5.1   bump the version files and CHANGELOG.md"
	@echo "  make sdk-check SDK=go                 run the SDK's CI checks locally"
	@echo "  make sdk-release SDK=js               check, tag, publish and wait for the registry"
	@echo "  make sdk-release-dry-run SDK=js       preflight and checks only; nothing is pushed"
	@echo "  make sdk-status SDK=python            tag, GitHub release, publish runs and registry"
	@echo "  make sdk-protocol                    regenerate Engine and SDK protobuf bindings"
	@echo "  make sdk-protocol-check              verify generated bindings match the shared contract"

sdk-protocol:
	@scripts/generate-sdk-protocol.sh

sdk-protocol-check:
	@scripts/generate-sdk-protocol.sh --check

sdk-version:
	@scripts/release-sdk.sh "$(SDK)" version "$(V)"

sdk-check:
	@scripts/release-sdk.sh "$(SDK)" check

sdk-release:
	@scripts/release-sdk.sh "$(SDK)" release

sdk-release-dry-run:
	@DRY_RUN=1 scripts/release-sdk.sh "$(SDK)" release

sdk-status:
	@scripts/release-sdk.sh "$(SDK)" status
