import { formatDistanceToNow } from 'date-fns';
import { CalendarPlus, Clock3, Fingerprint, type LucideIcon } from 'lucide-react';
import type { EntityProfile } from '~/lib/api';
import CopyButton from '~/components/CopyButton';

const relative = (iso?: string) => {
  const date = iso ? new Date(iso) : null;
  return date && Number.isFinite(date.getTime()) ? { absolute: date.toLocaleString(), ago: formatDistanceToNow(date, { addSuffix: true }) } : null;
};

/** Compact identity tiles for the profile view's "details" block. */
export default function ProfileDetailsBlock({ profile }: { profile: EntityProfile }) {
  const tiles: { label: string; icon: LucideIcon; iso?: string }[] = [
    { label: 'First observed', icon: CalendarPlus, iso: profile.createdAt },
    { label: 'Last active', icon: Clock3, iso: profile.lastActiveAt },
  ];
  return <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
    <div className="min-w-0 rounded-xl border-2 border-ink/10 bg-stone-50 p-3 sm:col-span-2 lg:col-span-1">
      <p className="flex items-center gap-1.5 text-[11px] font-bold uppercase tracking-wide text-stone-500"><Fingerprint className="h-3.5 w-3.5" aria-hidden="true" />Record ID</p>
      <div className="mt-1.5 flex items-center gap-1">
        <code className="min-w-0 flex-1 truncate font-mono text-xs text-ink" title={profile.id}>{profile.id}</code>
        <CopyButton text={profile.id} label="Copy record ID" compact />
      </div>
    </div>
    {tiles.map(({ label, icon: Icon, iso }) => { const time = relative(iso); return <div key={label} className="min-w-0 rounded-xl border-2 border-ink/10 bg-stone-50 p-3" title={time?.absolute}>
      <p className="flex items-center gap-1.5 text-[11px] font-bold uppercase tracking-wide text-stone-500"><Icon className="h-3.5 w-3.5" aria-hidden="true" />{label}</p>
      <p className="mt-1.5 text-sm font-bold text-ink first-letter:uppercase">{time?.ago ?? '—'}</p>
      {time && <p className="mt-0.5 truncate text-[11px] text-stone-400">{time.absolute}</p>}
    </div>; })}
  </div>;
}
