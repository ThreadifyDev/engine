import CopyButton from '~/components/CopyButton';
import { useState, type ReactNode } from 'react';
import { formatDistanceToNow } from 'date-fns';
import { useQuery } from '@tanstack/react-query';
import {
  CheckCircle2,
  XCircle,
  Clock,
  RefreshCw,
  Calendar,
  Hash,
  Code,
  ChevronRight,
  ShieldAlert,
  AlertTriangle,
  Info,
  User,
  Layers,
} from 'lucide-react';
import { graphqlClient, type StepStateInfo, type ThreadNotification, type ValidationResultInfo } from '~/lib/graphql';
import { RecordedActor } from './RecordedActor';
import { hasIssue, isFailedStatus } from './execution';
import { PreviousSteps } from './PreviousSteps';

// Calculate duration between two timestamps
function calculateDuration(startTime?: string, endTime?: string): string | null {
  if (!startTime || !endTime) return null;
  const start = new Date(startTime).getTime();
  const end = new Date(endTime).getTime();
  const durationMs = end - start;
  
  if (durationMs < 0) return null;
  if (durationMs === 0) return '< 1ms';
  if (durationMs < 1000) return `${durationMs}ms`;
  if (durationMs < 60000) return `${(durationMs / 1000).toFixed(2)}s`;
  if (durationMs < 3600000) return `${(durationMs / 60000).toFixed(2)}m`;
  return `${(durationMs / 3600000).toFixed(2)}h`;
}

// Format a timestamp string in a human-readable format with milliseconds.
// Accepts ISO 8601 with or without sub-second component.
function formatTimestampMs(iso: string): string {
  const d = new Date(iso);
  const ms = d.getMilliseconds().toString().padStart(3, '0');
  // Format: "Feb 20, 2026 at 5:48:09.732 PM"
  const baseFormat = d.toLocaleString('en-US', {
    month: 'short',
    day: 'numeric',
    year: 'numeric',
    hour: 'numeric',
    minute: '2-digit',
    second: '2-digit',
    hour12: true
  });
  // Insert milliseconds before AM/PM
  return baseFormat.replace(/(\d{2})\s+(AM|PM)/, `$1.${ms} $2`);
}

// Actor Section Component - Resolves actor ID to name
function ActorSection({ actorId, actorService }: { actorId: string; actorService?: string }) {
  const { data: actors, isLoading, isError } = useQuery({
    queryKey: ['resolveActor', actorId],
    queryFn: () => graphqlClient.resolveActors([actorId]),
    enabled: !!actorId,
  });

  const actor = actors?.find(actor => actor.id === actorId);

  return (
    <div className="space-y-2">
      <h5 className="font-bold text-gray-900 flex items-center gap-2">
        <User className="w-4 h-4" />
        Actor
      </h5>
      <div className="bg-cream border-2 border-ink p-3 rounded-lg">
        {isLoading ? (
          <div className="text-sm text-gray-500">Loading...</div>
        ) : !actor?.name?.trim() ? (
          <RecordedActor id={actorId} services={[actorService]} failed={isError} />
        ) : (
          <>
            <div className="font-medium text-black break-all">{actor.name}</div>
            {actor?.companyName && (
              <div className="text-xs text-gray-600 mt-1">{actor.companyName}</div>
            )}
            {actorService && (
              <div className="mt-2 flex items-center gap-2">
                <span className="text-xs text-gray-500">Service:</span>
                <span className="text-xs font-mono text-blue-600 break-all">{actorService}</span>
              </div>
            )}
          </>
        )}
      </div>
    </div>
  );
}

