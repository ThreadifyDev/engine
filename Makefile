# SDK releases. Pick the SDK with SDK=js, SDK=python or SDK=go.
SDK ?=

.PHONY: help sdk-version sdk-check sdk-release sdk-release-dry-run sdk-status sdk-protocol sdk-protocol-check sync-sdk-types sync-sdk-types-check sync-cli-skills e2e-mcp-protocol e2e-focused e2e-workflow e2e-engine

help:
	@echo "SDK releases (SDK=js, python or go):"
	@echo "  make sdk-version SDK=python V=0.5.1   bump the version files and CHANGELOG.md"
	@echo "  make sdk-check SDK=go                 run the SDK's CI checks locally"
	@echo "  make sdk-release SDK=js               check, tag, publish and wait for the registry"
	@echo "  make sdk-release-dry-run SDK=js       preflight and checks only; nothing is pushed"
	@echo "  make sdk-status SDK=python            tag, GitHub release, publish runs and registry"
	@echo "  make sdk-protocol                    regenerate Engine and SDK protobuf bindings"
	@echo "  make sdk-protocol-check              verify generated bindings match the shared contract"
	@echo "  make sync-sdk-types                  regenerate SDK type stubs in sdk-guidance/references"
	@echo "  make sync-sdk-types-check            verify SDK type stubs match sibling SDK repos"
	@echo "  make sync-cli-skills                 sync canonical Engine skills into threadify-cli"
	@echo ""
	@echo "Real-world E2E (Engine + MCP + CLI + SDK):"
	@echo "  make e2e-mcp-protocol                verify live Engine MCP 2026-07-28 protocol & skills"
	@echo "  make e2e-focused                     run focused Engine contract suites (auth, teams, lifecycle, rulebooks, profiles/integrity, cross-SDK)"
	@echo "  make e2e-workflow                    deterministic live workflow E2E (zero LLM cost)"
	@echo "  make e2e-engine                      full zero-LLM Engine E2E (mcp-protocol + focused + workflow)"

sync-sdk-types:
	@scripts/sync-sdk-types.sh

sync-sdk-types-check:
	@scripts/sync-sdk-types.sh --check

sync-cli-skills:
	@$(MAKE) -C threadify-go sync-cli-skills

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

E2E_FLAGS ?=

e2e-mcp-protocol:
	@python3 e2e/workflow-eval/run_e2e.py --mode mcp-protocol $(E2E_FLAGS)

e2e-focused:
	@python3 e2e/workflow-eval/run_e2e.py --mode focused $(E2E_FLAGS)

e2e-workflow:
	@python3 e2e/workflow-eval/run_e2e.py --mode workflow $(E2E_FLAGS)

e2e-engine:
	@THREADIFY_E2E_RUN=1 go test -C threadify-go -v ./cmd/server -run '^TestEngineWorkflowAndContractE2E$$' -count=1 -timeout=10m
