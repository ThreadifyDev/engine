#!/usr/bin/env python3
"""Mutation check: does the E2E actually catch broken Engine behavior, and which Go tests die with it?

Usage:
  python3 e2e/workflow-eval/mutation_check.py [results.json] [mutant ...]
  python3 e2e/workflow-eval/mutation_check.py --no-go [results.json] [mutant ...]

For each mutant it patches one production behavior, rebuilds + installs + restarts the LOCAL
dev Engine (launchd `dev.threadify.engine`), runs the mutant's targeted E2E suite (a non-zero
exit means the E2E guards that behavior), then optionally runs `go test ./internal/...` on a
scratch Postgres database and records which Go tests also fail. Sources are always restored
and a clean Engine is reinstalled on exit.
"""

from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
import sys
import time
import urllib.parse as up
from pathlib import Path

EXPECTED_SURVIVORS = {
    # Three independent gates reject writes to a closed thread. Disabling all three still
    # leaves a fourth ("Thread is completed") in the thread-resolution path, so the E2E alone
    # cannot see them. Their Go tests are the only guard for each individual gate.
    "closed_thread_accepts_steps",
}

REPO = Path(__file__).resolve().parents[2]
GO = REPO / "threadify-go"
ENGINE_BIN = Path.home() / ".local/bin/threadify-engine"

