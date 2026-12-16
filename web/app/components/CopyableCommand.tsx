import { useState } from 'react';
import Alert from './Alert';
import CopyButton from './CopyButton';

/** The command-and-copy control shared with the onboarding quickstart. */
export default function CopyableCommand({ command, compact = false }: { command: string; compact?: boolean }) {
  const [failed, setFailed] = useState(false);

  return (
    <div className="mt-3">
      <div className="flex items-start gap-1 rounded-lg bg-ink p-1.5 pl-3">
        <code className={`min-w-0 flex-1 whitespace-pre-wrap py-1.5 font-mono leading-6 text-stone-100 [overflow-wrap:anywhere] ${compact ? 'text-xs' : 'text-sm'}`}>{command}</code>
        <CopyButton text={command} label="Copy command" dark onCopyResult={success => setFailed(!success)} />
      </div>
      {failed && <div role="alert"><Alert type="error" message="Select the command and copy it manually." className="mt-3" /></div>}
    </div>
  );
}
