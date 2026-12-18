import { formatDistanceToNow } from 'date-fns';
import {
  XCircle,
  AlertTriangle,
  Info,
  Hash,
} from 'lucide-react';
import type { ComparisonRulebookInfo, Thread, ThreadNotification } from '~/lib/graphql';
import { ThreadRulebookLink } from './ThreadRulebookLink';

function parseDetails(details: unknown): unknown {
  if (typeof details !== 'string') return details;
  try {
    return JSON.parse(details);
  } catch {
    return details;
  }
}

function record(value: unknown): Record<string, unknown> {
  return value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : {};
}

// A single notification may bundle violations from several imported rulebooks.
function violationBooks(fields: Record<string, unknown>, books: ComparisonRulebookInfo[]) {
  const sources: Record<string, unknown>[] = Array.isArray(fields.violations)
    ? fields.violations.map(item => {
      const obj = record(item);
      const det = record(obj.details);
      return { ...det, rule: det.rule ?? obj.rule };
    })
    : [];
  const links = new Map<string, { name: string; version?: number; rule?: string }>();
  for (const entry of sources.length ? sources : [fields]) {
    const source = typeof entry.sourceRulebook === 'string' && entry.sourceRulebook.trim();
    const name = source || entry.rulebook || fields.rulebook;
    if (typeof name !== 'string' || !name.trim()) continue;
    const version = Number(source ? entry.sourceVersion : entry.rulebookVersion);
    const pinned = Number.isSafeInteger(version) && version > 0
      ? version : books.find(book => book.name === name)?.version;
    const rawRule = typeof entry.rule === 'string' ? entry.rule.trim() : '';
    const rule = rawRule || undefined;
    const key = rule ? `${name}@${pinned}#${rule}` : `${name}@${pinned}`;
    links.set(key, { name, version: pinned, rule });
  }
  return links;
}

