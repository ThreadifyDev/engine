import { createHash } from 'node:crypto';
import { fileURLToPath } from 'node:url';
import { createHostlierCloud } from '@hostlier/cloud-sdk';

// Registry must persist the workspace, license, origin, and hash-chain key
// before invoking this function, so a retry presents the same intent.
// Optional package sizing (`nats`, `postgres`, `resources`, `volumes`) lets the
// caller scale JetStream limits, Postgres pool/database sizing, and container
// compute/storage according to the customer's payment package.
export async function provisionThreadify({
  workspaceId,
  licenseKey,
  hashChainSecret,
  origin,
  stateDirectory,
  credentialFile,
  aiGatewayUrl = process.env.THREADIFY_CLOUD_AI_GATEWAY_URL || 'https://ai.threadify.dev/v1',
  aiGatewayModel = process.env.THREADIFY_CLOUD_AI_GATEWAY_MODEL || 'threadify-agent',
  nats = {},
  postgres = {},
  resources,
  volumes,
}) {
  if (typeof workspaceId !== 'string' || !workspaceId || typeof licenseKey !== 'string' || !licenseKey ||
      typeof hashChainSecret !== 'string' || hashChainSecret.length < 32) {
    throw new Error('Stable workspace ID, license, and hash-chain secret are required');
  }
  const url = new URL(origin);
  if (url.protocol !== 'https:' || url.origin !== origin || url.username || url.password) {
    throw new Error('Threadify requires an exact HTTPS origin');
  }

  const id = createHash('sha256').update(workspaceId).digest('hex').slice(0, 24);
  const name = `threadify-${id}`;
  const databaseName = `threadify_${id}`;
  const licenseSecret = `${name}-license`;
  const hashSecret = `${name}-hash-chain-v1`;
  const hostlier = await createHostlierCloud({
    bundlePath: fileURLToPath(new URL('./.hostlier', import.meta.url)),
    stateDirectory,
    credentialFile,
  });

  const env = {
    THREADIFY_PUBLIC_URL: origin,
    THREADIFY_BROWSER_ORIGIN: origin,
    THREADIFY_WITH_AGENT: 'true',
    THREADIFY_AI_GATEWAY_AUTH: 'threadify_license',
    THREADIFY_AI_GATEWAY_URL: aiGatewayUrl,
    THREADIFY_AI_GATEWAY_MODEL: aiGatewayModel,
  };
  const optionalEnv = [
    ['NATS_MAX_MEMORY_BYTES', nats.maxMemoryBytes],
    ['NATS_MAX_STORE_BYTES', nats.maxStoreBytes],
    ['NATS_ARCHIVAL_MAX_BYTES', nats.archivalMaxBytes],
    ['NATS_NOTIFICATIONS_MAX_BYTES', nats.notificationsMaxBytes],
    ['NATS_DLQ_MAX_BYTES', nats.dlqMaxBytes],
    ['POSTGRES_MAX_CONNECTIONS', postgres.maxConnections],
    ['POSTGRES_MAX_IDLE_CONNECTIONS', postgres.maxIdleConnections],
  ];
  for (const [key, value] of optionalEnv) {
    if (value !== undefined && value !== null && value !== '') {
      env[key] = String(value);
    }
  }

  await hostlier.setInstanceSecret(name, licenseSecret, licenseKey);
  await hostlier.setInstanceSecret(name, hashSecret, hashChainSecret);
  const status = await hostlier.ensure({
    name,
    route: origin,
    databaseName,
    env,
    secrets: {
      THREADIFY_LICENSE_KEY: `secret://${licenseSecret}`,
      HASH_CHAIN_SECRET_V1: `secret://${hashSecret}`,
    },
    ...(resources ? { resources } : {}),
    ...(volumes ? { volumes } : {}),
  });
  return { name, databaseName, status };
}
