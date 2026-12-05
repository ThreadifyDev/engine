import type { TeamRef } from '~/lib/graphql';

export function TeamChip({ team, compact = false }: { team: TeamRef; compact?: boolean }) {
  const size = compact ? 'px-2 py-0.5 text-[11px]' : 'px-2.5 py-0.5 text-xs';
  if (team.deleted) {
    return (
      <span
        title={`Deleted team (${team.name}) — visible to admins only`}
        className={`inline-flex items-center gap-1 rounded-full border border-dashed border-stone-400 bg-stone-100 font-medium text-stone-500 ${size}`}
      >
        <span>{team.name}</span>
        <span className="text-[10px] uppercase tracking-wide text-stone-400">deleted</span>
      </span>
    );
  }
  return (
    <span
      className={`inline-flex items-center gap-1 rounded-full border border-ink/25 bg-mint/30 font-medium text-stone-800 ${size}`}
    >
      <span>{team.name}</span>
    </span>
  );
}
