import { useEffect, useRef, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { formatDistanceToNow } from 'date-fns';
import {
  BookOpen,
  Copy,
  Check,
  Shield,
  ShieldCheck,
  ShieldAlert,
  Loader2,
  AlertTriangle,
  ExternalLink,
  RefreshCw,
  StopCircle,
  Trash2,
  UserPlus,
  ChevronDown,
  MoreHorizontal,
  X,
} from 'lucide-react';
import { getConfig } from '~/config.client';
import { graphqlClient, type StepStateInfo, type TeamRef, type Thread } from '~/lib/graphql';
import { usePermissions } from '~/components/SessionProvider';
import type { StepRules } from './execution';
import { ThreadRulebookLink } from './ThreadRulebookLink';

export interface ThreadHeaderProps {
  thread: Thread;
  rules: Map<StepStateInfo, StepRules>;
  liveConnected?: boolean;
  isRefetching: boolean;
  onInvite?: () => void;
  onEndThread?: () => void;
  onDeleteThread?: () => void;
  onOpenValidations?: () => void;
}

const emailInName = /[^\s@]+@[^\s@]+\.[^\s@]+/;

function teamLabel(team: TeamRef) {
  // Older engines can still send the signup address in the default team name.
  const name = team.isDefault && emailInName.test(team.name) ? 'Default' : team.name;
  return team.deleted ? `${name} (deleted)` : name;
}

function creatorLabel(name: string) {
  const displayName = name.split(/\s+/).filter(word => !emailInName.test(word)).join(' ');
  return displayName || name.split('@')[0];
}

function ThreadRulebook({ thread, asTitle = false }: { thread: Thread; asTitle?: boolean }) {
  const { rulebookName, rulebookVersion } = thread;
  if (!rulebookName) return null;

  const className = `inline-flex max-w-full items-center gap-1.5 rounded-md align-middle ${asTitle
    ? 'text-ink'
    : 'bg-pitch-100 px-2.5 py-1 text-sm font-bold text-pitch-950'}`;
  return (
    <ThreadRulebookLink name={rulebookName} thread={thread} className={`${className} group hover:bg-pitch-200 focus-visible:outline-2 focus-visible:outline-offset-2`}>
      <BookOpen aria-hidden="true" className="h-4 w-4 shrink-0 text-pitch-dark" />
      <span className="sr-only">Rulebook</span>
      <span className="min-w-0 underline decoration-pitch-800/40 underline-offset-2 group-hover:decoration-current [overflow-wrap:anywhere]">{rulebookName}</span>
      {!!rulebookVersion && <span className="font-mono text-xs font-bold text-pitch-800">v{rulebookVersion}</span>}
    </ThreadRulebookLink>
  );
}

export function ThreadHeader({
  thread,
  rules,
  liveConnected,
  isRefetching,
  onInvite,
  onEndThread,
  onDeleteThread,
  onOpenValidations,
}: ThreadHeaderProps) {
  const { can } = usePermissions();
  const [copied, setCopied] = useState(false);
  const [copiedRef, setCopiedRef] = useState<string | null>(null);
  const [integrityOpen, setIntegrityOpen] = useState(false);
  const [actionsOpen, setActionsOpen] = useState(false);
  const [copiedProof, setCopiedProof] = useState(false);
  const integrityRef = useRef<HTMLDivElement>(null);
  const actionsRef = useRef<HTMLDivElement>(null);
  const steps = thread.steps || [];
  const showEndThread = thread.status === 'active' && can('thread.end') && Boolean(onEndThread);
  const showDeleteThread =
    can('thread.delete') &&
    (thread.status !== 'active' || can('thread.delete.running')) &&
    Boolean(onDeleteThread);

  // Count step statuses in a single pass
  const { successCount, failedCount, violatedCount, pendingCount } = steps.reduce(
    (acc, step) => {
      if (step.status === 'failed') {
        acc.failedCount++;
      } else if (rules.get(step)?.issueCount) {
        acc.violatedCount++;
      } else if (step.status === 'success') {
        acc.successCount++;
      } else if (step.status === 'pending' || step.status === 'in_progress') {
        acc.pendingCount++;
      }
      return acc;
    },
    { successCount: 0, failedCount: 0, violatedCount: 0, pendingCount: 0 }
  );

  const summary = thread.notificationSummary;
  const totalViolationCount = summary
    ? (summary.criticalCount ?? 0) +
      (summary.majorCount ?? 0) +
      (summary.warningCount ?? 0) +
      (summary.minorCount ?? 0) || summary.validationCount || 0
    : violatedCount;

  // Fetch thread hash chain & post-quantum signature verification
  const { data: hashChainStatus, isLoading: isVerifying, isError: isVerifyError, refetch: refetchIntegrity } = useQuery({
    queryKey: ['threadIntegrity', thread.id, steps.length, thread.status],
    queryFn: () => graphqlClient.verifyThreadIntegrity(thread.id),
    enabled: !!thread.id && steps.length > 0,
    refetchInterval: (query) =>
      thread.status === 'active' && query.state.data && !query.state.data.verified ? 1500 : false,
  });

  // Dismiss integrity proof and actions popovers on outside click or Escape
  useEffect(() => {
    if (!integrityOpen && !actionsOpen) return;

    const handleMouseDown = (event: MouseEvent) => {
      const target = event.target as Node;
      if (integrityOpen && integrityRef.current && !integrityRef.current.contains(target)) {
        setIntegrityOpen(false);
      }
      if (actionsOpen && actionsRef.current && !actionsRef.current.contains(target)) {
        setActionsOpen(false);
      }
    };

    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        setIntegrityOpen(false);
        setActionsOpen(false);
      }
    };

    document.addEventListener('mousedown', handleMouseDown);
    document.addEventListener('keydown', handleKeyDown);
    return () => {
      document.removeEventListener('mousedown', handleMouseDown);
      document.removeEventListener('keydown', handleKeyDown);
    };
  }, [integrityOpen, actionsOpen]);

  const formatAlgorithm = (algorithm?: string | null) => {
    if (!algorithm || /ml-?dsa-?65/i.test(algorithm)) {
      return 'SHA3-256 chain + Ed25519 & ML-DSA-65 (NIST FIPS 204 post-quantum)';
    }
    return algorithm;
  };

  const publicKeysUrl = (() => {
    try {
      return `${getConfig().engineUrl.replace(/\/+$/, '')}/.well-known/threadify-keys.json`;
    } catch {
      return '/.well-known/threadify-keys.json';
    }
  })();

  const formatTimestamp = (value?: string | null) => {
    if (!value) return null;
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) return value;
    return `${date.toLocaleString()} (${formatDistanceToNow(date, { addSuffix: true })})`;
  };

  const copyProofJson = () => {
    if (!hashChainStatus) return;
    const proof = {
      threadId: thread.id,
      status: thread.status,
      verified: hashChainStatus.verified,
      signatureVerified: hashChainStatus.signatureVerified ?? false,
      algorithm: hashChainStatus.algorithm ?? null,
      keyId: hashChainStatus.keyId ?? null,
      totalEvents: hashChainStatus.totalEvents,
      sealedAt: hashChainStatus.sealedAt ?? null,
      seal: hashChainStatus.seal ?? null,
    };
    navigator.clipboard.writeText(JSON.stringify(proof, null, 2));
    setCopiedProof(true);
    setTimeout(() => setCopiedProof(false), 2000);
  };

  // Older engines only supply the owner ID.
  const creator = thread.createdBy?.trim();
  const creatorName = creator && creator !== thread.ownerId ? creator : undefined;
  const { data: resolvedOwner, isLoading: resolvingOwner } = useQuery({
    queryKey: ['resolveActor', thread.ownerId],
    queryFn: () => graphqlClient.resolveActors([thread.ownerId]),
    enabled: !!thread.ownerId && !creatorName,
  });
  const ownerName = resolvedOwner?.find(actor => actor.id === thread.ownerId)?.name?.trim();

  const copyThreadId = () => {
    navigator.clipboard.writeText(thread.id);
    setCopied(true);
    setTimeout(() => setCopied(false), 2000);
  };

  const statusConfig = {
    active: { label: 'Active', color: 'bg-blue-200 text-ink border-ink' },
    completed: { label: 'Completed', color: 'bg-green-200 text-ink border-ink' },
    closed: { label: 'Closed', color: 'bg-stone-200 text-ink border-ink' },
    failed: { label: 'Failed', color: 'bg-red-200 text-ink border-ink' },
    cancelled: { label: 'Cancelled', color: 'bg-gray-100 text-ink border-ink' },
  };

  const config = statusConfig[thread.status as keyof typeof statusConfig] || statusConfig.active;
  const isActive = thread.status === 'active';
  const streaming = isActive && liveConnected !== undefined;
  const connectionLabel = liveConnected ? 'Live updates connected' : 'Connecting to live updates';
  const title = thread.label || thread.rulebookName;
  const rulebookIsTitle = !!thread.rulebookName && title === thread.rulebookName;
  const integrityBadgeClass = 'inline-flex min-h-11 items-center gap-1.5 rounded-lg py-1 text-xs font-semibold lg:min-h-0 lg:rounded-full lg:border-2 lg:px-2.5 lg:font-extrabold';

  return (
    <div className="border-b border-gray-200 pb-2">
      {/* Thread Title and Status */}
      <div className="grid grid-cols-[minmax(0,1fr)_auto] items-start gap-x-2 gap-y-1 lg:mb-2 lg:flex lg:flex-wrap lg:items-center lg:gap-3">
        <h1 className="min-w-0 self-center break-words text-xl leading-tight text-ink lg:flex-1 lg:text-3xl">
          {rulebookIsTitle ? <ThreadRulebook thread={thread} asTitle /> : title || thread.id}
          {title && <span className="hidden lg:inline"> ({thread.id.split('-').pop()})</span>}
        </h1>
        <div className="col-span-2 row-start-2 flex flex-wrap items-center gap-x-3 gap-y-1 lg:contents">
          <span
            role="status"
            title={streaming ? connectionLabel : undefined}
            className={`inline-flex items-center gap-1.5 rounded-lg px-2 py-1 text-xs font-semibold lg:rounded-full lg:border-2 lg:px-2.5 lg:font-extrabold ${config.color}`}
          >
            {streaming && (
              <span className="flex h-3 w-3 items-center justify-center">
                {isRefetching ? (
                  <RefreshCw aria-label="Refreshing" className="h-3 w-3 motion-safe:animate-spin" />
                ) : (
                  <span aria-hidden="true" className={`h-2 w-2 rounded-full ${liveConnected ? 'bg-blue-700' : 'bg-amber-700'}`} />
                )}
              </span>
            )}
            {config.label}
            {streaming && !liveConnected && <span aria-hidden="true">· Connecting…</span>}
            {streaming && <span className="sr-only">, {connectionLabel}</span>}
          </span>
          {totalViolationCount > 0 && (
            <button
              type="button"
              onClick={onOpenValidations}
              disabled={!onOpenValidations}
              className="inline-flex items-center gap-1.5 rounded-lg bg-orange-100 px-2 py-1 text-xs font-semibold text-orange-900 lg:rounded-full lg:border-2 lg:border-ink lg:bg-peach lg:px-2.5 lg:font-extrabold lg:text-ink lg:shadow-sm"
              title={`${totalViolationCount} rulebook ${totalViolationCount === 1 ? 'violation' : 'violations'} recorded on this thread`}
            >
              <AlertTriangle className="w-3.5 h-3.5 text-orange-800 shrink-0" />
              {totalViolationCount} {totalViolationCount === 1 ? 'Violation' : 'Violations'}
            </button>
          )}

          {/* Post-Quantum Cryptographic Integrity Badge & Popover */}
          <div ref={integrityRef} className="relative flex items-center">
            {steps.length === 0 ? (
              <span
                className={`${integrityBadgeClass} border-stone-300 text-stone-600 lg:bg-stone-100`}
                title="Hybrid post-quantum seal (SHA3-256 + Ed25519 + ML-DSA-65) activates once the first step is recorded"
              >
                <Shield className="w-3.5 h-3.5 text-stone-400 shrink-0" />
                <span>PQ Ready</span>
              </span>
            ) : isVerifying ? (
              <div className={`${integrityBadgeClass} border-ink lg:bg-gray-50`}>
                <Loader2 className="w-3.5 h-3.5 text-gray-500 animate-spin" />
                <span className="text-gray-600">Verifying…</span>
              </div>
            ) : isVerifyError && !hashChainStatus ? (
              <button
                type="button"
                onClick={() => { void refetchIntegrity(); }}
                className={`${integrityBadgeClass} border-ink text-amber-950 hover:brightness-95 lg:bg-amber-100 lg:shadow-sm`}
                title="Unable to verify integrity right now — click to retry"
              >
                <ShieldAlert className="w-3.5 h-3.5 text-amber-800 shrink-0" />
                <span>Retry Check</span>
              </button>
            ) : hashChainStatus ? (
                <>
                  <button
                    type="button"
                    onClick={() => { setIntegrityOpen((open) => !open); setActionsOpen(false); }}
                    aria-expanded={integrityOpen}
                    aria-haspopup="dialog"
                    className={`${integrityBadgeClass} border-ink transition-colors hover:brightness-95 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark lg:shadow-sm ${
                      hashChainStatus.verified
                        ? 'text-green-800 lg:bg-mint'
                        : 'text-red-800 lg:bg-coral-light'
                    }`}
                    title={
                      hashChainStatus.verified
                        ? 'Click to inspect post-quantum cryptographic proof'
                        : 'Click to inspect integrity verification failure'
                    }
                  >
                    {hashChainStatus.verified ? (
                      <>
                        <ShieldCheck className="w-3.5 h-3.5 text-green-800 shrink-0" />
                        <span>PQ Verified</span>
                      </>
                    ) : (
                      <>
                        <ShieldAlert className="w-3.5 h-3.5 text-red-800 shrink-0" />
                        <span>Integrity Broken</span>
                      </>
                    )}
                  </button>

                  {integrityOpen && (
                    <div
                      role="dialog"
                      aria-label={
                        hashChainStatus.verified
                          ? 'Cryptographic thread integrity proof'
                          : 'Thread integrity verification failure'
                      }
                      className="fixed inset-x-4 top-20 z-50 mx-auto max-w-sm lg:mx-0 max-h-[calc(100dvh-6rem)] overflow-y-auto rounded-2xl border-2 border-ink bg-white p-4 text-ink shadow-md lg:absolute lg:left-auto lg:right-0 lg:top-full lg:mt-2 lg:max-h-[70vh] lg:w-96 lg:max-w-[calc(100vw-2rem)]"
                    >
                      {hashChainStatus.verified ? (
                        <div className="space-y-3">
                          <div className="flex items-start justify-between gap-2 pb-2.5 border-b-2 border-gray-200">
                            <div className="flex items-center gap-2 min-w-0">
                              <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-xl border-2 border-ink bg-mint shadow-sm">
                                <ShieldCheck className="h-4 w-4 text-green-900" />
                              </span>
                              <div className="min-w-0">
                                <p className="text-sm font-extrabold leading-tight text-ink">
                                  Tamper-evident ledger verified
                                </p>
                                <p className="text-[11px] font-medium text-gray-500">
                                  {hashChainStatus.signatureVerified
                                    ? 'Hybrid post-quantum signature valid'
                                    : 'Hash chain continuity verified'}
                                </p>
                              </div>
                            </div>
                            <button
                              type="button"
                              onClick={() => setIntegrityOpen(false)}
                              aria-label="Close integrity details"
                              className="rounded-lg p-1 text-gray-500 hover:bg-gray-100 hover:text-ink transition-colors"
                            >
                              <X className="h-4 w-4" />
                            </button>
                          </div>

                          <dl className="space-y-2.5 text-xs">
                            <div>
                              <dt className="text-[11px] font-bold uppercase tracking-wide text-gray-500">
                                Algorithm
                              </dt>
                              <dd className="mt-0.5 font-semibold text-ink">
                                {formatAlgorithm(hashChainStatus.algorithm)}
                              </dd>
                            </div>

                            {hashChainStatus.keyId && (
                              <div>
                                <dt className="text-[11px] font-bold uppercase tracking-wide text-gray-500">
                                  Signing Key ID
                                </dt>
                                <dd className="mt-0.5 break-all rounded-md border border-gray-200 bg-gray-50 px-2 py-1 font-mono text-[11px] text-ink">
                                  {hashChainStatus.keyId}
                                </dd>
                              </div>
                            )}

                            <div className="grid grid-cols-2 gap-3">
                              <div>
                                <dt className="text-[11px] font-bold uppercase tracking-wide text-gray-500">
                                  Verified steps
                                </dt>
                                <dd className="mt-0.5 font-extrabold text-ink">
                                  {hashChainStatus.totalEvents}
                                </dd>
                              </div>

                              <div>
                                <dt className="text-[11px] font-bold uppercase tracking-wide text-gray-500">
                                  {hashChainStatus.sealedAt ? 'Sealed' : 'Last verified'}
                                </dt>
                                <dd className="mt-0.5 font-medium text-ink">
                                  {formatTimestamp(
                                    hashChainStatus.sealedAt || hashChainStatus.lastVerifiedAt
                                  ) || '—'}
                                </dd>
                              </div>
                            </div>

                            <div>
                              <dt className="text-[11px] font-bold uppercase tracking-wide text-gray-500">
                                Public keys
                              </dt>
                              <dd className="mt-0.5">
                                <a
                                  href={publicKeysUrl}
                                  target="_blank"
                                  rel="noopener noreferrer"
                                  className="inline-flex items-center gap-1 font-mono text-[11px] font-semibold text-green-800 underline decoration-2 underline-offset-2 hover:text-green-950"
                                >
                                  /.well-known/threadify-keys.json
                                  <ExternalLink className="h-3 w-3 shrink-0" />
                                </a>
                              </dd>
                            </div>
                          </dl>

                          <div className="pt-2 border-t-2 border-gray-200">
                            <button
                              type="button"
                              onClick={copyProofJson}
                              className="inline-flex w-full items-center justify-center gap-1.5 rounded-lg border-2 border-ink bg-mint px-3 py-2 text-xs font-extrabold text-ink shadow-sm hover:brightness-95 transition-all press"
                            >
                              {copiedProof ? (
                                <>
                                  <Check className="h-3.5 w-3.5 text-green-900" />
                                  Copied!
                                </>
                              ) : (
                                <>
                                  <Copy className="h-3.5 w-3.5 text-ink" />
                                  Copy proof JSON
                                </>
                              )}
                            </button>
                          </div>
                        </div>
                      ) : (
                        <div className="space-y-3">
                          <div className="flex items-start justify-between gap-2 pb-2.5 border-b-2 border-gray-200">
                            <div className="flex items-center gap-2 min-w-0">
                              <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-xl border-2 border-ink bg-coral-light shadow-sm">
                                <ShieldAlert className="h-4 w-4 text-red-900" />
                              </span>
                              <div className="min-w-0">
                                <p className="text-sm font-extrabold leading-tight text-ink">
                                  Integrity Broken
                                </p>
                                <p className="text-[11px] font-medium text-red-700">
                                  Cryptographic verification failed
                                </p>
                              </div>
                            </div>
                            <button
                              type="button"
                              onClick={() => setIntegrityOpen(false)}
                              aria-label="Close integrity details"
                              className="rounded-lg p-1 text-gray-500 hover:bg-gray-100 hover:text-ink transition-colors"
                            >
                              <X className="h-4 w-4" />
                            </button>
                          </div>

                          <div className="rounded-lg border-2 border-ink bg-red-50 p-2.5 text-xs font-medium text-red-900 break-words">
                            {hashChainStatus.error ||
                              'Integrity check failed — steps may be out of order or modified.'}
                          </div>

                          <dl className="space-y-2 text-xs">
                            {hashChainStatus.brokenAt && (
                              <div>
                                <dt className="text-[11px] font-bold uppercase tracking-wide text-gray-500">
                                  Broken at
                                </dt>
                                <dd className="mt-0.5 font-mono text-[11px] font-semibold text-ink">
                                  {formatTimestamp(hashChainStatus.brokenAt)}
                                </dd>
                              </div>
                            )}

                            <div className="grid grid-cols-2 gap-3">
                              <div>
                                <dt className="text-[11px] font-bold uppercase tracking-wide text-gray-500">
                                  Total events
                                </dt>
                                <dd className="mt-0.5 font-extrabold text-ink">
                                  {hashChainStatus.totalEvents}
                                </dd>
                              </div>
                              {hashChainStatus.lastVerifiedAt && (
                                <div>
                                  <dt className="text-[11px] font-bold uppercase tracking-wide text-gray-500">
                                    Checked
                                  </dt>
                                  <dd className="mt-0.5 font-medium text-ink">
                                    {formatTimestamp(hashChainStatus.lastVerifiedAt)}
                                  </dd>
                                </div>
                              )}
                            </div>
                          </dl>
                        </div>
                      )}
                    </div>
                  )}
                </>
              ) : null}
          </div>
        </div>

        <div ref={actionsRef} className="relative col-start-2 row-start-1 lg:ml-auto">
          <button
            type="button"
            onClick={() => { setActionsOpen((open) => !open); setIntegrityOpen(false); }}
            aria-label="Thread actions"
            aria-expanded={actionsOpen}
            aria-haspopup="menu"
            className="inline-flex h-11 w-11 items-center justify-center gap-1.5 rounded-lg text-ink hover:bg-stone-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark lg:h-auto lg:w-auto lg:border-2 lg:border-ink lg:bg-white lg:px-3 lg:py-1.5 lg:text-xs lg:font-extrabold lg:shadow-sm"
          >
            <MoreHorizontal className="h-5 w-5 lg:hidden" />
            <span className="hidden lg:inline">Actions</span>
            <ChevronDown className={`hidden h-3.5 w-3.5 transition-transform lg:block ${actionsOpen ? 'rotate-180' : ''}`} />
          </button>
          {actionsOpen && (
            <div
              role="menu"
              aria-label="Thread actions"
              className="absolute right-0 top-full z-50 mt-2 w-44 rounded-xl border border-gray-200 bg-white p-1.5 shadow-[0_8px_24px_rgba(27,27,47,0.12)] lg:border-2 lg:border-ink lg:shadow-md"
            >
              <button
                type="button"
                role="menuitem"
                onClick={copyThreadId}
                className="flex min-h-11 w-full items-center gap-2 rounded-lg px-3 py-2 text-left text-xs font-semibold text-ink hover:bg-stone-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark lg:min-h-0"
              >
                {copied ? <Check className="h-3.5 w-3.5 shrink-0 text-green-700" /> : <Copy className="h-3.5 w-3.5 shrink-0" />}
                {copied ? 'Copied thread ID' : 'Copy thread ID'}
              </button>
              {isActive && thread.viewerCanInvite && onInvite && (
                <button
                  type="button"
                  role="menuitem"
                  onClick={() => {
                    setActionsOpen(false);
                    onInvite();
                  }}
                  className="flex min-h-11 w-full items-center gap-2 rounded-lg px-3 py-2 text-left text-xs font-semibold text-ink hover:bg-stone-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark lg:min-h-0"
                >
                  <UserPlus className="h-3.5 w-3.5 shrink-0" />
                  Invite a team
                </button>
              )}
              {showEndThread && (
                <button
                  type="button"
                  role="menuitem"
                  onClick={() => {
                    setActionsOpen(false);
                    onEndThread?.();
                  }}
                  className="flex min-h-11 w-full items-center gap-2 rounded-lg px-3 py-2 text-left text-xs font-semibold text-ink transition-colors hover:bg-sun-light focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark lg:min-h-0"
                >
                  <StopCircle className="h-3.5 w-3.5 shrink-0" />
                  End thread
                </button>
              )}
              {showDeleteThread && (
                <button
                  type="button"
                  role="menuitem"
                  onClick={() => {
                    setActionsOpen(false);
                    onDeleteThread?.();
                  }}
                  className="flex min-h-11 w-full items-center gap-2 rounded-lg px-3 py-2 text-left text-xs font-semibold text-red-700 transition-colors hover:bg-red-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-red-500 lg:min-h-0"
                >
                  <Trash2 className="h-3.5 w-3.5 shrink-0" />
                  Delete thread
                </button>
              )}
            </div>
          )}
        </div>
      </div>

      <div className="pt-2 lg:pt-0">
        {/* Metadata Row */}
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5 text-xs text-gray-600">
          {!rulebookIsTitle && <ThreadRulebook thread={thread} />}
          {!!thread.teams?.length && (
            <div className="flex min-w-0 items-baseline gap-2">
              <span className="shrink-0 text-gray-500">{thread.teams.length === 1 ? 'Team' : 'Teams'}</span>
              <span className="min-w-0 font-medium text-gray-900 [overflow-wrap:anywhere]">
                {thread.teams.map(teamLabel).join(', ')}
              </span>
            </div>
          )}
          {thread.tags && thread.tags.length > 0 && (
            <div className="flex items-center gap-1.5 flex-wrap">
              {thread.tags.map((tag) => (
                <span
                  key={tag}
                  className="max-w-full break-words rounded-md bg-stone-100 px-2 py-0.5 text-xs font-medium text-gray-600 lg:rounded-full lg:border-2 lg:border-ink lg:bg-violet-200 lg:text-ink"
                >
                  {tag}
                </span>
              ))}
            </div>
          )}

          {thread.startedAt && (
            <div className="flex items-center gap-2">
              <span className="text-gray-500">Started</span>
              <span className="font-medium text-gray-900">{formatDistanceToNow(new Date(thread.startedAt), { addSuffix: true })}</span>
            </div>
          )}

          {(creatorName || thread.ownerId) && (
            <div className="flex min-w-0 items-start gap-2 lg:items-center">
              <span className="shrink-0 text-gray-500">Created By</span>
              <span className="min-w-0 break-words font-medium text-gray-900">
                {creatorLabel(creatorName || ownerName || '') || (resolvingOwner ? 'Loading…' : 'Name unavailable')}
              </span>
            </div>
          )}

          <div className="flex max-w-full items-center gap-3 overflow-x-auto">
            <div className="flex items-center gap-1.5">
              <span className="font-medium text-gray-900">{steps.length}</span>
              <span className="text-gray-500">{steps.length === 1 ? 'step' : 'steps'}</span>

            </div>
            <div className="flex items-center gap-1.5">
              <div className="w-2 h-2 rounded-full bg-green-500"></div>
              <span className="font-medium text-gray-900">{successCount}</span>
            </div>
            <div className="flex items-center gap-1.5">
              <div className="w-2 h-2 rounded-full bg-red-500"></div>
              <span className="font-medium text-gray-900">{failedCount}</span>
            </div>
            <div className="flex items-center gap-1.5">
              <div className="w-2 h-2 rounded-full bg-orange-500"></div>
              <span className="font-medium text-gray-900">{violatedCount}</span>
            </div>
            <div className="flex items-center gap-1.5">
              <div className="w-2 h-2 rounded-full bg-gray-500"></div>
              <span className="font-medium text-gray-900">{pendingCount}</span>
            </div>
          </div>
        </div>

        {/* External References */}
        <div className="mt-2 pt-2 border-t border-gray-100">
          {(() => {
            let refsObj: Record<string, any> | null = null;

            if (thread.refs) {
              // Parse refs if it's a JSON string
              if (typeof thread.refs === 'string') {
                try {
                  refsObj = JSON.parse(thread.refs);
                } catch (e) {
                  refsObj = null;
                }
              } else if (typeof thread.refs === 'object') {
                refsObj = thread.refs;
              }
            }

            const refEntries = refsObj ? Object.entries(refsObj).filter(([key]) => isNaN(Number(key))) : [];
            const hasRefs = refEntries.length > 0;

            const copyToClipboard = (value: string, refKey: string) => {
              navigator.clipboard.writeText(value);
              setCopiedRef(refKey);
              setTimeout(() => setCopiedRef(null), 2000);
            };

            return hasRefs ? (
              <>
                <div className="text-xs font-semibold text-gray-700 mb-1 flex items-center gap-2">
                  <span>External References</span>
                  <span className="text-xs bg-cream text-ink px-1.5 py-0.5 rounded-full ring-2 ring-inset ring-ink">{refEntries.length}</span>
                </div>
                <div
                  role="region"
                  aria-label="External references"
                  tabIndex={0}
                  className="scrollbar-hide flex gap-1.5 overflow-x-auto rounded focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-cloud-dark"
                >
                  {refEntries.map(([key, value]) => (
                    <div
                      key={key}
                      className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap rounded border border-gray-200 bg-gray-50 px-1.5 py-0.5 text-xs"
                    >
                      <span className="font-medium text-gray-500" title={key}>{key}:</span>
                      <span className="font-mono text-gray-700" title={String(value)}>
                        {String(value)}
                      </span>
                      <button
                        onClick={() => copyToClipboard(String(value), key)}
                        className="ml-0.5 flex h-11 w-11 shrink-0 items-center justify-center rounded transition-colors hover:bg-gray-200 lg:h-7 lg:w-7"
                        title="Copy value"
                      >
                        {copiedRef === key ? (
                          <Check className="w-2.5 h-2.5 text-green-600" />
                        ) : (
                          <Copy className="w-2.5 h-2.5 text-gray-400 hover:text-gray-600" />
                        )}
                      </button>
                    </div>
                  ))}
                </div>
              </>
            ) : (
              <p className="text-sm text-gray-400">No external system referenced</p>
            );
          })()}
        </div>
      </div>

      {thread.error && (
        <div className="mt-4 flex items-start gap-2 text-sm text-red-600 bg-red-50 border-2 border-ink rounded-md p-3">
          <AlertTriangle className="w-4 h-4 mt-0.5 flex-shrink-0" />
          <span>{thread.error}</span>
        </div>
      )}
    </div>
  );
}
