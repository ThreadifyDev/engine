import { useEffect, useState } from 'react';
import { Link } from 'react-router';
import { ChevronRight } from 'lucide-react';
import { canContinueIntake } from '~/lib/process-intake';
import { processDesignAPI, processResume, type ProcessDesign } from '~/lib/process-design';

export default function SavedProcesses({ onSelect, onResume }: { onSelect?: () => void; onResume?: (id: string) => void }) {
  const [items, setItems] = useState<ProcessDesign[]>();
  const [error, setError] = useState('');
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    setError('');
    processDesignAPI.list(signal).then(result => {
      if (!signal.aborted) setItems(result.items ?? []);
    }).catch(error => {
      if (!signal.aborted) setError(error instanceof Error ? error.message : 'Could not load saved drafts.');
    });
    return () => controller.abort();
  }, [attempt]);

  return <section aria-label="Saved processes" className="text-xs">
    <h3 className="mb-2 font-sans text-xs font-extrabold text-stone-600">Resume a process</h3>
    {error ? <p role="alert">{error} <button type="button" className="font-bold underline" onClick={() => setAttempt(n => n + 1)}>Try again</button></p>
      : !items ? <p role="status">Loading saved drafts…</p>
      : !items.length ? <p className="text-stone-500">Your saved drafts will appear here, even in a new chat.</p>
      : <ul className="divide-y divide-stone-200 rounded-xl border border-ink/15 bg-white">
        {items.map(item => <li key={item.id}>
          <Link to={`/u/processes/${encodeURIComponent(item.id)}`} onClick={event => {
            if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
            if (onResume && canContinueIntake(item)) {
              event.preventDefault();
              onResume(item.id);
            } else onSelect?.();
          }} className="flex items-center gap-2 rounded-xl px-3.5 py-3 hover:bg-cloud-light focus-visible:outline-cloud-dark">
            <span className="min-w-0 flex-1">
              <span className="block break-words font-extrabold leading-5 text-ink">{item.title}</span>
              <span className="mt-0.5 block text-stone-500">{onResume && canContinueIntake(item) ? 'Continue conversation' : processResume(item).label}</span>
            </span>
            <ChevronRight className="h-4 w-4 shrink-0 text-stone-500" aria-hidden="true" />
          </Link>
        </li>)}
      </ul>}
  </section>;
}
