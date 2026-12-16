import { useState } from 'react';
import CopyButton from './CopyButton';

export default function CopyableApiKey({ apiKey }: { apiKey: string }) {
  const [failed, setFailed] = useState(false);
  return (
    <>
      <div className="mt-4 flex items-center gap-1 rounded-lg border-2 border-ink bg-white p-1.5 pl-3">
        <code className="min-w-0 flex-1 select-all break-all font-mono text-sm text-ink">{apiKey}</code>
        <CopyButton text={apiKey} label="Copy API key" onCopyResult={success => setFailed(!success)} />
      </div>
      {failed && <p role="alert" className="mt-2 text-sm text-red-700">Select the key and copy it manually.</p>}
    </>
  );
}