export function StepDetailContent({ 
  step, 
  steps = [],
  onOpenStep,
  showContext, 
  onToggleContext,
  validations,
  notifications = [],
  onNotificationClick,
  ruleDetails,
  onShowHistory,
  onShowViolations,
  onShowSubState,
}: { 
  step: StepStateInfo; 
  steps?: StepStateInfo[];
  onOpenStep?: (step: StepStateInfo) => void;
  threadId: string; 
  showContext: boolean; 
  onToggleContext: () => void;
  validations: ValidationResultInfo[];
  notifications?: ThreadNotification[];
  onNotificationClick?: (notification: ThreadNotification) => void;
  ruleDetails?: ReactNode;
  onShowHistory: (step: StepStateInfo) => void;
  onShowViolations?: (step: StepStateInfo) => void;
  onShowSubState?: (subSteps: any[], stepName: string, stepStartedAt?: string) => void;
}) {
  // Count validations for this step
  const stepValidations = validations.filter(
    v => v.stepName === step.stepName && (!v.idempotencyKey || v.idempotencyKey === step.idempotencyKey)
  );

  // Only show validations if there are actual failures (not just success)
  const issues = stepValidations.filter(hasIssue);
  const hasActualIssues = issues.length > 0;
  const issueMessages = new Set(
    issues.flatMap(r => r.validations.length ? r.validations.map(v => v.message) : r.message ? [r.message] : [])
  );
  const failureNotifications = notifications.filter(n => {
    const sev = (n.severity ?? '').toLowerCase();
    const isIssue = n.validationStatus === 'violated'
      || n.stepStatus === 'failed'
      || n.stepStatus === 'error'
      || !!n.violationType
      || sev === 'critical' || sev === 'major' || sev === 'warning' || sev === 'minor';
    if (!isIssue) return false;
    return !n.message || !issueMessages.has(n.message);
  });
  const [showErrorMessage, setShowErrorMessage] = useState(true);

  return (
    <div className="space-y-6">
      {/* Step Name & Status */}
      <div>
        <div className="flex items-center gap-2 mb-1">
          <h4 className="text-2xl font-bold text-black">{step.stepName}</h4>
          <CopyButton text={`${step.stepName}:${step.idempotencyKey}`} label="Copy step identifier" compact />
          {hasActualIssues ? (
            <AlertTriangle className="w-6 h-6 text-orange-600" />
          ) : step.status === 'success' ? (
            <CheckCircle2 className="w-6 h-6 text-green-600" />
          ) : isFailedStatus(step.status) ? (
            <XCircle className="w-6 h-6 text-red-600" />
          ) : step.status === 'in_progress' ? (
            <Clock className="w-6 h-6 text-blue-600" />
          ) : step.status === 'pending' ? (
            <Clock className="w-6 h-6 text-gray-400" />
          ) : null}
        </div>
        
        <div className="flex flex-wrap items-center gap-2">
          <span className={`inline-flex px-2 py-0.5 text-xs font-medium rounded-full ${
            step.status === 'success' ? 'bg-green-200 text-ink ring-2 ring-inset ring-ink' :
            isFailedStatus(step.status) ? 'bg-red-200 text-ink ring-2 ring-inset ring-ink' :
            step.status === 'violated' ? 'bg-orange-200 text-ink ring-2 ring-inset ring-ink' :
            step.status === 'in_progress' ? 'bg-blue-200 text-ink ring-2 ring-inset ring-ink' :
            'bg-gray-100 text-gray-800'
          }`}>
            {step.status}
          </span>
          {hasActualIssues && step.status !== 'violated' && (
            <span className="inline-flex items-center gap-1 px-2 py-0.5 text-xs font-extrabold rounded-full bg-peach text-ink ring-2 ring-inset ring-ink">
              <AlertTriangle className="w-3 h-3" />
              violated
            </span>
          )}

          <span className={`inline-flex items-center gap-1 px-2 py-0.5 text-xs font-extrabold rounded-full bg-cream text-gray-800 ring-2 ring-inset ring-ink`}>
            <Clock className="w-3 h-3" />
            {calculateDuration(step.startedAt, step.finishedAt)}
          </span>
          
          {/* Retry Count */}
          {step.retryCount > 0 && (
            <div className="flex items-center gap-1 text-orange-700">
              <RefreshCw className="w-3.5 h-3.5" />
              <span className="text-xs font-medium">Retried {step.retryCount} time{step.retryCount > 1 ? 's' : ''}</span>
            </div>
          )}
        </div>
      </div>

      {/* Violations & Failure Notifications */}
      {hasActualIssues && <ValidationIssues results={issues} />}
      {failureNotifications.length > 0 && (
        <StepFailureNotifications notifications={failureNotifications} onNotificationClick={onNotificationClick} />
      )}

      {/* Error/Success Message Display */}
      {step.history && step.history.length > 0 && step.history[0].metadata && (
        <div className={`rounded-xl border-2 border-ink ${
          isFailedStatus(step.status) ? 'bg-red-50' : 
          step.status === 'success' ? 'bg-green-50' : 
          'bg-yellow-50'
        }`}>
          <button
            onClick={() => setShowErrorMessage(!showErrorMessage)}
            className="w-full p-4 text-left transition-colors hover:bg-black/5"
          >
            <div className="flex items-center justify-between">
              <div className="flex items-center gap-2">
                {isFailedStatus(step.status) ? (
                  <XCircle className="w-4 h-4 text-red-600" />
                ) : step.status === 'success' ? (
                  <CheckCircle2 className="w-4 h-4 text-green-600" />
                ) : (
                  <Clock className="w-4 h-4 text-yellow-600" />
                )}
                <h5 className={`text-sm font-semibold ${
                  isFailedStatus(step.status) ? 'text-red-900' : 
                  step.status === 'success' ? 'text-green-900' : 
                  'text-yellow-900'
                }`}>
                  {isFailedStatus(step.status) ? 'Error Message' : 
                   step.status === 'success' ? 'Success Message' : 'Message'}
                </h5>
              </div>
              <ChevronRight className={`w-4 h-4 text-gray-400 transition-transform ${
                showErrorMessage ? 'rotate-90' : ''
              }`} />
            </div>
          </button>
          
          {showErrorMessage && (
            <div className="px-4 pb-4">
              <div className={`text-sm leading-relaxed ${
                isFailedStatus(step.status) ? 'text-red-800' : 
                step.status === 'success' ? 'text-green-800' : 
                'text-yellow-800'
              }`}>
                {(() => {
                  const messageData = step.history[0].metadata;
                  if (!messageData) return null;
                  try {
                    const parsed = JSON.parse(messageData);
                    if (typeof parsed === 'object' && parsed !== null) {
                      if (parsed.message) {
                        return (
                          <div className="space-y-2">
                            <p>{parsed.message}</p>
                            {Object.keys(parsed).length > 1 && (
                              <pre className="text-xs bg-white/50 p-2 rounded border border-current/20 overflow-x-auto font-mono mt-2">
                                {JSON.stringify(parsed, null, 2)}
                              </pre>
                            )}
                          </div>
                        );
                      } else {
                        return (
                          <pre className="text-xs bg-white/50 p-2 rounded border border-current/20 overflow-x-auto font-mono">
                            {JSON.stringify(parsed, null, 2)}
                          </pre>
                        );
                      }
                    } else {
                      return <p>{String(parsed)}</p>;
                    }
                  } catch {
                    return <p>{messageData}</p>;
                  }
                })()}
              </div>
            </div>
          )}
        </div>
      )}

      {/* Rule Checks */}
      {ruleDetails}

      {/* Timestamps */}
      <div className="space-y-3">
        <h5 className="font-bold text-gray-900 flex items-center gap-2">
          <Calendar className="w-4 h-4" />
          Timeline
        </h5>
        <div className="space-y-2 text-sm">
          <div className="flex justify-between">
            <span className="text-gray-600">First Seen:</span>
            <div className="text-right">
              <div className="font-medium">{formatDistanceToNow(new Date(step.firstSeenAt), { addSuffix: true })}</div>
              <div className="text-xs text-gray-500">{formatTimestampMs(step.firstSeenAt)}</div>
            </div>
          </div>
          <div className="flex justify-between">
            <span className="text-gray-600">Last Updated:</span>
            <div className="text-right">
              <div className="font-medium">{formatDistanceToNow(new Date(step.lastUpdatedAt), { addSuffix: true })}</div>
              <div className="text-xs text-gray-500">{formatTimestampMs(step.lastUpdatedAt)}</div>
            </div>
          </div>
        </div>
      </div>

      {/* Actor */}
      {step.actor && (
        <ActorSection actorId={step.actor} actorService={step.actorService} />
      )}

      {/* IDs */}
      <div className="space-y-3">
        <h5 className="font-bold text-gray-900 flex items-center gap-2">
          <Hash className="w-4 h-4" />
          Identifiers
        </h5>
        <div className="space-y-2 text-sm">
          <div>
            <div className="text-gray-600 mb-1">Step ID:</div>
            <div className="relative group">
              <div className="font-mono text-xs bg-gray-100 p-2 pr-10 rounded break-all">
                {step.latestStepID}
              </div>
              <CopyButton text={step.latestStepID} label="Copy step ID" compact />
            </div>
          </div>
          <div>
            <div className="text-gray-600 mb-1">Idempotency Key:</div>
            <div className="relative group">
              <div className="font-mono text-xs bg-gray-100 p-2 pr-10 rounded break-all">
                {step.idempotencyKey}
              </div>
              <CopyButton text={step.idempotencyKey} label="Copy idempotency key" compact />
            </div>
          </div>
        </div>
      </div>

      <PreviousSteps step={step} steps={steps} onOpenStep={onOpenStep} />

      {/* Action Buttons Section */}
      <div className="border-t border-gray-200 pt-6 space-y-0">
        {/* Show Context Data */}
        <button
          onClick={onToggleContext}
          className="w-full py-3 text-left transition-colors group hover:bg-gray-50"
        >
          <div className="flex items-center justify-between">
            <div className="flex items-center gap-2">
              <Code className="w-4 h-4 text-gray-600" />
              <span className="text-sm font-medium text-grey-900">
                {showContext ? 'Hide' : 'Show'} Context Data
              </span>
            </div>
            <ChevronRight className={`w-4 h-4 text-gray-400 transition-transform ${
              showContext ? 'rotate-90' : ''
            }`} />
          </div>
        </button>

        {showContext && step.latestContext && (
          <div className="py-3 space-y-3">
            <div className="border-2 border-ink rounded-md p-3">
              <div className="flex items-center justify-between mb-2">
                <span className="text-xs font-medium text-gray-600">Latest Context</span>
                <CopyButton text={step.latestContext} label="Copy context" compact />
              </div>
              <div className="relative">
                <pre className="text-xs bg-gray-50 p-2 rounded border-2 border-ink overflow-x-auto font-mono">
                  {(() => {
                    try {
                      const parsed = JSON.parse(step.latestContext);
                      const contextObj = typeof parsed === 'string' ? JSON.parse(parsed) : parsed;
                      // Sort keys for consistent display
                      const sortedObj = Object.keys(contextObj)
                        .sort()
                        .reduce((acc, key) => {
                          acc[key] = contextObj[key];
                          return acc;
                        }, {} as Record<string, any>);
                      return JSON.stringify(sortedObj, null, 2);
                    } catch (e) {
                      return step.latestContext;
                    }
                  })()}
                </pre>
              </div>
            </div>
          </div>
        )}

        {showContext && !step.latestContext && (
          <div className="py-3 text-sm text-gray-500 italic">
            No context data available
          </div>
        )}

        {/* View Step History */}
        <div className="border-t border-gray-200">
          <button
            onClick={() => onShowHistory(step)}
            className="w-full py-3 text-left transition-colors group hover:bg-gray-50"
          >
            <div className="flex items-center justify-between">
              <div className="flex items-center gap-2">
                <Clock className="w-4 h-4 text-gray-600" />
                <span className="text-sm font-medium text-grey-900">
                  View Step History
                </span>
              </div>
              <ChevronRight className="w-4 h-4 text-gray-400" />
            </div>
          </button>
        </div>

        {/* View Sub State */}
        {step.subSteps && step.subSteps.length > 0 && onShowSubState && (
          <div className="border-t border-gray-200">
            <button
              onClick={() => onShowSubState(step.subSteps!, step.stepName, step.startedAt)}
              className="w-full py-3 text-left transition-colors group hover:bg-gray-50"
            >
              <div className="flex items-center justify-between">
                <div className="flex items-center gap-2">
                  <Layers className="w-4 h-4 text-gray-600" />
                  <span className="text-sm font-medium text-grey-900">
                    View Sub State
                    {step.subSteps.length > 1 && (
                      <span className="ml-1.5 text-xs text-gray-400">({step.subSteps.length})</span>
                    )}
                  </span>
                </div>
                <ChevronRight className="w-4 h-4 text-gray-400" />
              </div>
            </button>
          </div>
        )}

        {/* View Violation History */}
        {(step.status === 'violated' || failureNotifications.length > 0) && onShowViolations && (
          <div className="border-t border-gray-200">
            <button
              onClick={() => onShowViolations(step)}
              className="w-full py-3 text-left transition-colors group hover:bg-gray-50"
            >
              <div className="flex items-center justify-between">
                <div className="flex items-center gap-2">
                  <ShieldAlert className="w-4 h-4 text-orange-600" />
                  <span className="text-sm font-medium text-grey-900">
                    View Violation History
                  </span>
                </div>
                <ChevronRight className="w-4 h-4 text-gray-400" />
              </div>
            </button>
          </div>
        )}
      </div>
    </div>
  );
}

