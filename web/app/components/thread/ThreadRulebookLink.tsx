import type { ReactNode } from 'react';
import { ExternalLink } from 'lucide-react';
import { rulebookLink } from '~/components/rulebooks/rulebook';
import type { Thread } from '~/lib/graphql';

export function ThreadRulebookLink({ name, version, rule, thread, children, className }: {
  name: string;
  version?: number;
  rule?: string;
  thread?: Pick<Thread, 'rulebookName' | 'rulebookVersion' | 'rulebookId'>;
  children?: ReactNode;
  className?: string;
}) {
  // An imported rulebook has its own ID and version, independent of the root.
  const root = thread?.rulebookName === name ? thread : undefined;
  const pinned = version || root?.rulebookVersion;
  const ruleQuery = rule ? `?tab=source&rule=${encodeURIComponent(rule)}` : '';
  const href = root?.rulebookId && pinned
    ? `/u/rulebooks/${encodeURIComponent(root.rulebookId)}/versions/${pinned}${ruleQuery}`
    : rulebookLink(name, pinned, rule);
  return (
    <a href={href} target="_blank" rel="noopener noreferrer"
      className={className ?? 'inline-flex max-w-full items-center gap-1 font-bold text-ink underline decoration-stone-400 underline-offset-2 hover:decoration-ink'}>
      {children ?? <span className="min-w-0 [overflow-wrap:anywhere]">{name}{pinned ? ` v${pinned}` : ''}</span>}
      <ExternalLink aria-hidden="true" className="h-3.5 w-3.5 shrink-0" />
      <span className="sr-only"> (opens in a new tab)</span>
    </a>
  );
}
