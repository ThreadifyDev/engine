Process specialists are short-lived `harnest.agent.SubAgent` instances created by
`lib/process_design.py`, with explicit role instructions and the configured model
gateway. Their histories are private to each assignment; they inherit caller
identity through Harnest. They do not receive browser write or approval tools.

Large sources are mapped to parallel analysis tasks, reduced through bounded
synthesis groups, and translated into a reviewable understanding. After user
confirmation, separate resource authors run concurrently from the approved
understanding. Review tasks inspect bounded artifact groups. The Engine persists
task results and rejects stale/cancelled writes. `THREADIFY_PROCESS_CONCURRENCY`
sets parallel task capacity (default 3, bounded to 1–8).
