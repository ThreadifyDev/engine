import { useEffect, useRef, useState } from 'react';
import { Link } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { formatDistanceToNow } from 'date-fns';
import {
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
  ChevronDown,
  X,
} from 'lucide-react';
import { getConfig } from '~/config.client';
import { graphqlClient, type Thread } from '~/lib/graphql';
import { usePermissions } from '~/components/SessionProvider';
import { TeamChip } from '~/components/TeamChip';

export interface ThreadHeaderProps {
  thread: Thread;
  liveConnected: boolean;
  isRefetching: boolean;
  onEndThread?: () => void;
  onDeleteThread?: () => void;
}

export function ThreadHeader({
  thread,
  liveConnected,
  isRefetching,
  onEndThread,
  onDeleteThread,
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
      switch (step.status) {
        case 'success':
          acc.successCount++;
          break;
        case 'failed':
          acc.failedCount++;
          break;
        case 'violated':
          acc.violatedCount++;
          break;
        case 'pending':
        case 'in_progress':
          acc.pendingCount++;
          break;
      }
      return acc;
    },
    { successCount: 0, failedCount: 0, violatedCount: 0, pendingCount: 0 }
  );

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

  // Resolve owner name from ownerId
  const { data: resolvedOwner } = useQuery({
    queryKey: ['resolveOwner', thread.ownerId],
    queryFn: () => graphqlClient.resolveActors([thread.ownerId]),
    enabled: !!thread.ownerId,
  });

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

  return (
    <div className="border-b border-gray-200 pb-6">
      {/* Thread Title and Status */}
      <div className="flex flex-wrap items-start gap-2 sm:items-center sm:gap-3 mb-4">
        <h1 className="min-w-0 basis-full break-words text-2xl leading-tight text-ink sm:basis-auto sm:flex-1 sm:text-3xl">
          {thread.label
            ? `${thread.label} (${thread.id.split('-').pop()})`
            : thread.contractName
              ? `${thread.contractName} (${thread.id.split('-').pop()})`
              : thread.id}
        </h1>
        <button
          onClick={copyThreadId}
          className="p-1.5 hover:bg-gray-100 rounded-lg transition-colors"
          title="Copy thread ID"
        >
          {copied ? <Check className="w-4 h-4 text-green-600" /> : <Copy className="w-4 h-4 text-gray-400" />}
        </button>
        <span className={`px-2.5 py-1 rounded-full text-xs font-extrabold border-2 ${config.color}`}>
          {config.label}
        </span>
        {thread.status === 'active' && (
          <span
            role="status"
            aria-label={liveConnected ? 'Live updates connected' : 'Connecting to live updates'}
            className="inline-flex shrink-0 items-center gap-1.5 text-xs font-medium text-blue-700"
          >
            <span aria-hidden="true" className={`h-2 w-2 rounded-full ${liveConnected ? 'bg-blue-500' : 'bg-amber-500'}`} />
            {liveConnected ? 'Live' : 'Connecting…'}
            {isRefetching && <RefreshCw aria-label="Refreshing" className="h-3 w-3 animate-spin" />}
          </span>
        )}
        
        {/* Post-Quantum Cryptographic Integrity Badge & Popover */}
        <div ref={integrityRef} className="relative flex items-center">
          {steps.length === 0 ? (
            <span
              className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full bg-stone-100 border-2 border-stone-300 text-stone-600"
              title="Hybrid post-quantum seal (SHA3-256 + Ed25519 + ML-DSA-65) activates once the first step is recorded"
            >
              <Shield className="w-3.5 h-3.5 text-stone-400 shrink-0" />
              <span className="text-xs font-extrabold">PQ Ready</span>
            </span>
          ) : isVerifying ? (
            <div className="flex items-center gap-1.5 px-2.5 py-1 rounded-full bg-gray-50 border-2 border-ink">
              <Loader2 className="w-3.5 h-3.5 text-gray-500 animate-spin" />
              <span className="text-xs font-extrabold text-gray-600">Verifying...</span>
            </div>
          ) : isVerifyError && !hashChainStatus ? (
            <button
              type="button"
              onClick={() => { void refetchIntegrity(); }}
              className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full bg-amber-100 border-2 border-ink text-amber-950 shadow-sm hover:brightness-95 press cursor-pointer"
              title="Unable to verify integrity right now — click to retry"
            >
              <ShieldAlert className="w-3.5 h-3.5 text-amber-800 shrink-0" />
              <span className="text-xs font-extrabold">Retry Check</span>
            </button>
          ) : hashChainStatus ? (
              <>
                <button
                  type="button"
                  onClick={() => setIntegrityOpen((open) => !open)}
                  aria-expanded={integrityOpen}
                  aria-haspopup="dialog"
                  className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full border-2 border-ink shadow-sm transition-all press cursor-pointer ${
                    hashChainStatus.verified
                      ? 'bg-mint text-ink hover:brightness-95'
                      : 'bg-coral-light text-ink hover:brightness-95'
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
                      <span className="text-xs font-extrabold text-green-950">PQ Verified</span>
                    </>
                  ) : (
                    <>
                      <ShieldAlert className="w-3.5 h-3.5 text-red-800 shrink-0" />
                      <span className="text-xs font-extrabold text-red-950">Integrity Broken</span>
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
                    className="absolute left-0 sm:left-auto sm:right-0 top-full mt-2 z-50 w-80 sm:w-96 max-w-[calc(100vw-2rem)] rounded-2xl border-[2.5px] border-ink bg-white p-4 shadow-md text-ink"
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

        {(showEndThread || showDeleteThread) && (
          <div ref={actionsRef} className="relative sm:ml-auto">
            <button
              type="button"
              onClick={() => setActionsOpen((open) => !open)}
              aria-expanded={actionsOpen}
              aria-haspopup="menu"
              className="inline-flex items-center gap-1.5 rounded-lg border-2 border-ink bg-white px-3 py-1.5 text-xs font-extrabold text-ink shadow-sm hover:bg-stone-50 press focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark"
            >
              Actions
              <ChevronDown className={`h-3.5 w-3.5 transition-transform ${actionsOpen ? 'rotate-180' : ''}`} />
            </button>
            {actionsOpen && (
              <div
                role="menu"
                aria-label="Thread actions"
                className="absolute left-0 sm:left-auto sm:right-0 top-full z-50 mt-2 w-44 rounded-xl border-[2.5px] border-ink bg-white p-1.5 shadow-md"
              >
                {showEndThread && (
                  <button
                    type="button"
                    role="menuitem"
                    onClick={() => {
                      setActionsOpen(false);
                      onEndThread?.();
                    }}
                    className="flex w-full items-center gap-2 rounded-lg px-3 py-2 text-left text-xs font-extrabold text-ink transition-colors hover:bg-sun-light focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-cloud-dark"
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
                    className="flex w-full items-center gap-2 rounded-lg px-3 py-2 text-left text-xs font-extrabold text-red-700 transition-colors hover:bg-red-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-red-500"
                  >
                    <Trash2 className="h-3.5 w-3.5 shrink-0" />
                    Delete thread
                  </button>
                )}
              </div>
            )}
          </div>
        )}
      </div>

      {/* Metadata Row */}
      <div className="flex flex-col items-start gap-3 text-sm text-gray-600 sm:flex-row sm:items-center sm:gap-6 sm:flex-wrap">
        {(thread.teams ?? []).length > 0 && (
          <div className="flex items-center gap-1.5 flex-wrap">
            {(thread.teams ?? []).map((t) => (
              <TeamChip key={t.id} team={t} />
            ))}
          </div>
        )}
        {thread.tags && thread.tags.length > 0 && (
          <div className="flex items-center gap-1.5 flex-wrap">
            {thread.tags.map((tag) => (
              <span
                key={tag}
                className="px-2 py-0.5 rounded-full text-xs font-medium bg-violet-200 text-ink border-2 border-ink"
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
        
        {thread.ownerId && (
          <div className="flex min-w-0 items-start gap-2 sm:items-center">
            <span className="text-gray-500">Created By</span>
            <span className="min-w-0 break-words font-medium text-gray-900">
              {resolvedOwner?.[0]?.name || thread.ownerId}
            </span>
          </div>
        )}
        
        {thread.contractId && thread.contractName && thread.contractVersion && (
          <div className="flex min-w-0 items-center gap-2">
            <span className="text-gray-500">Contract</span>
            <Link 
              to={`/u/contracts/${thread.contractId}/versions/${thread.contractVersion}`}
              className="min-w-0 break-all font-medium text-gray-900 hover:text-gray-700 hover:underline flex items-center gap-1.5 transition-colors"
            >
              {thread.contractName}
              <span className="text-gray-400">v{thread.contractVersion}</span>
              <ExternalLink className="w-3.5 h-3.5 text-gray-400" />
            </Link>
          </div>
        )}

        <div className="flex max-w-full items-center gap-4 overflow-x-auto pb-1 sm:ml-auto sm:pb-0">
          <div className="flex items-center gap-1.5">
            <span className="font-medium text-gray-900">{steps.length}</span>
            <span className="text-gray-500">Step(s)</span>
            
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
      <div className="mt-4 pt-4 border-t border-gray-100">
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
              <div className="text-xs font-semibold text-gray-700 mb-2 flex items-center gap-2">
                <span>External References</span>
                <span className="text-xs bg-cream text-ink px-1.5 py-0.5 rounded-full ring-2 ring-inset ring-ink">{refEntries.length}</span>
              </div>
              <div className="flex max-w-full flex-wrap gap-1">
                {refEntries.map(([key, value]) => (
                  <div
                    key={key}
                    className="inline-flex min-w-0 max-w-full items-center gap-1 px-1.5 py-0.5 bg-gray-50 border-2 border-ink rounded text-2xs"
                  >
                    <span className="shrink-0 font-medium text-gray-500 text-2xs">{key}:</span>
                    <span className="min-w-0 max-w-[180px] truncate text-gray-700 font-mono text-2xs sm:max-w-[240px]" title={String(value)}>
                      {String(value)}
                    </span>
                    <button
                      onClick={() => copyToClipboard(String(value), key)}
                      className="ml-0.5 p-0.5 hover:bg-gray-200 rounded transition-colors flex-shrink-0"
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

      {thread.error && (
        <div className="mt-4 flex items-start gap-2 text-sm text-red-600 bg-red-50 border-2 border-ink rounded-md p-3">
          <AlertTriangle className="w-4 h-4 mt-0.5 flex-shrink-0" />
          <span>{thread.error}</span>
        </div>
      )}
    </div>
  );
}
