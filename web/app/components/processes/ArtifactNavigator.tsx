import { BookOpen, Braces, Cable, Contact } from 'lucide-react';
import { artifactDisplayName, artifactFilename, type ProcessArtifact } from '~/lib/process-design';

const icons = { rulebook: BookOpen, job: Braces, profile: Contact, webhook: Cable };

export default function ArtifactNavigator({ artifacts, selectedId, onSelect }: {
  artifacts: ProcessArtifact[];
  selectedId?: string;
  onSelect: (id: string) => void;
}) {
  const large = artifacts.length > 4;
  return <nav aria-label="Generated files" className="min-w-0">
    <div className="mb-2 flex items-center justify-between gap-3 px-1 text-xs text-stone-600">
      <h2 className="font-sans font-bold">Generated files</h2>
      <span>{artifacts.length} {artifacts.length === 1 ? 'draft' : 'drafts'}</span>
    </div>
    {large && <select aria-label="Choose a generated file" value={selectedId} onChange={event => onSelect(event.target.value)}
      className="process-file-select w-full rounded-xl border-2 border-ink bg-white p-3 text-sm font-bold">
      {artifacts.map(item => <option key={item.id} value={item.id}>{artifactDisplayName(item)} · {item.kind}</option>)}
    </select>}
    <ol className={`process-file-list ${large ? 'hidden' : 'grid'} gap-2`}>
      {artifacts.map(item => {
        const selected = selectedId === item.id;
        const Icon = icons[item.kind];
        return <li key={item.id} className="min-w-0">
          <button type="button" onClick={() => onSelect(item.id)}
            aria-current={selected ? 'true' : undefined} title={artifactFilename(item)}
            className={`flex h-full w-full items-start gap-2 rounded-xl border-2 p-3 text-left transition-colors focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark ${selected ? 'border-ink bg-cloud-light text-ink shadow-sm' : 'border-stone-200 bg-white text-stone-700 hover:border-stone-400'}`}>
            <Icon aria-hidden="true" className="mt-0.5 h-4 w-4 shrink-0" />
            <span className="min-w-0 [overflow-wrap:anywhere]">
              <span className="block text-sm font-extrabold leading-5">{artifactDisplayName(item)}</span>
              <span className="mt-1 block text-[11px] leading-4 text-stone-600"><span className="capitalize">{item.kind}</span>{item.area ? ` · ${item.area}` : ''}</span>
            </span>
          </button>
        </li>;
      })}
    </ol>
  </nav>;
}
