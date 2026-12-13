import { useEffect, useId, useState } from 'react';
import type { ProcessArtifact, ProcessUnderstanding } from '~/lib/process-design';
import RulebookEditor from '../RulebookEditor';
import { TabBar } from '../TabBar';
import { previewDraft, type DraftPreview } from '../agent/chat-cards';
import RuleList from '../rulebooks/RuleList';
import ArtifactDetails from './ArtifactDetails';

type View = 'rules' | 'source' | 'details';
type Rulebook = Extract<DraftPreview, { kind: 'rulebook' }>;

export default function ArtifactReview({ artifact, understanding, locked, onChange }: {
  artifact: ProcessArtifact;
  understanding?: ProcessUnderstanding;
  locked: boolean;
  onChange: (source: string) => void;
}) {
  const panelId = useId();
  const isRulebook = artifact.kind === 'rulebook';
  const [view, setView] = useState<View>(isRulebook ? 'rules' : 'source');
  const [preview, setPreview] = useState<{ source: string; book?: Rulebook; error?: string }>();
  const source = artifact.source;
  const current = preview?.source === source ? preview : undefined;

  // Compile only the file being read. Edits live in the process editor and
  // invalidate this preview, even if the user hasn't saved the draft yet.
  useEffect(() => {
    if (view !== 'rules' || current?.book) return;
    const controller = new AbortController();
    previewDraft('rulebook', source, controller.signal).then(book => {
      if (controller.signal.aborted) return;
      if (book.kind !== 'rulebook') throw new Error('The Engine did not return a rulebook.');
      setPreview({ source, book });
    }).catch(error => {
      if (!controller.signal.aborted) setPreview({ source, error: error.message || 'Could not preview these rules.' });
    });
    return () => controller.abort();
  }, [source, view, current?.book]);

  const rules = current?.book?.rules ?? [];
  const items: { value: View; label: string }[] = [
    { value: 'source', label: 'Source' },
    { value: 'details', label: 'Details' },
  ];
  if (isRulebook) items.unshift({ value: 'rules', label: current?.book ? `Rules (${rules.length})` : 'Rules' });

  return <>
    <TabBar label="File views" panelId={panelId} items={items} value={view} onChange={setView}
      surface={false} subtle className="border-b border-stone-200 px-3" />
    <div id={panelId} role="tabpanel" aria-label={items.find(item => item.value === view)?.label}>
      {view === 'rules' && (current?.error
        ? <div role="alert" className="space-y-2 break-words p-5 text-sm text-red-800">
          <p>{current.error}</p>
          <button type="button" className="font-bold underline" onClick={() => setView('source')}>View source</button>
        </div>
        : !current?.book ? <p role="status" className="p-5 text-sm text-stone-600">Reading rules…</p>
        : rules.length ? <RuleList rules={rules} expandable />
        : <p className="p-5 text-sm text-stone-600">This file has no local rules.</p>)}
      {view === 'details' && <div className="p-4"><ArtifactDetails artifact={artifact} understanding={understanding} /></div>}
      {view === 'source' && <RulebookEditor appearance="soft" ariaLabel={`${artifact.kind} source for ${artifact.name}`}
        value={source} readOnly={locked} onChange={onChange} height="480px" />}
    </div>
  </>;
}
