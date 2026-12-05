import { Shield, ShieldAlert, ShieldCheck } from 'lucide-react';

interface ThreadIntegrityIconProps {
  verified?: boolean | null;
  hasSteps?: boolean;
}

/**
 * Compact post-quantum integrity icon badge for thread list rows,
 * backed by the existing GraphQL `hashChainVerified` and `lastHash` fields.
 */
export function ThreadIntegrityIcon({ verified, hasSteps }: ThreadIntegrityIconProps) {
  if (verified === undefined || verified === null) return null;

  if (verified === false) {
    return (
      <span
        role="img"
        aria-label="Integrity broken"
        title="Thread cryptographic integrity verification failed"
        className="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-full border-2 border-ink bg-coral-light text-red-900 shadow-sm"
      >
        <ShieldAlert className="h-3.5 w-3.5" strokeWidth={2.4} />
      </span>
    );
  }

  if (hasSteps) {
    return (
      <span
        role="img"
        aria-label="Post-quantum verified"
        title="Post-quantum verified (SHA3-256 + Ed25519 + ML-DSA-65)"
        className="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-full border-2 border-ink bg-mint text-green-900 shadow-sm"
      >
        <ShieldCheck className="h-3.5 w-3.5" strokeWidth={2.4} />
      </span>
    );
  }

  return (
    <span
      role="img"
      aria-label="Awaiting sealed steps"
      title="Awaiting first recorded step to seal"
      className="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-full border-2 border-stone-300 bg-stone-100 text-stone-400"
    >
      <Shield className="h-3.5 w-3.5" strokeWidth={2.2} />
    </span>
  );
}
