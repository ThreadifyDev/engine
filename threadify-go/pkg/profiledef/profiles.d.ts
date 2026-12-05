// Types for "@threadify/profiles", the Threadify Entity Profiles SDK.
//
// The SDK isn't published to npm. It ships inside the Threadify engine, which
// compiles profile definitions in a sandbox; the CLI downloads this file so
// editors can autocomplete `.profile.ts` files. The implementation is sdk.js
// in the same engine package.
declare module "@threadify/profiles" {
  /** Scalar literal allowed in predicates, expressions, and template parameters. */
  export type Scalar = string | number | boolean;

  /** Time truncation granularity for `col.<timestamp>.bucket(...)`. */
  export type BucketGranularity = "hour" | "day" | "week" | "month";

  /** Sort direction for `.orderBy(field, dir?)`. */
  export type SortDirection = "asc" | "desc";

  /** Supported time windows for an Overview view. */
  export type OverviewRange = "7d" | "30d" | "90d";

  /** Supported visual presentations for a custom metric block in Overview. */
  export type MetricDisplay = "card" | "table" | "line" | "bar";

  /** Built-in Overview data sources provided by the Threadify Engine. */
  export type BuiltInOverviewSource =
    | "totalDeliveries"
    | "completedSuccessfully"
    | "validationViolations"
    | "averageDeliveryTimeMs"
    | "deliveryHealthScore"
    | "details"
    | "computedMetrics"
    | "deliveryHealth"
    | "deliveryTrendChart"
    | "deliveryHealthChart";

  /** Boolean predicate node used in `.where(...)`, `.having(...)`, and `agg.rate(...)`. */
  export interface Predicate {
    readonly __threadifyPredicate: true;
  }

  /** Typed expression node usable in `.select(...)`, predicates, aggregations, and arithmetic. */
  export interface Expr {
    readonly __threadifyExpr: true;
    eq(value: Scalar): Predicate;
    neq(value: Scalar): Predicate;
    in(values: readonly Scalar[]): Predicate;
    gt(value: Scalar): Predicate;
    gte(value: Scalar): Predicate;
    lt(value: Scalar): Predicate;
    lte(value: Scalar): Predicate;
    isNull(): Predicate;
    isNotNull(): Predicate;
    contains(substring: string): Predicate;
    /** Truncate a timestamp expression to an hour, day, week, or month bucket. */
    bucket(granularity: BucketGranularity): Expr;
  }

  /** Numeric expression or literal accepted by arithmetic helpers. */
  export type NumericOperand = Expr | number;

  /** Thread columns accessible via `col.thread.*` from step, violation, or substep queries. */
  export interface ThreadColumns {
    readonly id: Expr;
    readonly contract: Expr;
    readonly contractVersion: Expr;
    readonly status: Expr;
    readonly owner: Expr;
    readonly createdAt: Expr;
    readonly completedAt: Expr;
    readonly durationMs: Expr;
  }

  /** Step columns accessible via `col.step.*` from substep queries. */
  export interface StepColumns {
    readonly id: Expr;
    readonly threadId: Expr;
    readonly stepName: Expr;
    readonly status: Expr;
    readonly retries: Expr;
    readonly actor: Expr;
    readonly service: Expr;
    readonly startedAt: Expr;
    readonly finishedAt: Expr;
    readonly durationMs: Expr;
    readonly firstSeenAt: Expr;
    readonly lastUpdatedAt: Expr;
  }

  /** Column and JSONB path helpers for building metric queries. */
  export interface ColumnHelpers {
    readonly id: Expr;
    readonly contract: Expr;
    readonly contractVersion: Expr;
    readonly status: Expr;
    readonly owner: Expr;
    readonly createdAt: Expr;
    readonly completedAt: Expr;
    readonly durationMs: Expr;
    readonly threadId: Expr;
    readonly stepId: Expr;
    readonly stepName: Expr;
    readonly retries: Expr;
    readonly actor: Expr;
    readonly service: Expr;
    readonly startedAt: Expr;
    readonly finishedAt: Expr;
    readonly firstSeenAt: Expr;
    readonly lastUpdatedAt: Expr;
    readonly severity: Expr;
    readonly violationType: Expr;
    readonly rule: Expr;
    readonly rulebook: Expr;
    readonly timestamp: Expr;
    readonly name: Expr;
    readonly recordedAt: Expr;

