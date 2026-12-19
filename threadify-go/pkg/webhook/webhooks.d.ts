// TypeScript definitions for @threadify/webhooks.
//
// Author inbound provider webhook handlers in TypeScript under `threadify/webhooks/*.webhook.ts`.
// The Engine filters events from connected providers (such as Fused or Nango) server-side to the exact `on` list —
// each delivered event either records a step or is skipped with a reason. Returning nothing is an error, so events are never lost silently.

declare module "@threadify/webhooks" {
  /**
   * Augmented automatically by `.threadify/types/webhook-events.d.ts` from your
   * connected webhook providers (e.g. Fused, Nango) when `threadify webhook init` runs.
   */
  export interface WebhookEvents {}

  /**
   * Union of `<service>.<event>` webhook identifiers enabled across your connected providers,
   * with fallback support for any `<service>.<event>` literal.
   */
  export type KnownWebhookEvent = keyof WebhookEvents extends never
    ? `${string}.${string}`
    : Extract<keyof WebhookEvents, string> | (`${string}.${string}` & {});

  export type WebhookPayloadFor<E extends string> = E extends keyof WebhookEvents
    ? WebhookEvents[E]
    : Record<string, any>;

  export type WebhookStepStatus = "success" | "failed" | "error" | "in_progress";

  /**
   * Identifies which Threadify thread this webhook event contributes its step onto.
   *
   * - `{ ref: "order_id", value: "ord_123" }` joins the active thread where ref `order_id == "ord_123"`,
   *   or starts a new thread (general thread by default, or governed by `rulebook` if specified).
   * - `{ key: "ord_123" }` matches/starts by `threadify.thread_key`.
   * - Omit `thread` (or omit `ref`/`key`) to start a new thread per event delivery.
   */
  export type WebhookThreadMatch =
    | {
        /** Business ref key recorded on threads (e.g. `"order_id"`, `"customer_id"`). */
        ref: string;
        /** Extracted identifier value from the webhook payload. */
        value: string;
        /** Optional rulebook name used only when no matching active thread exists yet and a new thread is started. */
        rulebook?: string;
        /** Optional display label used only when a new thread is started. */
        label?: string;
      }
    | {
        /** Thread key (`threadify.thread_key`) used by SDK `thread(key)` or OTel spans. */
        key: string;
        /**
         * Rulebook used only when this event starts the thread. If your code opens the same key with a rulebook,
         * name the same one here: an event can arrive first, and a thread's rulebook can't be changed later.
         */
        rulebook?: string;
        /** Optional display label used only when a new thread is started. */
        label?: string;
      }
    | {
        /** Start a new thread per event (optionally governed by `rulebook`). */
        rulebook?: string;
        /** Optional display label for the newly started thread. */
        label?: string;
      };

  /** Inbound webhook envelope passed to `handle(event)`. */
  export interface WebhookEvent<E extends string = string> {
    /** Unique delivery ID for idempotency. */
    readonly id: string;
    /** Full `<service>.<event>` path (for example `"stripe.charge.disputed"`). */
    readonly name: E;
    /** Provider service slug (for example `"stripe"`). */
    readonly service: string;
    /** Provider event name without the service prefix (for example `"charge.disputed"`). */
    readonly event: E extends `${string}.${infer Rest}` ? Rest : string;
    /** Unwrapped JSON event body sent by the provider. */
    readonly body: WebhookPayloadFor<E>;
    /** Normalized HTTP headers captured at ingress, when present. */
    readonly headers: Readonly<Record<string, string>>;
    /** Full raw delivery envelope as received from the connected provider. */
    readonly raw: Readonly<Record<string, any>>;
  }

  /** Records a step on a thread. */
  export interface WebhookStepResult {
    skip?: never;
    /** Step name recorded on the thread ledger (e.g. `"charge_disputed"`). */
    step: string;
    /** Recorded step status (defaults to `"success"`). */
    status?: WebhookStepStatus;
    /** How this event connects to an existing or new thread. */
    thread?: WebhookThreadMatch;
    /** Explicit shaped key-value context stored on the thread step (prevents raw payload / PII bloat). */
    context?: Record<string, unknown>;
    /** Optional business refs attached to the thread (e.g. `{ stripe_charge_id: "ch_123" }`). */
    refs?: Record<string, string>;
  }

  /**
   * Ignores the event on purpose: no thread is started and no step is recorded.
   * The reason is logged with the delivery, which counts as handled and is not retried.
   */
  export interface WebhookSkipResult {
    /** Why this event isn't relevant, e.g. `"not an admin user"`. Keep personal data out of it. */
    skip: string;
    step?: never;
  }

  export type WebhookResult = WebhookStepResult | WebhookSkipResult;

  type EventUnion<On> = On extends readonly (infer Item)[]
    ? Extract<Item, string>
    : Extract<On, string>;

  type DistributedWebhookEvent<E extends string> = E extends string ? WebhookEvent<E> : never;

  export interface WebhookOptions<
    On extends readonly [KnownWebhookEvent, ...KnownWebhookEvent[]] | KnownWebhookEvent,
  > {
    /** Optional human-readable summary shown in the Threadify dashboard. */
    description?: string;
    /**
     * Exact `<service>.<event>` webhook path (or non-empty array of paths) routed to `handle`.
     * Connected providers filter server-side to these exact events; wildcards (`*`) are not allowed.
     */
    on: On;
    /** Turns each delivered event into a step, or skips it with a reason. */
    handle(event: DistributedWebhookEvent<EventUnion<On>>): WebhookResult;
  }

  export interface WebhookDefinition {
    readonly name: string;
    readonly description: string;
    readonly events: readonly string[];
  }

  /**
   * Declares a hosted Threadify webhook handler routing one or more `<service>.<event>`
   * provider webhook paths through a single action function onto Threadify threads.
   */
  export function webhook<
    const On extends readonly [KnownWebhookEvent, ...KnownWebhookEvent[]] | KnownWebhookEvent,
  >(name: string, options: WebhookOptions<On>): WebhookDefinition;
}