const severityStyles = {
  critical: { label: 'Critical', badge: 'bg-coral-light', Icon: AlertTriangle },
  warning: { label: 'Warning', badge: 'bg-sun-light', Icon: AlertTriangle },
  info: { label: 'Info', badge: 'bg-cloud-light', Icon: Info },
};
type Severity = keyof typeof severityStyles;

function getSeverity(result: ValidationResultInfo): Severity {
  if (result.hasCriticalViolation || result.criticalCount > 0) return 'critical';
  if (result.warningCount > 0) return 'warning';
  return 'info';
}

function ValidationIssues({ results }: { results: ValidationResultInfo[] }) {
  const [expanded, setExpanded] = useState(true);
  const [filter, setFilter] = useState('all');
  const counts = { critical: 0, warning: 0, info: 0 };
  for (const result of results) counts[getSeverity(result)] += result.validations.length || 1;
  const total = counts.critical + counts.warning + counts.info;
  const options = (Object.keys(counts) as Severity[]).filter(level => counts[level] > 0);
  const activeFilter = options.length > 1 && options.some(level => level === filter) ? filter : 'all';
  const visible = activeFilter === 'all' ? results : results.filter(result => getSeverity(result) === activeFilter);

  return (
    <div className="rounded-xl border-2 border-ink bg-red-50/70 p-3">
      <div className="flex flex-wrap items-center gap-x-3">
        <button
          type="button"
          aria-expanded={expanded}
          onClick={() => setExpanded(!expanded)}
          className="flex flex-auto items-center gap-2 py-1 text-left text-sm font-extrabold text-ink hover:opacity-80"
        >
          <ShieldAlert className="h-4 w-4 text-orange-700" />
          Validation Issues ({total})
          <ChevronRight className={`ml-auto h-4 w-4 text-gray-500 transition-transform ${expanded ? 'rotate-90' : ''}`} />
        </button>
        {expanded && options.length > 1 && (
          <select
            aria-label="Filter validation issues by severity"
            value={activeFilter}
            onChange={event => setFilter(event.target.value)}
            className="my-1.5 ml-auto rounded-md border-2 border-ink bg-white px-2 py-1 text-sm font-semibold text-ink focus:outline-none focus:ring-[3px] focus:ring-cloud-dark"
          >
            <option value="all">All ({total})</option>
            {options.map(level => (
              <option key={level} value={level}>{severityStyles[level].label} ({counts[level]})</option>
            ))}
          </select>
        )}
      </div>
      {expanded && (
        <div className="mt-2 space-y-2">
          {visible.map(result => {
            const { label, badge, Icon } = severityStyles[getSeverity(result)];
            return (
              <div key={result.validationId} className="space-y-2 rounded-lg border-2 border-ink bg-white p-3 text-sm text-ink [overflow-wrap:anywhere]">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className={`inline-flex items-center gap-1.5 rounded-full px-2.5 py-1 text-xs font-bold ring-1 ring-inset ring-ink ${badge}`}>
                    <Icon className="h-3.5 w-3.5" />
                    {label}
                  </span>
                  <time dateTime={result.timestamp} className="text-xs text-gray-500">
                    {formatDistanceToNow(new Date(result.timestamp), { addSuffix: true })}
                  </time>
                </div>
                {result.validations.length === 0 && (
                  <p>{result.message || `Validation completed (${result.overallStatus})`}</p>
                )}
                {result.validations.map((issue, index) => (
                  <div key={index} className="space-y-1 text-xs text-gray-600">
                    <p className="text-sm text-ink">{issue.message}</p>
                    {issue.field && <div>Field: <code>{issue.field}</code></div>}
                    {issue.expected && <div>Expected: <code>{issue.expected}</code></div>}
                    {issue.actual && <div>Actual: <code>{issue.actual}</code></div>}
                  </div>
                ))}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}

const notificationSeverityBadge: Record<string, string> = {
  critical: 'bg-coral-light',
  major: 'bg-peach',
  warning: 'bg-sun-light',
  minor: 'bg-sun-light',
  info: 'bg-cloud-light',
};

function StepFailureNotifications({
  notifications,
  onNotificationClick,
}: {
  notifications: ThreadNotification[];
  onNotificationClick?: (notification: ThreadNotification) => void;
}) {
  return (
    <div className="space-y-2">
      {notifications.map(notification => {
        const sev = (notification.severity ?? 'info').toLowerCase();
        const badge = notificationSeverityBadge[sev] ?? 'bg-cloud-light';
        const isCriticalOrMajor = sev === 'critical' || sev === 'major' || notification.stepStatus === 'failed' || notification.stepStatus === 'error';
        const content = (
          <>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span className={`inline-flex items-center gap-1.5 rounded-full px-2.5 py-0.5 text-xs font-extrabold uppercase ring-1 ring-inset ring-ink ${badge}`}>
                <AlertTriangle className="h-3.5 w-3.5" />
                {notification.severity || notification.violationType || 'Failure'}
              </span>
              {notification.timestamp && (
                <time dateTime={notification.timestamp} className="text-xs text-gray-500">
                  {formatDistanceToNow(new Date(notification.timestamp), { addSuffix: true })}
                </time>
              )}
            </div>
            <p className="mt-2 text-sm font-medium text-ink [overflow-wrap:anywhere]">{notification.message}</p>
          </>
        );
        const cardClass = `block w-full rounded-xl border-2 border-ink p-3 text-left text-ink shadow-sm transition-colors ${
          isCriticalOrMajor ? 'bg-red-50' : 'bg-amber-50'
        }`;
        return onNotificationClick ? (
          <button
            key={notification.notificationId}
            type="button"
            onClick={() => onNotificationClick(notification)}
            className={`${cardClass} hover:bg-red-100/70`}
          >
            {content}
          </button>
        ) : (
          <div key={notification.notificationId} className={cardClass}>
            {content}
          </div>
        );
      })}
    </div>
  );
}