    /** Joined parent thread columns (usable in `steps`, `violations`, and `substeps` queries). */
    readonly thread: ThreadColumns;
    /** Joined parent step columns (usable in `substeps` queries). */
    readonly step: StepColumns;

    /** Read a text value from `step.context` (dot-separated path or key segments). */
    context(path: string | readonly string[]): Expr;
    /** Read and safely cast a numeric value from `step.context`. */
    contextNumber(path: string | readonly string[]): Expr;
    /** Read and safely cast a boolean value from `step.context`. */
    contextBool(path: string | readonly string[]): Expr;

    /** Read a text value from `substep.payload` (dot-separated path or key segments). */
    payload(path: string | readonly string[]): Expr;
    /** Read and safely cast a numeric value from `substep.payload`. */
    payloadNumber(path: string | readonly string[]): Expr;
    /** Read and safely cast a boolean value from `substep.payload`. */
    payloadBool(path: string | readonly string[]): Expr;

    /** Reference a column or select alias by name. */
    field(name: string): Expr;
  }

  /** Aggregation functions for `.select(...)` and `.having(...)`. */
  export interface AggregationHelpers {
    count(expr?: Expr): Expr;
    countDistinct(expr: Expr): Expr;
    sum(expr: Expr): Expr;
    avg(expr: Expr): Expr;
    min(expr: Expr): Expr;
    max(expr: Expr): Expr;
    /** Ratio (0..1) of rows matching `predicate` over all rows in the group. */
    rate(predicate: Predicate): Expr;
    /** Continuous percentile with `p` strictly between 0 and 1 (e.g. `0.95` for p95). */
    percentile(p: number, expr: Expr): Expr;
  }

  /** Arithmetic and literal helpers for expressions. */
  export interface ExpressionHelpers {
    lit(value: Scalar): Expr;
    add(a: NumericOperand, b: NumericOperand): Expr;
    sub(a: NumericOperand, b: NumericOperand): Expr;
    mul(a: NumericOperand, b: NumericOperand): Expr;
    div(a: NumericOperand, b: NumericOperand): Expr;
    round(a: NumericOperand, precision?: number): Expr;
  }

  /** Immutable fluent metric query builder. */
  export interface QueryBuilder {
    readonly __threadifyQuery: true;
    where(predicate: Predicate): QueryBuilder;
    select(fields: Readonly<Record<string, Expr>>): QueryBuilder;
    groupBy(...fields: string[]): QueryBuilder;
    having(predicate: Predicate): QueryBuilder;
    orderBy(field: string, dir?: SortDirection): QueryBuilder;
    limit(n: number): QueryBuilder;
  }

  /** Entry points for starting a metric query over entity-scoped data. */
  export interface QueryRoot {
    threads(): QueryBuilder;
    steps(stepName?: string): QueryBuilder;
    violations(): QueryBuilder;
    substeps(substepName?: string, stepName?: string): QueryBuilder;
  }

  /** Custom metric defined by a typed Query AST. */
  export interface QueryMetricInput {
    readonly label: string;
    readonly description?: string;
    readonly unit?: string;
    readonly query: QueryBuilder;
    readonly templateId?: never;
    readonly parameters?: never;
  }

  /** Custom metric referencing a saved engine metric template. */
  export interface TemplateMetricInput {
    readonly label: string;
    readonly description?: string;
    readonly unit?: string;
    readonly templateId: string;
    readonly parameters?: Readonly<Record<string, Scalar | readonly Scalar[]>>;
    readonly query?: never;
  }

  export type MetricInput = QueryMetricInput | TemplateMetricInput;

  /** Built-in Overview block backed by a standard engine source. */
  export interface BuiltInOverviewBlock {
    readonly source: BuiltInOverviewSource;
    readonly title?: string;
    readonly id?: string;
  }

