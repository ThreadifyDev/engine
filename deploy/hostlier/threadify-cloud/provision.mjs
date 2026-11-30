import { createHash } from 'node:crypto';
import { fileURLToPath } from 'node:url';
import { createHostlierCloud } from '@hostlier/cloud-sdk';

// Registry must persist the workspace, license, origin, and hash-chain key
// before invoking this function, so a retry presents the same intent.
export async function provisionThreadify({
  workspaceId,
  licenseKey,
  hashChainSecret,
  origin,
  stateDirectory,
  credentialFile,
  aiGatewayUrl = process.env.THREADIFY_CLOUD_AI_GATEWAY_URL || 'https://ai.threadify.dev/v1',
  aiGatewayModel = process.env.THREADIFY_CLOUD_AI_GATEWAY_MODEL || 'threadify-agent',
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

  await hostlier.setInstanceSecret(name, licenseSecret, licenseKey);
  await hostlier.setInstanceSecret(name, hashSecret, hashChainSecret);
  const status = await hostlier.ensure({
    name,
    route: origin,
    databaseName,
    env: {
      GO_ENV: 'production',
      THREADIFY_PUBLIC_URL: origin,
      THREADIFY_BROWSER_ORIGIN: origin,
      THREADIFY_WITH_AGENT: 'true',
      THREADIFY_AI_GATEWAY_AUTH: 'threadify_license',
      THREADIFY_AI_GATEWAY_URL: aiGatewayUrl,
      THREADIFY_AI_GATEWAY_MODEL: aiGatewayModel,
    },
    secrets: {
      THREADIFY_LICENSE_KEY: `secret://${licenseSecret}`,
      HASH_CHAIN_SECRET_V1: `secret://${hashSecret}`,
    },
  });
  return { name, databaseName, status };
}
