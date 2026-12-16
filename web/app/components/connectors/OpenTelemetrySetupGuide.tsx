import { getConfig } from '~/config.client';
import CopyableCommand from '~/components/CopyableCommand';
import { GuideStepsPanel } from '~/components/GettingStartedGuide';

/**
 * Lightweight install & quick-start card for the standalone threadify-otel bridge binary.
 * Spans are filtered and mapped locally in the customer's infrastructure so unticked
 * traffic and sensitive attributes never leave their network.
 */
export default function OpenTelemetrySetupGuide() {
  const engineUrl = getConfig().engineUrl;

  const sampleToml = `engine_url = "${engineUrl}"
include = ["threadify/otel/*.toml"]
strip_attributes = [
  "http.request.header.authorization",
  "db.statement",
]

[listen]
grpc = ":4317"
http = ":4318"
admin = "127.0.0.1:4319"

[[rows]]
service = "payments"
operation = "POST /refunds"
ticked = true
step_name = "issue_refund"
thread_key_attribute = "order.id"`;

  const collectorEnv = `export OTEL_EXPORTER_OTLP_TRACES_ENDPOINT="http://127.0.0.1:4318/v1/traces"
export OTEL_EXPORTER_OTLP_TRACES_PROTOCOL="http/protobuf"`;

  const steps = [
    {
      title: 'Install the threadify-otel binary',
      content: (
        <>
          <p className="mt-1.5 text-xs leading-5 text-stone-600">
            Install via the Threadify CLI, or download a prebuilt binary directly from{' '}
            <a
              href="https://github.com/ThreadifyDev/cli/releases/latest"
              target="_blank"
              rel="noreferrer"
              className="font-semibold text-ink underline underline-offset-2"
            >
              GitHub Releases
            </a>
            .
          </p>
          <CopyableCommand command="threadify otel install" compact />
        </>
      ),
    },
    {
      title: 'Create your local bridge config',
      content: (
        <>
          <p className="mt-1.5 text-xs leading-5 text-stone-600">
            Nothing is forwarded until you tick an operation in TOML (<code>threadify-otel.toml</code> or per-service{' '}
            <code>threadify/otel/*.toml</code>) or mark a span with <code>threadify.step_name</code> /{' '}
            <code>threadify.thread_key</code>.
          </p>
          <CopyableCommand command="threadify-otel init" compact />
          <CopyableCommand command={sampleToml} compact />
        </>
      ),
    },
    {
      title: 'Start the bridge next to your services or Collector',
      content: (
        <>
          <p className="mt-1.5 text-xs leading-5 text-stone-600">
            Uses your saved <code>threadify login</code> credentials or <code>THREADIFY_API_KEY</code>.
          </p>
          <CopyableCommand command={`THREADIFY_API_URL=${engineUrl} threadify-otel start --config threadify-otel.toml`} compact />
        </>
      ),
    },
    {
      title: 'Point your OTLP exporter at the bridge and inspect operations',
      content: (
        <>
          <CopyableCommand command={collectorEnv} compact />
          <p className="mt-1.5 text-xs leading-5 text-stone-600">
            See every observed <code>(service, operation)</code> and attribute key without leaving your network, then
            add the ones you want to <code>threadify-otel.toml</code> or <code>threadify/otel/&lt;service&gt;.toml</code>{' '}
            (send <code>SIGHUP</code> to hot-reload):
          </p>
          <CopyableCommand command="threadify-otel operations" compact />
        </>
      ),
    },
  ];

  return (
    <GuideStepsPanel
      ariaLabel="OpenTelemetry bridge add-on"
      title="OpenTelemetry Bridge (threadify-otel)"
      intro="Run the standalone threadify-otel binary in your own infrastructure to filter noisy spans locally, strip sensitive attributes, and forward only the business steps you want to this Engine."
      steps={steps}
      footerLink={{ href: 'https://docs.threadify.dev/opentelemetry', label: 'OpenTelemetry bridge docs' }}
    />
  );
}
