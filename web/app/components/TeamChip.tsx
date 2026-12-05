import type { TeamRef } from '~/lib/graphql';

export function TeamChip({ team, compact = false }: { team: TeamRef; compact?: boolean }) {
  const size = compact ? 'px-2 py-0.5 text-[11px]' : 'px-2.5 py-0.5 text-xs';
  if (team.deleted) {
    return (
      <span
        title={`Deleted team (${team.name}) — visible to admins only`}
        className={`inline-flex items-center gap-1 rounded-full border-2 border-dashed border-ink/40 bg-stone-100 font-semibold text-stone-500 ${size}`}
      >
        <span>{team.name}</span>
        <span className="text-[10px] uppercase tracking-wide text-stone-400">deleted</span>
      </span>
    );
  }
  return (
    <span
      className={`inline-flex items-center gap-1 rounded-full bg-mint font-semibold text-ink ring-2 ring-inset ring-ink ${size}`}
    >
      <span>{team.name}</span>
    </span>
  );
}
