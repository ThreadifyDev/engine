import { useState } from 'react';
import { Link } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { formatDistanceToNow } from 'date-fns';
import {
  Copy,
  Check,
  Shield,
  ShieldAlert,
  Loader2,
  AlertTriangle,
  ExternalLink,
  RefreshCw,
  StopCircle,
  Trash2,
} from 'lucide-react';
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

  // Fetch thread hash chain verification
  const { data: hashChainStatus, isLoading: isVerifying } = useQuery({
    queryKey: ['threadIntegrity', thread.id],
    queryFn: () => graphqlClient.verifyThreadIntegrity(thread.id),
    enabled: !!thread.id && steps.length > 0 && thread.status !== 'active',
  });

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
        
        {/* Hash Chain Verification Badge */}
        {steps.length > 0 && thread.status !== 'active' && (
          <div className="flex items-center">
            {isVerifying ? (
              <div className="flex items-center gap-1.5 px-2.5 py-1 rounded-lg bg-gray-50 border-2 border-ink">
                <Loader2 className="w-3.5 h-3.5 text-gray-400 animate-spin" />
                <span className="text-xs text-gray-600">Verifying...</span>
              </div>
            ) : hashChainStatus ? (
              <div 
                className={`flex items-center gap-1.5 px-2.5 py-1 rounded-full border-2 border-ink cursor-help ${
                  hashChainStatus.verified 
                    ? 'bg-mint' 
                    : 'bg-coral-light'
                }`}
                title={hashChainStatus.verified 
                  ? `All ${hashChainStatus.totalEvents} steps verified - No tampering detected. Verified ${formatDistanceToNow(new Date(hashChainStatus.lastVerifiedAt), { addSuffix: true })}.`
                  : `Integrity check failed - Steps may be out of order or modified. ${hashChainStatus.error || ''}`}
              >
                {hashChainStatus.verified ? (
                  <>
                    <Shield className="w-3.5 h-3.5 text-green-600" />
                    <span className="text-xs font-medium text-green-700">Hash Verified</span>
                  </>
                ) : (
                  <>
                    <ShieldAlert className="w-3.5 h-3.5 text-red-600" />
                    <span className="text-xs font-medium text-red-700">Hash Broken</span>
                  </>
                )}
              </div>
            ) : null}
          </div>
        )}

        {(showEndThread || showDeleteThread) && (
          <div className="flex flex-wrap items-center gap-2 sm:ml-auto">
            {showEndThread && (
              <button
                type="button"
                onClick={onEndThread}
                className="inline-flex items-center gap-1.5 rounded-lg border-2 border-ink bg-amber-200 px-3 py-1.5 text-xs font-extrabold text-ink shadow-sm transition hover:bg-amber-300 press"
              >
                <StopCircle className="h-3.5 w-3.5" />
                End thread
              </button>
            )}
            {showDeleteThread && (
              <button
                type="button"
                onClick={onDeleteThread}
                className="inline-flex items-center gap-1.5 rounded-lg border-2 border-ink bg-red-100 px-3 py-1.5 text-xs font-extrabold text-red-800 shadow-sm transition hover:bg-red-200 press"
              >
                <Trash2 className="h-3.5 w-3.5" />
                Delete thread
              </button>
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
