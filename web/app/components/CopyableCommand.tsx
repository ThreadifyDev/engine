import { useEffect, useState } from 'react';
import { Check, Copy } from 'lucide-react';
import Alert from './Alert';

/** The command-and-copy control shared with the onboarding quickstart. */
export default function CopyableCommand({ command, compact = false }: { command: string; compact?: boolean }) {
  const [copied, setCopied] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    if (!copied) return;
    const timer = window.setTimeout(() => setCopied(false), 2000);
    return () => window.clearTimeout(timer);
  }, [copied]);

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(command);
      setCopied(true);
      setError('');
    } catch {
      setError('Select the command and copy it manually.');
    }
  };

  return (
    <div className="mt-3">
      <div className={`flex gap-2.5 ${compact ? 'flex-col items-start' : 'flex-col sm:flex-row sm:items-stretch'}`}>
        <code className={`min-w-0 whitespace-pre-wrap [overflow-wrap:anywhere] rounded-lg border-2 border-ink bg-ink px-4 py-2.5 font-mono text-stone-100 ${compact ? 'w-full text-xs leading-6' : 'flex flex-1 items-center text-sm'}`}>{command}</code>
        <button type="button" onClick={copy} aria-label={copied ? 'Command copied' : 'Copy command'}
          className="inline-flex shrink-0 items-center justify-center gap-1.5 whitespace-nowrap rounded-lg border-2 border-ink bg-white px-4 py-2.5 text-sm font-extrabold text-ink shadow-sm transition hover:bg-stone-50 hover:text-stone-950 press focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cloud-dark">
          {copied ? <><Check className="h-4 w-4 text-emerald-600" />Copied</> : <><Copy className="h-4 w-4 text-stone-500" />Copy</>}
        </button>
      </div>
      {error && <div role="alert"><Alert type="error" message={error} className="mt-3" /></div>}
    </div>
  );
}