# Each mutant entry: {"e2e_args": "...", "edits": [(rel_path, old, new), ...]}
MUTANTS: dict[str, dict] = {
    # --- Core workflow + unhappy path mutants ---
    "deny_ignored": {
        "e2e_args": "--mode workflow",
        "edits": [(
            "internal/service/code_rulebooks_flow.go",
            '\tcase rulebook.DecisionDeny:\n\t\tdenied := s.applyCodeCanDeniedVerdicts(ctx, rb.Name(), req, owner, thread, result.Verdicts, reply)',
            '\tcase "__never__":\n\t\tdenied := s.applyCodeCanDeniedVerdicts(ctx, rb.Name(), req, owner, thread, result.Verdicts, reply)',
        )],
    },
    "no_retry": {
        "e2e_args": "--mode workflow",
        "edits": [(
            "internal/service/job.go",
            "if !retryable || run.AttemptCount >= effectiveMaxAttempts(run) || ctx.Err() != nil {\n\t\treturn false, false",
            "if true || !retryable || run.AttemptCount >= effectiveMaxAttempts(run) || ctx.Err() != nil {\n\t\treturn false, false",
        )],
    },
    "job_failed_rules_skipped": {
        "e2e_args": "--mode workflow",
        "edits": [(
            "internal/service/code_rulebooks.go",
            "func (s *CodeRulebookService) EvaluateJobEvent(ctx context.Context, rb *rulebook.Bundle, thread *domain.Thread, outcome rulebook.JobOutcome) (*rulebook.Result, error) {\n",
            'func (s *CodeRulebookService) EvaluateJobEvent(ctx context.Context, rb *rulebook.Bundle, thread *domain.Thread, outcome rulebook.JobOutcome) (*rulebook.Result, error) {\n\tif outcome.Status == "failed" {\n\t\treturn &rulebook.Result{}, nil\n\t}\n',
        )],
    },
    "triggers_lost": {
        "e2e_args": "--mode workflow",
        "edits": [(
            "internal/repository/postgres/live_step_state.go",
            "func jobRunsParam(raw []byte) *string {\n\tif len(raw) == 0 {",
            "func jobRunsParam(raw []byte) *string {\n\tif true || len(raw) == 0 {",
        )],
    },
    "steps_stay_pending": {
        "e2e_args": "--mode workflow",
        "edits": [(
            "internal/repository/postgres/live_step_state.go",
            "\t\t\t\tstatus = EXCLUDED.status,\n\t\t\t\tvalidation_pending = false,\n\t\t\t\tretry_count = thread_step_states.retry_count +",
            "\t\t\t\tstatus = EXCLUDED.status,\n\t\t\t\tvalidation_pending = true,\n\t\t\t\tretry_count = thread_step_states.retry_count +",
        )],
    },
    "closed_thread_accepts_steps": {
        "e2e_args": "--mode workflow",
        "edits": [
            ("internal/service/thread_key.go", "func writableThread(thread *domain.Thread) error {\n\tif !thread.AcceptsSteps() {", "func writableThread(thread *domain.Thread) error {\n\tif false && !thread.AcceptsSteps() {"),
            ("internal/repository/postgres/live_thread.go", "\t\tif !threadStatus.AcceptsSteps() {", "\t\tif false && !threadStatus.AcceptsSteps() {"),
            ("internal/service/code_rulebooks_flow.go", "\tif !thread.AcceptsSteps() {\n", "\tif false && !thread.AcceptsSteps() {\n"),
        ],
    },
    # --- Focused Engine contract mutants ---
    "team_read_isolation_bypassed": {
        "e2e_args": "--mode focused --suite teams-isolation",
        "edits": [(
            "internal/repository/postgres/team_scope.go",
            "func TeamScopeFromContext(ctx context.Context) TeamScope {\n\tif ctx == nil {",
            "func TeamScopeFromContext(ctx context.Context) TeamScope {\n\tif true || ctx == nil {",
        )],
    },
    "thread_key_ignores_team": {
        "e2e_args": "--mode focused --suite teams-isolation",
        "edits": [(
            "internal/service/thread_key.go",
            "func scopedCorrelationKey(teamID string, defaultTeam bool, correlationID string) string {\n\tif defaultTeam || teamID == \"\" {",
            "func scopedCorrelationKey(teamID string, defaultTeam bool, correlationID string) string {\n\tif true || defaultTeam || teamID == \"\" {",
        )],
    },
    "rbac_write_guard_bypassed": {
        "e2e_args": "--mode focused --suite graphql-auth",
        "edits": [(
            "internal/app/management.go",
            "\t\tif err := requirePermission(loader, assigned, permission); err != nil {",
            "\t\tif err := requirePermission(loader, assigned, permission); false && err != nil {",
        )],
    },
    "thread_delete_skips_tombstone": {
        "e2e_args": "--mode focused --suite thread-lifecycle",
        "edits": [(
            "internal/retention/cleaner.go",
            "\t\t\tSELECT u.id, $2, NOW(), NULLIF($3, ''), $4, u.was_running\n\t\t\tFROM unnest($1::text[], $6::boolean[]) AS u(id, was_running)",
            "\t\t\tSELECT u.id, $2, NOW(), NULLIF($3, ''), $4, u.was_running\n\t\t\tFROM unnest($1::text[], $6::boolean[]) AS u(id, was_running) WHERE FALSE",
        )],
    },
    "draft_rulebook_allowed_live": {
        "e2e_args": "--mode focused --suite rulebook-lifecycle",
        "edits": [(
            "internal/service/code_rulebooks.go",
            "\tif wantLive && rulebookRec.LiveVersion == nil &&",
            "\tif false && wantLive && rulebookRec.LiveVersion == nil &&",
        )],
    },
    "tamper_check_always_valid": {
        "e2e_args": "--mode focused --suite profiles-integrity",
        "edits": [(
            "internal/repository/postgres/activity.go",
            "\tprevHash, eventCount, ok := walkActivityChain(snap.byPrevHash, snap.totalRows, status)\n\tif !ok {\n\t\treturn status, nil\n\t}",
            "\tprevHash, eventCount, ok := walkActivityChain(snap.byPrevHash, snap.totalRows, status)\n\tif !ok {\n\t\tstatus.Verified = true\n\t\tstatus.SignatureVerified = true\n\t\treturn status, nil\n\t}",
        )],
    },
}


def sh(cmd: str, **kw) -> subprocess.CompletedProcess[str]:
    return subprocess.run(cmd, shell=True, capture_output=True, text=True, **kw)


def pg_urls() -> tuple[str, str]:
    cfg = (Path.home() / ".config/threadify/config.yaml").read_text()
    live = re.search(r"postgres:\s*\n(?:\s+.*\n)*?\s+url:\s*[\"']?([^\"'\n]+)", cfg).group(1)
    p = up.urlparse(live)
    return up.urlunparse(p._replace(path="/postgres")), up.urlunparse(p._replace(path="/threadify_mutation_test"))


