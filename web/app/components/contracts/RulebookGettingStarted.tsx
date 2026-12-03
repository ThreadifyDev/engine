import { useId, useState } from 'react';
import { Link } from 'react-router';
import { ChevronDown, Code2, Route, Terminal } from 'lucide-react';
import RulebookCliGuide from './RulebookCliGuide';

export default function RulebookGettingStarted({ onWriteCode, hasDraft }: { onWriteCode: () => void; hasDraft: boolean }) {
  const [showCliGuide, setShowCliGuide] = useState(false);
  const guideId = useId();
  return (
    <div className="p-5 sm:p-6">
      <h3 className="text-xl font-semibold text-ink">Create your first rulebook</h3>
      <div className="mt-5 grid items-start gap-4 lg:grid-cols-3">
        <section className="flex min-w-0 flex-col items-start rounded-xl border-2 border-ink bg-cream p-5">
          <h3 className="flex items-center gap-2 text-base font-semibold text-ink"><Terminal className="h-5 w-5" />Use the CLI</h3>
          <p className="mt-2 mb-4 text-sm leading-6 text-stone-600 lg:min-h-12">Create an empty foundation in your repo.</p>
          <button type="button" onClick={() => setShowCliGuide(value => !value)} aria-expanded={showCliGuide} aria-controls={guideId}
            className="mt-auto inline-flex items-center gap-2 rounded-lg border-2 border-ink bg-white px-4 py-2.5 text-sm font-extrabold text-ink shadow-sm press focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark"><ChevronDown className={`h-4 w-4 transition-transform ${showCliGuide ? 'rotate-180' : ''}`} />{showCliGuide ? 'Hide CLI steps' : 'Show CLI steps'}</button>
          <div id={guideId} hidden={!showCliGuide} className="mt-4 w-full">
            {showCliGuide && <RulebookCliGuide embedded />}
          </div>
        </section>
        <section className="flex flex-col items-start rounded-xl border-2 border-ink bg-white p-5">
          <h3 className="flex items-center gap-2 text-base font-semibold text-ink"><Code2 className="h-5 w-5" />Write in the browser</h3>
          <p className="mt-2 mb-4 text-sm leading-6 text-stone-600 lg:min-h-12">Draft from scratch or an example, then upload with the CLI.</p>
          <button type="button" onClick={onWriteCode} className="mt-auto inline-flex items-center gap-2 rounded-lg border-[2.5px] border-ink bg-pitch px-4 py-2.5 text-sm font-extrabold text-ink shadow-sm press focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark"><Code2 className="h-4 w-4" />{hasDraft ? 'Continue draft' : 'Write code'}</button>
        </section>
        <section className="flex flex-col items-start rounded-xl border-2 border-ink bg-white p-5">
          <h3 className="flex items-center gap-2 text-base font-semibold text-ink"><Route className="h-5 w-5" />Use existing threads</h3>
          <p className="mt-2 mb-4 text-sm leading-6 text-stone-600 lg:min-h-12">Turn recorded steps into a rulebook draft.</p>
          <Link to="/u/rulebooks/generate" className="mt-auto inline-flex items-center gap-2 rounded-lg border-2 border-ink bg-white px-4 py-2.5 text-sm font-extrabold text-ink shadow-sm press focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark"><Route className="h-4 w-4" />Generate from threads</Link>
        </section>
      </div>
    </div>
  );
}
