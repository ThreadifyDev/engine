import { createHash } from 'node:crypto';
import { fileURLToPath } from 'node:url';
import { createHostlierCloud } from '@hostlier/cloud-sdk';

const MiB = 1024 * 1024;

// Hosted cloud package defaults. Enterprise customers typically self-host.
export const CLOUD_TIERS = Object.freeze({
  starter: Object.freeze({
    nats: Object.freeze({
      maxMemoryBytes: 16 * MiB,
      maxStoreBytes: 125 * MiB,
      // Seven archival streams share the store with notifications, DLQ, and outbox traffic.
      archivalMaxBytes: 8 * MiB,
      notificationsMaxBytes: 32 * MiB,
      dlqMaxBytes: 16 * MiB,
    }),
    postgres: Object.freeze({
      storageSize: '256Mi',
      storageBytes: 256 * MiB,
      maxConnections: 10,
      maxIdleConnections: 2,
    }),
    resources: Object.freeze({ cpu: '1', memory: '1024Mi' }),
    volumes: Object.freeze({ data: Object.freeze({ mount: '/data', size: '1Gi' }) }),
  }),
  scale: Object.freeze({
    nats: Object.freeze({
      maxMemoryBytes: 64 * MiB,
      maxStoreBytes: 512 * MiB,
      // 7*32 + 128 + 64 reserves 416 MiB, leaving 96 MiB for outbox traffic.
      archivalMaxBytes: 32 * MiB,
      notificationsMaxBytes: 128 * MiB,
      dlqMaxBytes: 64 * MiB,
    }),
    postgres: Object.freeze({
      storageSize: '5Gi',
      storageBytes: 5 * 1024 * MiB,
      maxConnections: 25,
      maxIdleConnections: 5,
    }),
    resources: Object.freeze({ cpu: '2', memory: '2048Mi' }),
    volumes: Object.freeze({ data: Object.freeze({ mount: '/data', size: '2Gi' }) }),
  }),
});

export function resolveCloudTier(tier = 'starter') {
  const normalized = String(tier || 'starter').trim().toLowerCase();
  if (normalized === 'dev' || normalized === 'starter') {
    return { tier: 'starter', preset: CLOUD_TIERS.starter };
  }
  if (normalized === 'scale') {
    return { tier: 'scale', preset: CLOUD_TIERS.scale };
  }
  throw new Error(`Unsupported Threadify Cloud tier "${tier}" (expected "starter" or "scale"; enterprise typically self-hosts)`);
}

// Registry must persist the workspace, license, and origin before invoking this
// function, so a retry presents the same intent.
// Pass `tier` ("starter" or "scale") plus optional `nats`, `postgres`,
// `resources`, `volumes`, or `signingMasterKey` overrides to configure the instance.
export async function provisionThreadify({
  workspaceId,
  licenseKey,
  signingMasterKey,
  origin,
  stateDirectory,
  credentialFile,
  tier = 'starter',
  aiGatewayUrl = process.env.THREADIFY_CLOUD_AI_GATEWAY_URL || 'https://registry.usefused.com/api/ai/v1',
  aiGatewayModel = process.env.THREADIFY_CLOUD_AI_GATEWAY_MODEL || 'threadify-agent',
  classifierModel = process.env.THREADIFY_CLOUD_CLASSIFIER_MODEL || 'threadify-classifier',
  nats = {},
  postgres = {},
  resources,
  volumes,
}) {
  if (typeof workspaceId !== 'string' || !workspaceId || typeof licenseKey !== 'string' || !licenseKey) {
    throw new Error('Stable workspace ID and license are required');
  }
  const url = new URL(origin);
  if (url.protocol !== 'https:' || url.origin !== origin || url.username || url.password) {
    throw new Error('Threadify requires an exact HTTPS origin');
  }

  const { tier: resolvedTier, preset } = resolveCloudTier(tier);
  const resolvedNats = { ...preset.nats, ...nats };
  const resolvedPostgres = { ...preset.postgres, ...postgres };

  const id = createHash('sha256').update(workspaceId).digest('hex').slice(0, 24);
  const name = `threadify-${id}`;
  const databaseName = `threadify_${id}`;
  const licenseSecret = `${name}-license`;
  const signingMasterKeySecret = `${name}-signing-master-key`;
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
    THREADIFY_CLASSIFIER_AUTH: 'threadify_license',
    THREADIFY_CLASSIFIER_URL: aiGatewayUrl,
    THREADIFY_CLASSIFIER_MODEL: classifierModel,
  };
  const optionalEnv = [
    ['NATS_MAX_MEMORY_BYTES', resolvedNats.maxMemoryBytes],
    ['NATS_MAX_STORE_BYTES', resolvedNats.maxStoreBytes],
    ['NATS_ARCHIVAL_MAX_BYTES', resolvedNats.archivalMaxBytes],
    ['NATS_NOTIFICATIONS_MAX_BYTES', resolvedNats.notificationsMaxBytes],
    ['NATS_DLQ_MAX_BYTES', resolvedNats.dlqMaxBytes],
    ['POSTGRES_MAX_CONNECTIONS', resolvedPostgres.maxConnections],
    ['POSTGRES_MAX_IDLE_CONNECTIONS', resolvedPostgres.maxIdleConnections],
  ];
  for (const [key, value] of optionalEnv) {
    if (value !== undefined && value !== null && value !== '') {
      env[key] = String(value);
    }
  }

  await hostlier.setInstanceSecret(name, licenseSecret, licenseKey);
  const secrets = {
    THREADIFY_LICENSE_KEY: `secret://${licenseSecret}`,
  };
  if (typeof signingMasterKey === 'string' && signingMasterKey.trim().length > 0) {
    await hostlier.setInstanceSecret(name, signingMasterKeySecret, signingMasterKey.trim());
    secrets.THREADIFY_SIGNING_MASTER_KEY = `secret://${signingMasterKeySecret}`;
  }
  const status = await hostlier.ensure({
    name,
    route: origin,
    databaseName,
    env,
    secrets,
    ...(resources ? { resources } : {}),
    ...(volumes ? { volumes } : {}),
  });
  return {
    name,
    databaseName,
    tier: resolvedTier,
    limits: {
      nats: resolvedNats,
      postgres: resolvedPostgres,
      resources: resources || preset.resources,
      volumes: volumes || preset.volumes,
    },
    status,
  };
}