def install_engine() -> tuple[bool, str]:
    r = sh(f"cd {GO} && go build -o /tmp/threadify-engine-mut ./cmd/server")
    if r.returncode:
        return False, r.stderr[-600:]
    shutil.move("/tmp/threadify-engine-mut", str(ENGINE_BIN))
    uid = os.getuid()
    sh(f'launchctl kickstart -k "gui/{uid}/dev.threadify.engine"')
    for _ in range(40):
        if sh("curl -sf http://localhost:8080/health").returncode == 0:
            return True, ""
        time.sleep(1)
    return False, "engine did not become healthy"


def go_failures(test_url: str) -> tuple[list[str], list[str]]:
    env = {**os.environ, "THREADIFY_TEST_DATABASE_URL": test_url}
    r = subprocess.run("go test ./internal/... -count=1 -json", shell=True, cwd=GO, env=env, capture_output=True, text=True)
    failed, build_failed = set(), set()
    for line in r.stdout.splitlines():
        try:
            ev = json.loads(line)
        except json.JSONDecodeError:
            continue
        if ev.get("Action") == "fail" and ev.get("Test"):
            failed.add(f"{ev['Package'].split('/internal/')[-1]}::{ev['Test']}")
        if ev.get("Action") == "fail" and not ev.get("Test") and "build failed" in (ev.get("Output") or ""):
            build_failed.add(ev["Package"])
    return sorted(failed), sorted(build_failed)


def main() -> int:
    argv = list(sys.argv[1:])
    run_go = True
    if "--no-go" in argv:
        argv.remove("--no-go")
        run_go = False
    out_path = Path(argv[0]) if argv else Path("/tmp/mutation-results.json")
    only = set(argv[1:])

    admin, test_url = pg_urls()
    if run_go:
        sh(f'psql "{admin}" -c "DROP DATABASE IF EXISTS threadify_mutation_test" -c "CREATE DATABASE threadify_mutation_test"')
    results: dict = {}
    backups: dict[str, str] = {}
    try:
        base_failed: list[str] = []
        if run_go:
            base_failed, _ = go_failures(test_url)
            results["_baseline_go_failures"] = base_failed
        for name, spec in MUTANTS.items():
            if only and name not in only:
                continue
            e2e_args = spec["e2e_args"]
            edits = spec["edits"]
            print(f"=== mutant {name} ({e2e_args})", flush=True)
            for rel, old, new in edits:
                p = GO / rel
                backups.setdefault(rel, p.read_text())
                s = p.read_text()
                assert old in s, f"{name}: pattern not found in {rel}"
                p.write_text(s.replace(old, new, 1))
            ok, err = install_engine()
            entry: dict = {"installed": ok, "build_error": err, "e2e_args": e2e_args}
            if ok:
                e2e = sh(f"cd {REPO} && python3 e2e/workflow-eval/run_e2e.py {e2e_args} > /tmp/e2e_mut.log 2>&1", timeout=600)
                entry["e2e_killed"] = e2e.returncode != 0
                entry["as_expected"] = entry["e2e_killed"] != (name in EXPECTED_SURVIVORS)
                entry["e2e_tail"] = Path("/tmp/e2e_mut.log").read_text()[-900:]
                if run_go:
                    failed, build_failed = go_failures(test_url)
                    entry["go_killed"] = [t for t in failed if t not in base_failed and "CyclomaticComplexity" not in t]
                    entry["go_build_failed"] = build_failed
            results[name] = entry
            for rel, text in backups.items():
                (GO / rel).write_text(text)
            backups.clear()
            go_info = f" go_killed={len(entry.get('go_killed', []))}" if run_go else ""
            print(f"    e2e_killed={entry.get('e2e_killed')} as_expected={entry.get('as_expected')}{go_info}", flush=True)
            out_path.write_text(json.dumps(results, indent=2))
    finally:
        for rel, text in backups.items():
            (GO / rel).write_text(text)
        install_engine()
        if run_go:
            sh(f'psql "{admin}" -c "DROP DATABASE IF EXISTS threadify_mutation_test"')
        out_path.write_text(json.dumps(results, indent=2))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
