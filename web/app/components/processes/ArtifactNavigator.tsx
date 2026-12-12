import { artifactDisplayName, artifactFilename, type ProcessArtifact } from '~/lib/process-design';

export default function ArtifactNavigator({ artifacts, selectedId, onSelect }: {
  artifacts: ProcessArtifact[];
  selectedId?: string;
  onSelect: (id: string) => void;
}) {
  return <nav aria-label="Generated files" className="min-w-0">
    <div className="mb-2 flex items-center justify-between gap-3 px-1">
      <h2 className="font-sans text-xs font-bold text-stone-600">Resources</h2>
      <span className="text-xs text-stone-500">{artifacts.length} drafts</span>
    </div>
    <ol className="scrollbar-hide flex gap-1.5 overflow-x-auto overscroll-x-contain p-1 lg:flex-col lg:overflow-visible">
      {artifacts.map((item, index) => {
        const selected = selectedId === item.id;
        return <li key={item.id} className="shrink-0 lg:min-w-0">
          <button type="button" onClick={() => onSelect(item.id)}
            aria-label={`${index + 1}. ${artifactDisplayName(item)}, ${item.kind}${item.area ? `, ${item.area}` : ''}`}
            aria-current={selected ? 'true' : undefined} title={artifactFilename(item)}
            className={`group flex min-h-12 min-w-12 items-center justify-center gap-3 rounded-full p-0.5 text-left transition-colors focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark lg:w-full lg:justify-start lg:rounded-xl lg:p-2 ${selected ? 'lg:bg-cloud-light' : 'lg:hover:bg-white'}`}>
            <span aria-hidden="true" className={`flex h-11 w-11 shrink-0 items-center justify-center rounded-full border-2 text-sm font-bold tabular-nums transition-colors ${selected ? 'border-ink bg-ink text-white' : 'border-stone-200 bg-white text-stone-600 group-hover:border-stone-400 group-hover:text-ink'}`}>{index + 1}</span>
            <span className="hidden min-w-0 flex-1 lg:block">
              <span className={`block text-sm font-bold leading-5 [overflow-wrap:anywhere] ${selected ? 'text-ink' : 'text-stone-700'}`}>{artifactDisplayName(item)}</span>
              <span className="mt-1 block text-xs leading-4 text-stone-500 [overflow-wrap:anywhere]"><span className="capitalize">{item.kind}</span>{item.area ? ` · ${item.area}` : ''}</span>
            </span>
          </button>
        </li>;
      })}
    </ol>
    <p className="mt-1 px-1 text-xs text-stone-500 lg:hidden">Choose a number to review a resource. Swipe for more.</p>
  </nav>;
}
