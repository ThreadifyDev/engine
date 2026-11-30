import { Container } from "@cloudflare/containers";

export interface Env {
  THREADIFY_ENGINE: DurableObjectNamespace<ThreadifyEngineContainer>;
  POSTGRES_URL?: string;
  THREADIFY_LICENSE_KEY?: string;
  HASH_CHAIN_SECRET_V1?: string;
  THREADIFY_PUBLIC_URL?: string;
  THREADIFY_BROWSER_ORIGIN?: string;
  POSTGRES_MAX_CONNECTIONS?: string;
  POSTGRES_MAX_IDLE_CONNECTIONS?: string;
  THREADIFY_WITH_AGENT?: string;
  THREADIFY_AI_GATEWAY_AUTH?: string;
  THREADIFY_AI_GATEWAY_URL?: string;
  THREADIFY_AI_GATEWAY_MODEL?: string;
  THREADIFY_CLASSIFIER_AUTH?: string;
  THREADIFY_CLASSIFIER_URL?: string;
  THREADIFY_CLASSIFIER_MODEL?: string;
  NATS_MODE?: string;
  NATS_URL?: string;
}

const REQUIRED_SECRETS = [
  "POSTGRES_URL",
  "THREADIFY_LICENSE_KEY",
  "HASH_CHAIN_SECRET_V1",
] as const;

const FORWARDED_ENV_KEYS = [
  "POSTGRES_URL",
  "THREADIFY_LICENSE_KEY",
  "HASH_CHAIN_SECRET_V1",
  "THREADIFY_PUBLIC_URL",
  "THREADIFY_BROWSER_ORIGIN",
  "POSTGRES_MAX_CONNECTIONS",
  "POSTGRES_MAX_IDLE_CONNECTIONS",
  "THREADIFY_WITH_AGENT",
  "THREADIFY_AI_GATEWAY_AUTH",
  "THREADIFY_AI_GATEWAY_URL",
  "THREADIFY_AI_GATEWAY_MODEL",
  "THREADIFY_CLASSIFIER_AUTH",
  "THREADIFY_CLASSIFIER_URL",
  "THREADIFY_CLASSIFIER_MODEL",
  "NATS_MODE",
  "NATS_URL",
] as const;

/** Collects defined Worker secrets and vars to forward into the Threadify Engine container. */
function buildEngineContainerEnv(env: Env): Record<string, string> {
  const vars: Record<string, string> = {
    SERVER_PORT: "8081",
  };
  for (const key of FORWARDED_ENV_KEYS) {
    const value = env[key];
    // Skip unset or blank values so Engine preserves its built-in defaults instead of reading empty strings.
    if (typeof value === "string" && value.trim() !== "") {
      vars[key] = value;
    }
  }
  return vars;
}

/** Returns the names of any required Threadify Engine secrets missing from the Worker environment. */
function missingRequiredSecrets(env: Env): string[] {
  return REQUIRED_SECRETS.filter((key) => {
    const value = env[key];
    // Reject missing or whitespace-only secrets before waking the container.
    return typeof value !== "string" || value.trim() === "";
  });
}

/** Runs a singleton Threadify Engine container behind a Cloudflare Durable Object proxy. */
export class ThreadifyEngineContainer extends Container<Env> {
  defaultPort = 8081;
  sleepAfter = "15m";

  /** Binds Worker secrets and configuration into the container process environment. */
  constructor(ctx: DurableObjectState, env: Env) {
    super(ctx, env);
    this.envVars = buildEngineContainerEnv(env);
  }
}

export default {
  /** Validates required Engine secrets and forwards HTTP/WebSocket traffic to the singleton container. */
  async fetch(request: Request, env: Env): Promise<Response> {
    const missing = missingRequiredSecrets(env);
    // Surface missing secret names clearly without leaking values or starting an unconfigured Engine.
    if (missing.length > 0) {
      return Response.json(
        {
          error: "Threadify Engine is missing required Cloudflare Worker secrets.",
          missing_secrets: missing,
        },
        { status: 503 }
      );
    }

    // Route traffic to one named container instance so embedded NATS remains coherent.
    const id = env.THREADIFY_ENGINE.idFromName("primary");
    const stub = env.THREADIFY_ENGINE.get(id);
    return stub.fetch(request);
  },
};
