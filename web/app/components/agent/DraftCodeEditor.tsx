import { useEffect, useRef, useState } from 'react';
import { Loader2, WrapText } from 'lucide-react';
import RulebookEditor from '../RulebookEditor';
import { formatDraft } from './format-draft';

export default function DraftCodeEditor({ source, onChange, label }: { source: string; onChange: (value: string) => void; label: string }) {
  const [wrap, setWrap] = useState(false);
  const [formatting, setFormatting] = useState(false);
  const [error, setError] = useState('');
  const latest = useRef(source);
  const mounted = useRef(true);
  latest.current = source;
  useEffect(() => { mounted.current = true; return () => { mounted.current = false; }; }, []);
  const format = async () => {
    const candidate = source;
    setFormatting(true); setError('');
    try {
      const formatted = await formatDraft(candidate);
      // Loading the formatter must not overwrite edits made while it downloads.
      if (mounted.current && latest.current === candidate) onChange(formatted);
    } catch (cause) {
      if (mounted.current && latest.current === candidate) setError(cause instanceof Error ? cause.message : 'Could not format this source.');
    } finally { if (mounted.current) setFormatting(false); }
  };
  const control = 'inline-flex items-center gap-1 rounded px-2 py-1 text-[10px] font-medium focus-visible:outline focus-visible:outline-2 focus-visible:outline-cloud-dark';
  return <div className="overflow-hidden rounded-lg border border-slate-200">
    <div className="flex items-center gap-1 border-b border-slate-100 bg-slate-50 px-2 py-1.5">
      <span className="mr-auto pl-1 text-[10px] font-medium text-slate-500">TypeScript</span>
      <button type="button" onClick={() => setWrap(!wrap)} aria-pressed={wrap} aria-label="Wrap code lines" className={`${control} ${wrap ? 'bg-slate-200 text-slate-800' : 'text-slate-500 hover:bg-slate-100'}`}><WrapText className="h-3 w-3" />Wrap</button>
      <button type="button" disabled={formatting} onClick={format} className={`${control} text-slate-600 hover:bg-slate-100 disabled:opacity-50`}>{formatting && <Loader2 className="h-3 w-3 animate-spin" />}{formatting ? 'Formatting…' : 'Format'}</button>
    </div>
    <RulebookEditor value={source} onChange={value => { onChange(value); setError(''); }} ariaLabel={label} appearance="chat" height="280px" wrapLines={wrap} />
    {error && <p role="alert" className="max-h-24 overflow-auto whitespace-pre-wrap border-t border-slate-100 px-3 py-2 font-mono text-[10px] text-red-700">{error}</p>}
  </div>;
}