  /** Overview block displaying one of the profile's declared custom metrics. */
  export interface MetricOverviewBlock<K extends string = string> {
    readonly metric: K;
    readonly display: MetricDisplay;
    readonly title?: string;
    readonly id?: string;
  }

  export type OverviewBlock<K extends string = string> =
    | BuiltInOverviewBlock
    | MetricOverviewBlock<K>;

  export interface BuiltInOverviewOptions {
    readonly title: string;
    readonly description?: string;
    readonly range: OverviewRange;
    readonly columns?: 1 | 2;
    readonly blocks: readonly BuiltInOverviewBlock[];
  }

  export interface OverviewOptions<K extends string = string> {
    readonly title: string;
    readonly description?: string;
    readonly range: OverviewRange;
    readonly columns?: 1 | 2;
    readonly blocks: readonly OverviewBlock<K>[];
  }

  /** Validated Overview layout produced by `view(...)`. */
  export interface OverviewView<K extends string = string> {
    readonly __threadifyView: true;
    readonly title: string;
    readonly description?: string;
    readonly range: OverviewRange;
    readonly columns?: 1 | 2;
    readonly blocks: readonly OverviewBlock<K>[];
  }

  export interface ProfileOptions<
    M extends Record<string, MetricInput> = Record<string, MetricInput>
  > {
    /** Human-readable profile type name (1–255 characters). */
    readonly name: string;
    /** Optional summary (at most 500 characters). */
    readonly description?: string;
    /** 1–5 unique thread reference keys that identify entities of this profile type. */
    readonly refs: readonly string[];
    /** Custom metrics keyed by a stable identifier. */
    readonly metrics?: M;
    /** Optional Overview layout; metric blocks are type-checked against `metrics` keys. */
    readonly overview?: OverviewView<Extract<keyof M, string>>;
  }

  export interface ProfileOptionsWithoutMetrics {
    /** Human-readable profile type name (1–255 characters). */
    readonly name: string;
    /** Optional summary (at most 500 characters). */
    readonly description?: string;
    /** 1–5 unique thread reference keys that identify entities of this profile type. */
    readonly refs: readonly string[];
    readonly metrics?: undefined;
    /** Optional Overview layout using built-in data sources. */
    readonly overview?: OverviewView<never>;
  }

  export interface ProfileOptionsWithMetrics<M extends Record<string, MetricInput>> {
    /** Human-readable profile type name (1–255 characters). */
    readonly name: string;
    /** Optional summary (at most 500 characters). */
    readonly description?: string;
    /** 1–5 unique thread reference keys that identify entities of this profile type. */
    readonly refs: readonly string[];
    /** Custom metrics keyed by a stable identifier. */
    readonly metrics: M;
    /** Optional Overview layout; metric blocks are type-checked against `metrics` keys. */
    readonly overview?: OverviewView<Extract<keyof M, string>>;
  }

  /** Compiled profile definition returned by `profile(...)` and exported as default. */
  export interface ProfileDefinition {
    readonly __threadifyProfile: true;
    readonly slug: string;
    readonly name: string;
  }

  export const col: ColumnHelpers;
  export const agg: AggregationHelpers;
  export const expr: ExpressionHelpers;
  export const query: QueryRoot;

  export function and(...predicates: Predicate[]): Predicate;
  export function or(...predicates: Predicate[]): Predicate;
  export function not(predicate: Predicate): Predicate;
  export function hasTag(tag: string): Predicate;
  export function hasStep(step: string, status?: string): Predicate;
  export function hasViolation(severity?: string): Predicate;

  export function view(options: BuiltInOverviewOptions): OverviewView<never>;
  export function view<const K extends string>(
    options: OverviewOptions<K>
  ): OverviewView<K>;

  export function profile(
    slug: string,
    options: ProfileOptionsWithoutMetrics
  ): ProfileDefinition;
  export function profile<M extends Record<string, MetricInput>>(
    slug: string,
    options: ProfileOptionsWithMetrics<M>
  ): ProfileDefinition;
}