export function NotificationDetailView({ notification, thread, rulebooks }: {
  notification: ThreadNotification;
  thread: Thread;
  rulebooks?: ComparisonRulebookInfo[];
}) {
  const details = parseDetails(notification.details);
  const fields = record(details);
  const books = violationBooks(fields, rulebooks ?? []);
  const additional = books.size
    ? Object.fromEntries(Object.entries(fields).filter(([key]) => !['rulebook', 'rulebookVersion', 'sourceRulebook', 'sourceVersion'].includes(key)))
    : details;
  const getSeverityConfig = () => {
    switch (notification.severity) {
      case 'critical':
        return {
          bg: 'bg-red-50',
          border: 'border-ink',
          icon: <XCircle className="w-5 h-5 text-red-600" />,
          badge: 'bg-red-200 text-ink ring-2 ring-inset ring-ink',
        };
      case 'warning':
        return {
          bg: 'bg-yellow-50',
          border: 'border-ink',
          icon: <AlertTriangle className="w-5 h-5 text-yellow-600" />,
          badge: 'bg-yellow-200 text-ink ring-2 ring-inset ring-ink',
        };
      default:
        return {
          bg: 'bg-blue-50',
          border: 'border-ink',
          icon: <Info className="w-5 h-5 text-blue-600" />,
          badge: 'bg-blue-200 text-ink ring-2 ring-inset ring-ink',
        };
    }
  };
  const config = getSeverityConfig();

  return (
    <div className="space-y-6">
      {/* Header */}
      <div className={`${config.bg} border-2 ${config.border} rounded-xl p-4 shadow-sm`}>
        <div className="flex items-center gap-2 mb-3">
          <h2 className="text-lg font-semibold text-gray-900">{notification.stepName}</h2>
          <div className="flex-shrink-0">
            {config.icon}
          </div>
          <span className={`inline-block px-2 py-1 rounded-full text-xs font-medium ${config.badge}`}>
            {notification.severity?.toUpperCase()}
          </span>
        </div>
        <p className="text-sm text-gray-700">{notification.message}</p>
      </div>

      {/* Metadata */}
      <div className="space-y-4">
        <div>
          <h3 className="text-sm font-semibold text-gray-900 mb-3">Notification Details</h3>
          <div className="space-y-2">
            {books.size > 0 && (
              <div className="flex items-start justify-between gap-3 border-b border-gray-100 py-2 text-sm">
                <span className="text-gray-600">{books.size === 1 ? 'Rulebook' : 'Rulebooks'}</span>
                <div className="flex min-w-0 flex-col items-end gap-2">
                  {Array.from(books, ([key, book]) => <ThreadRulebookLink key={key} {...book} thread={thread} />)}
                </div>
              </div>
            )}
            <div className="flex justify-between py-2 border-b border-gray-100">
              <span className="text-sm text-gray-600">Source</span>
              <span className="text-sm font-medium text-gray-900 capitalize">{notification.source}</span>
            </div>
            <div className="flex justify-between py-2 border-b border-gray-100">
              <span className="text-sm text-gray-600">Type</span>
              <span className="text-sm font-medium text-gray-900">{notification.notificationType}</span>
            </div>
            {notification.stepStatus && (
              <div className="flex justify-between py-2 border-b border-gray-100">
                <span className="text-sm text-gray-600">Step Status</span>
                <span className="text-sm font-medium text-gray-900 capitalize">{notification.stepStatus}</span>
              </div>
            )}
            {notification.validationStatus && (
              <div className="flex justify-between py-2 border-b border-gray-100">
                <span className="text-sm text-gray-600">Validation Status</span>
                <span className="text-sm font-medium text-gray-900 capitalize">{notification.validationStatus}</span>
              </div>
            )}
            {notification.violationType && (
              <div className="flex justify-between py-2 border-b border-gray-100">
                <span className="text-sm text-gray-600">Violation Type</span>
                <span className="text-sm font-medium text-gray-900">{notification.violationType.replace(/_/g, ' ')}</span>
              </div>
            )}
            <div className="flex justify-between py-2 border-b border-gray-100">
              <span className="text-sm text-gray-600">Timestamp</span>
              <span className="text-sm font-medium text-gray-900">
                {formatDistanceToNow(new Date(notification.timestamp), { addSuffix: true })}
              </span>
            </div>
          </div>
        </div>

        {/* Additional Details */}
        {additional != null && Object.keys(additional).length > 0 && (
          <div>
            <h3 className="text-sm font-semibold text-gray-900 mb-3">Additional Details</h3>
            <div className="bg-gray-50 border-2 border-ink rounded-lg p-4">
              <pre className="text-xs text-gray-700 overflow-x-auto whitespace-pre-wrap font-mono">
                {JSON.stringify(additional, null, 2)}
              </pre>
            </div>
          </div>
        )}

        {/* IDs */}
        <div>
          <div className="flex items-center gap-2 mb-4">
            <Hash className="w-4 h-4 text-gray-700" />
            <h3 className="text-sm font-semibold text-gray-900">Identifiers</h3>
          </div>
          
          <div className="space-y-3">
            <div>
              <div className="text-xs text-gray-600 mb-1">Notification ID:</div>
              <div className="bg-gray-50 border-2 border-ink rounded px-3 py-2 text-sm font-mono text-gray-900">
                {notification.notificationId}
              </div>
            </div>
            <div>
              <div className="text-xs text-gray-600 mb-1">Step ID:</div>
              <div className="bg-gray-50 border-2 border-ink rounded px-3 py-2 text-sm font-mono text-gray-900">
                {notification.stepId}
              </div>
            </div>
            {notification.idempotencyKey && (
              <div>
                <div className="text-xs text-gray-600 mb-1">Idempotency Key:</div>
                <div className="bg-gray-50 border-2 border-ink rounded px-3 py-2 text-sm font-mono text-gray-900">
                  {notification.idempotencyKey}
                </div>
              </div>
            )}
          </div>
        </div>
      </div>
    </div>
  );
}
