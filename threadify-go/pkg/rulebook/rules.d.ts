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
    readonly idempotencyKey?: string;
    readonly name: string;
    /** "success", "failed" (explicit ctx.failed/step.Failed), "error" (thrown exception / returned Go error), or "in_progress". */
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
   * Built-in Threadify enums for rulebook configuration. Always use these
   * constants instead of raw strings so typos are caught at compile/sync time.
   */
  export const threadify: {
    /** Allow any step name on the thread (default when `steps.allow` is omitted). */
    readonly ALL: "$threadify.all";
    /**
     * Auto-derive allowed steps from all `on`, `before`, and `after.step` patterns
     * declared in this rulebook and its `imports` (excluding bare `"*"` catch-all triggers).
     */
    readonly DECLARED: "$threadify.declared";
    /**
     * For `steps.onUnknown`: reject unlisted steps (`can()` returns deny and direct
     * step recording is rejected, recording a coalesced denial on the thread).
     */
    readonly DENY: "$threadify.deny";
    /**
     * For `steps.onUnknown`: drop unlisted steps at ingest and increment the thread's
     * capped `omittedSteps` counter map instead of creating step rows.
     */
    readonly IGNORE: "$threadify.ignore";
    /**
     * For `ctx.next(...)`: advisory guidance — surfaces the expected next step(s)
     * on `thread.nextSteps`, `can()` replies, and GraphQL without blocking other steps.
     */
    readonly GUIDED: "$threadify.guided";
    /**
     * For `ctx.next(...)`: enforced — the very next step in the thread MUST match
     * one of the declared next step patterns (other `can()` calls are denied and
     * other step recordings are rejected until satisfied).
     */
    readonly STRICT: "$threadify.strict";
  };

  export type StepAllowMode = typeof threadify.ALL | typeof threadify.DECLARED;
  export type UnknownStepPolicy = typeof threadify.DENY | typeof threadify.IGNORE;
  export type NextStepMode = typeof threadify.GUIDED | typeof threadify.STRICT;

  export interface NextStepOptions {
    /** Human/agent-readable explanation of why this step should happen next. */
    readonly reason?: string;
    /**
     * - `threadify.GUIDED` (default): advisory guidance without blocking other steps.
     * - `threadify.STRICT`: the very next step in the thread must match one of the
     *   declared step patterns until satisfied.
     */
    readonly mode?: NextStepMode;
  }

  /** An expected next step currently pending on a thread (set via `ctx.next(...)`). */
  export interface ExpectedNextStep {
    readonly steps: readonly string[];
    readonly mode: NextStepMode;
    readonly reason?: string;
    readonly rule?: string;
    readonly rulebook?: string;
    readonly setAt?: string;
  }

  /**
   * Controls which step names may enter a thread following this rulebook.
   * Exact step names and glob patterns (`*` matches any characters, `?` matches
   * one character, e.g. `"mcp:stripe:*"`) are supported.
   */
  export interface StepScopeOptions {
    /**
     * Which steps belong to this thread's rulebook:
     * - `threadify.ALL`: allow all steps (default when omitted).
     * - `threadify.DECLARED`: auto-derive from all `on`, `before`, and `after.step`
     *   patterns declared in this rulebook and its `imports`.
     * - `readonly string[]`: explicit list of exact step names and/or glob patterns.
     */
    readonly allow?: StepAllowMode | readonly string[];
    /**
     * Explicit step names or glob patterns to always ignore (evaluated first).
     * Ignored steps are dropped at ingest and counted in the thread's capped
     * `omittedSteps` counter map instead of creating step rows.
     */
    readonly ignore?: readonly string[];
    /**
     * What happens when a step does not match `allow` (and is not in `ignore`):
     * - `threadify.DENY` (default when `allow` is restricted): `can()` denies
     *   the step and direct recording is rejected; both record a coalesced denial.
     * - `threadify.IGNORE`: step recording is dropped at ingest and counted in
     *   `omittedSteps`.
     */
    readonly onUnknown?: UnknownStepPolicy;
  }

  export interface StepScope {
    readonly allowMode: StepAllowMode | "$threadify.list";
    readonly allow?: readonly string[];
    readonly ignore?: readonly string[];
    readonly onUnknown: UnknownStepPolicy;
  }

  /** A coalesced record of denied `can` (or disallowed step) attempts on a thread. */
  export interface StepDenial {
    readonly step: string;
    readonly rule: string;
    readonly message: string;
    readonly actor: string;
    readonly count: number;
    readonly firstAt: string;
    readonly lastAt: string;
  }

  /**
   * Thread events. They match thread lifecycle transitions, with a `$` so they
   * can't be mistaken for step names:
   * - `"$thread.started"`: the thread was just created (ideal for setting initial `next(...)` steps).
   * - `"$thread.completed"`: the thread was completed.
   * - `"$thread.cancelled"`: the thread was cancelled.
   * - `"$thread.closed"`: the thread was automatically or rule-closed.
   * - `"$thread.*"`: the thread ended in any terminal status (does not fire on start).
   *
   * Any name in `on` that starts with `"$"` is read as an event, never as a
   * step name.
   */
  export type ThreadEvent =
    | "$thread.started"
    | "$thread.completed"
    | "$thread.cancelled"
    | "$thread.closed"
    | "$thread.*";

  /**
   * Job events. A run started by `ctx.triggerStep(...)` on
   * this thread finished for good:
   * - `"$job.completed"`: every step succeeded.
   * - `"$job.failed"`: the run failed after its last automatic retry.
   * - `"$job.*"`: either.
   *
   * `ctx.job` says which job and run; check `ctx.job.name` to
   * react to one job only.
   */
  export type JobEvent = "$job.completed" | "$job.failed" | "$job.*";

  /** A finished job run, available as `ctx.job` in `$job.*` rules. */
  export interface JobOutcome {
    readonly name: string;
    readonly runId: string;
    readonly kind?: "hosted" | "app";
    readonly version: number;
    readonly workerVersion?: string;
    readonly status: "completed" | "failed";
    /** The last error, for failed runs. */
    readonly error?: string;
    /** The JSON value returned by the job's `run(ctx)` function, if any. */
    readonly output?: Json;
    readonly attempts: number;
    /** The rule and rulebook whose `ctx.triggerStep(...)` started the run. */
    readonly rule?: string;
    readonly rulebook?: string;
    readonly input: Readonly<Record<string, Json>>;
  }

  /** A step name, a thread event, or a job event. */
  export type OnTrigger = ThreadEvent | JobEvent | (string & {});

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
        /**
         * Step status that starts the timer (defaults to "success"; use "*" for any status).
         * Note: "failed" matches explicit ctx.failed()/step.Failed() rejections only; returned Go errors
         * and thrown exceptions record "error". Use "*" and inspect step.status in check() to catch both.
         */
        readonly status?: string;
        /** How long to wait before running `check`, e.g. "30s", "15m", "2h", "1d". */
        readonly wait: Duration;
      };

  export interface Thread {
    readonly id: string;
    /** Name of the rulebook the thread follows. */
    readonly rulebook: string;
    readonly status: string;
    /** When the thread started, as an ISO 8601 string. */
    readonly startedAt: string;
    /** Linked parent thread ID from `linkedThread:parent`, or null. */
    readonly parentId: string | null;
    readonly refs: Readonly<Record<string, string>>;
    readonly tags: readonly string[];
    /** Steps recorded so far, oldest first. */
    readonly steps: readonly Step[];
    /** Coalesced denied `can` / disallowed step attempts on this thread, oldest first. */
    readonly denials: readonly StepDenial[];
    /** Capped counter map of steps dropped by `steps.ignore` / `onUnknown: threadify.IGNORE` (max 32 keys + `"_other"`). */
    readonly omittedSteps: Readonly<Record<string, number>>;
    /** Expected next step(s) currently pending on this thread (set via `ctx.next(...)`). */
    readonly nextSteps: readonly ExpectedNextStep[];
    /** The latest step with this name, or null. */
    step(name: string): Step | null;
    /** Every step with this name, oldest first. */
    stepsNamed(name: string): readonly Step[];
    /** Every step whose name matches a glob pattern (`*` and `?`), oldest first. */
    stepsMatching(pattern: string): readonly Step[];
    /** Total denied attempts (summing coalesced counts), optionally filtered by step name or glob pattern. */
    denialCount(stepPattern?: string): number;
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
    children(rulebook?: string): readonly Thread[];
    /**
     * Lazily loads the latest direct child thread linked to this thread, or null.
     * Pass a rulebook name to match only children following that rulebook.
     */
    child(rulebook?: string): Thread | null;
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
   * Augmented automatically by `.threadify/types/rulebook-jobs.d.ts` when
   * `threadify rule setup`, `threadify job init`, or `threadify job sync` runs.
   */
  export interface ThreadifyJobs {}

  /**
   * Suggest known names while allowing service registrations that are
   * unavailable when the CLI generates local types.
   */
  export type KnownJobName = keyof ThreadifyJobs extends never
    ? string
    : Extract<keyof ThreadifyJobs, string> | (string & {});

  export type JobInputFor<W extends string> = W extends keyof ThreadifyJobs
    ? ThreadifyJobs[W]
    : Record<string, Json>;

  /** Rolling duration literal supported by profile decision reads (hours or days, e.g. `"24h"`, `"45d"`). */
  export type ProfileWindow = `${number}h` | `${number}d`;

  /** Scalar metric reader available on `ctx.profiles.<slug>.<metric>` in `before` rules. */
  export interface ProfileMetricReader {
    /** Evaluate this metric over a rolling window ending at decision time (e.g. `"24h"`, `"45d"`). */
    within(window: ProfileWindow): number;
    /** Evaluate this metric over all retained history up to decision time. */
    allTime(): number;
  }

  /**
   * Augmented automatically by `.threadify/types/rulebook-profiles.d.ts` when
   * `threadify rule setup`, `threadify profile setup`, `threadify profile sync`,
   * or `threadify profile publish` runs.
   */
  export interface ThreadifyProfiles {}

  export type KnownProfiles = keyof ThreadifyProfiles extends never
    ? Readonly<Record<string, Readonly<Record<string, ProfileMetricReader>>>>
    : {
        readonly [P in keyof ThreadifyProfiles]: {
          readonly [M in keyof ThreadifyProfiles[P]]: ProfileMetricReader;
        };
      };

  export interface CheckContext {
    /** Track the dependencies actually evaluated in a step check. Use the
     * returned boolean with deny() or violate() to enforce a decision. */
    readonly require: {
      /** True for any recorded status, like thread.has(name). */
      has(name: string): boolean;
      /** True when the latest report succeeded, like thread.succeeded(name). */
      succeeded(name: string): boolean;
    };
    readonly thread: Thread;
    /**
     * Read-only snapshot of published `@threadify/profiles` scalar metrics for
     * entities referenced by this thread (`before` rules only).
     * Example: `profiles.customers.refund_count.within("45d")`.
     */
    readonly profiles: KnownProfiles;
    /**
     * For `on` rules, the step that just landed. For `before` rules, the step
     * asking to run via `can` (status "pending", context = the data sent with `can`). For step-based `after` rules, the step that started the
     * timer. Null for thread events (`$thread.*`) and thread-start `after` rules.
     */
    readonly step: Step | null;
    /**
     * `"thread_start"` for `"$thread.started"`;
     * `"thread_end"` for terminal thread events (check `thread.status` to see how it ended);
     * `"job"` for job events (check `job`).
     */
    readonly trigger: "step" | "before" | "thread_start" | "thread_end" | "after" | "job";
    /** For `$job.*` rules, the finished run. Null otherwise. */
    readonly job: JobOutcome | null;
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
     * Declare what the next step in the thread should be (exact name, glob pattern,
     * or array of alternatives).
     * - `mode: threadify.GUIDED` (default): advisory guidance surfaced on `thread.nextSteps`,
     *   `can()` replies, and GraphQL without blocking other steps.
     * - `mode: threadify.STRICT`: enforces that the very next step in the thread must match
     *   one of `steps` (denies other `can()` calls and rejects other step recordings until satisfied).
     *
     * Allowed in `on` (step, `$thread.started`, `$job.*`), `after`, and `before` rules;
     * disallowed in terminal `$thread.completed`/`$thread.cancelled`/`$thread.closed`/`$thread.*` rules.
     */
    next(steps: string | readonly string[], options?: NextStepOptions): void;
    /**
     * Close the thread from an `on` (step) or `after` (timer) rule.
     * Defaults to status `"closed"`; can be combined with `violate(...)`.
     * Cannot be called in `before`, `$thread.*` or `$job.*` rules.
     */
    closeThread(reason?: string, options?: CloseThreadOptions): void;
    /**
     * Queue a registered trigger-only step or a hosted `@threadify/jobs` job.
     * Allowed in `on` (step), `after` (timer), `$thread.*` and `$job.*` rules on
     * both passing and violating paths; disallowed in `before` rules. The run is
     * recorded with the ruling, retried with backoff when it fails, and resumes
     * after an Engine restart without repeating steps already on the ledger.
     */
    triggerStep<W extends KnownJobName>(name: W, input?: JobInputFor<W>): void;
  }

  export interface RuleOptions {
    /** Plain-English summary, shown with the rule. */
    description?: string;
    /**
     * Run when one of these steps lands (supports exact names and `*`/`?` glob
     * patterns such as `"mcp:stripe:*"`), on a thread event
     * (`"$thread.completed"`, `"$thread.cancelled"` or `"$thread.*"`), or on a
     * job event (`"$job.completed"`, `"$job.failed"` or `"$job.*"`).
     */
    on?: OnTrigger | OnTrigger[];
    /**
     * Run before one of these steps runs, to answer `can`. Supports exact names
     * and `*`/`?` glob patterns (e.g. `"*"`, `"mcp:stripe:*"`). `step.context` is
     * the data sent with `can`.
     */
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
    /**
     * Restrict which steps may enter the thread (and/or ignore noisy steps so they
     * don't bloat the ledger). Use `threadify.ALL`, `threadify.DECLARED`,
     * `threadify.DENY`, and `threadify.IGNORE`.
     */
    steps?: StepScopeOptions;
  }

  export interface Rulebook {
    readonly name: string;
    readonly rules: readonly Rule[];
    readonly imports: readonly RulebookImportRef[];
    readonly maxDuration?: string;
    readonly maxDurationMs?: number;
    readonly steps?: StepScope;
  }

  export function buildRule(name: string, options: RuleOptions): Rule;
  export function rulebook(name: string, rules: Rule[], options?: RulebookOptions): Rulebook;
}
