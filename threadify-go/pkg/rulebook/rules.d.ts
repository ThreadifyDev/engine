// Types for "@threadify/rules", the Threadify rules SDK.
//
// The SDK isn't published to npm. It ships inside the Threadify engine, which
// runs rulebooks in a sandbox; the CLI downloads this file so editors can
// autocomplete. The implementation is sdk.js in the same engine package.
declare module "@threadify/rules" {
  export type Severity = "critical" | "major" | "minor" | "warning" | "info";

  /** Plain JSON data, as stored on steps and in evidence. */
  export type Json = string | number | boolean | null | Json[] | { [key: string]: Json };

  export interface Step {
    readonly name: string;
    /** e.g. "success", "failed", "in_progress". */
    readonly status: string;
    readonly context: Readonly<Record<string, Json>>;
    /**
     * Authenticated API key / principal ID that recorded the step (NOT the SDK
     * service name or end-user ID). Use `step.service` for the SDK service name,
     * or put human/business actor IDs in `step.context` when services share a key.
     */
    readonly actor: string;
    /** The SDK service name that recorded the step. */
    readonly service: string;
    /** When the step finished, as an ISO 8601 string. Use this instead of the clock. */
    readonly at: string;
    readonly retries: number;
  }

  /**
   * Thread events. They match the SDK's `thread.completed` / `thread.cancelled` / `thread.closed`
   * events, with a `$` so they can't be mistaken for step names:
   * - `"$thread.completed"`: the thread was completed.
   * - `"$thread.cancelled"`: the thread was cancelled.
   * - `"$thread.closed"`: the thread was automatically or rule-closed.
   * - `"$thread.*"`: the thread ended in any terminal status.
   *
   * Any name in `on` that starts with `"$"` is read as an event, never as a
   * step name.
   */
  export type ThreadEvent = "$thread.completed" | "$thread.cancelled" | "$thread.closed" | "$thread.*";

  /**
   * Workflow events. A hosted workflow started by `ctx.triggerWorkflow(...)` on
   * this thread finished for good:
   * - `"$workflow.completed"`: every step succeeded.
   * - `"$workflow.failed"`: the run failed after its last automatic retry.
   * - `"$workflow.*"`: either.
   *
   * `ctx.workflow` says which workflow and run; check `ctx.workflow.name` to
   * react to one workflow only.
   */
  export type WorkflowEvent = "$workflow.completed" | "$workflow.failed" | "$workflow.*";

  /** A finished workflow run, available as `ctx.workflow` in `$workflow.*` rules. */
  export interface WorkflowOutcome {
    readonly name: string;
    readonly runId: string;
    readonly version: number;
    readonly status: "completed" | "failed";
    /** The last error, for failed runs. */
    readonly error?: string;
    readonly attempts: number;
    /** The rule and rulebook whose `ctx.triggerWorkflow(...)` started the run. */
    readonly rule?: string;
    readonly rulebook?: string;
    readonly input: Readonly<Record<string, Json>>;
  }

  /** A step name, a thread event, or a workflow event. */
  export type OnTrigger = ThreadEvent | WorkflowEvent | (string & {});

  /** Duration string using ms, s, m, h or d (100ms–7d), e.g. "30s", "15m", "1h30m", "2d". */
  export type Duration = string;

  /**
   * Time-based trigger that evaluates `check` after a delay while the thread is
   * still active:
   * - A duration string (e.g. `"10m"`) measures from when the thread starts.
   * - `{ step, wait, status? }` starts the timer when `step` lands (default status `"success"`, `"*"` for any).
   */
  export type AfterTrigger =
    | Duration
    | {
        /** Start the timer when this step (or any of these steps) lands. Omit to measure from thread start. */
        readonly step?: string | string[];
        /** Step status that starts the timer (defaults to "success"; use "*" for any status). */
        readonly status?: string;
        /** How long to wait before running `check`, e.g. "30s", "15m", "2h", "1d". */
        readonly wait: Duration;
      };

  export interface Thread {
    readonly id: string;
    /** Name of the rulebook (contract) the thread follows. */
    readonly contract: string;
    readonly status: string;
    /** When the thread started, as an ISO 8601 string. */
    readonly startedAt: string;
    /** Linked parent thread ID from `linkedThread:parent`, or null. */
    readonly parentId: string | null;
    readonly refs: Readonly<Record<string, string>>;
    readonly tags: readonly string[];
    /** Steps recorded so far, oldest first. */
    readonly steps: readonly Step[];
    /** The latest step with this name, or null. */
    step(name: string): Step | null;
    /** Every step with this name, oldest first. */
    stepsNamed(name: string): readonly Step[];
    has(name: string): boolean;
    /** True when the latest step with this name succeeded. */
    succeeded(name: string): boolean;
    /**
     * Lazily loads this thread's linked parent thread, or null if none exists.
     * Results are cached for the duration of the evaluation.
     */
    parent(): Thread | null;
    /**
     * Lazily loads direct child threads linked to this thread (oldest first).
     * Pass a rulebook name to load only children following that rulebook.
     */
    children(contract?: string): readonly Thread[];
    /**
     * Lazily loads the latest direct child thread linked to this thread, or null.
     * Pass a rulebook name to match only children following that rulebook.
     */
    child(contract?: string): Thread | null;
  }

  export interface ViolationOptions {
    /** Defaults to the rule's severity. */
    severity?: Severity;
    /** Extra data shown with the violation. Private values are hidden. */
    evidence?: Json;
  }

  export type CloseThreadStatus = "closed" | "completed" | "cancelled";

  export interface CloseThreadOptions {
    /** Terminal status to set on the thread (defaults to `"closed"`). */
    status?: CloseThreadStatus;
  }

  /**
   * Augmented automatically by `.threadify/types/rulebook-workflows.d.ts` when
   * `threadify rule setup`, `threadify workflow init`, or `threadify workflow sync` runs.
   */
  export interface ThreadifyWorkflows {}

  /**
   * Union of hosted `@threadify/workflows` names available in your workspace,
   * with fallback support for any workflow name string.
   */
  export type KnownWorkflowName = keyof ThreadifyWorkflows extends never
    ? string
    : Extract<keyof ThreadifyWorkflows, string> | (string & {});

  export type WorkflowInputFor<W extends string> = W extends keyof ThreadifyWorkflows
    ? ThreadifyWorkflows[W]
    : Record<string, Json>;

  export interface CheckContext {
    readonly thread: Thread;
    /**
     * For `on` rules, the step that just landed. For `before` rules, the step
     * asking to run via `can` (status "pending", context = the data sent with `can`). For step-based `after` rules, the step that started the
     * timer. Null for thread events (`$thread.*`) and thread-start `after` rules.
     */
    readonly step: Step | null;
    /**
     * `"thread_end"` for thread events (check `thread.status` to see how it ended);
     * `"workflow"` for workflow events (check `workflow`).
     */
    readonly trigger: "step" | "before" | "thread_end" | "after" | "workflow";
    /** For `$workflow.*` rules, the finished run. Null otherwise. */
    readonly workflow: WorkflowOutcome | null;
    /** For `after` rules, the ISO 8601 timestamp when the timer expired. Null otherwise. */
    readonly deadlineAt: string | null;
    /**
     * Record a violation. Only the first `violate(...)` call in a single check
     * is recorded; aggregate multiple issues into one message or split them into
     * separate `buildRule(...)` definitions.
     */
    violate(message: string, options?: ViolationOptions): void;
    /** Before rules only: stop the step from running (`can` rejects with THREADIFY_PERMISSION_DENIED). */
    deny(message: string): void;
    /**
     * Close the thread from an `on` (step) or `after` (timer) rule.
     * Defaults to status `"closed"`; can be combined with `violate(...)`.
     * Cannot be called in `before`, `$thread.*` or `$workflow.*` rules.
     */
    closeThread(reason?: string, options?: CloseThreadOptions): void;
    /**
     * Trigger a hosted `@threadify/workflows` workflow asynchronously (non-blocking).
     * Allowed in `on` (step), `after` (timer), `$thread.*` and `$workflow.*` rules on
     * both passing and violating paths; disallowed in `before` rules. The run is
     * recorded with the ruling, retried with backoff when it fails, and resumes
     * after an Engine restart without repeating steps already on the ledger.
     */
    triggerWorkflow<W extends KnownWorkflowName>(workflow: W, input?: WorkflowInputFor<W>): void;
  }

  export interface RuleOptions {
    /** Plain-English summary, shown with the rule. */
    description?: string;
    /**
     * Run when one of these steps lands, on a thread event
     * (`"$thread.completed"`, `"$thread.cancelled"` or `"$thread.*"`), or on a
     * workflow event (`"$workflow.completed"`, `"$workflow.failed"` or `"$workflow.*"`).
     */
    on?: OnTrigger | OnTrigger[];
    /** Run before one of these steps runs, to answer `can`. `step.context` is the data sent with `can`. */
    before?: string | string[];
    /** Run after a period of time from thread start or from a step landing. */
    after?: AfterTrigger;
    /** Defaults to "major". */
    severity?: Severity;
    /**
     * Must be synchronous and use only the thread data it's given: no network,
     * clock, randomness or environment. Time and memory are limited.
     */
    check(ctx: CheckContext): void;
  }

  export interface Rule {
    readonly name: string;
  }

  /**
   * Reference to another rulebook whose rules should also judge this process.
   * Use `"payments"` to follow the latest published `live` version (publish the
   * imported rulebook before live threads depend on it), or `"fraud@3"` /
   * `{ name: "fraud", version: 3 }` to pin a specific version.
   */
  export type RulebookImport =
    | string
    | {
        readonly name: string;
        readonly version?: number;
      };

  export interface RulebookImportRef {
    readonly name: string;
    readonly version?: number;
  }

  export interface RulebookOptions {
    /** Reusable rulebooks to include alongside this rulebook's own rules. */
    imports?: readonly RulebookImport[];
    /**
     * Maximum lifetime for an active thread following this rulebook (100ms–7d, e.g. "30m", "24h", "7d").
     * If the thread is still active when this duration elapses, the Engine records a timeout violation
     * and automatically closes the thread with status `"closed"`.
     */
    maxDuration?: Duration;
  }

  export interface Rulebook {
    readonly name: string;
    readonly rules: readonly Rule[];
    readonly imports: readonly RulebookImportRef[];
    readonly maxDuration?: string;
    readonly maxDurationMs?: number;
  }

  export function buildRule(name: string, options: RuleOptions): Rule;
  export function rulebook(name: string, rules: Rule[], options?: RulebookOptions): Rulebook;
}
