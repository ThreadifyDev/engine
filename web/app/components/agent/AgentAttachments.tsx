import { useRef } from 'react';
import { Paperclip, X } from 'lucide-react';
import { useAgent } from './agent-context';

export default function AgentAttachments() {
  const { processSetup, setProcessSetup, attachments, setAttachments, isSending } = useAgent();
  const upload = useRef<HTMLInputElement>(null);
  const files = processSetup?.files ?? attachments;
  const disabled = processSetup ? processSetup.saving : isSending;
  const update = (next: File[]) => {
    if (processSetup) setProcessSetup({ ...processSetup, files: next });
    else setAttachments(next);
  };
  return <div className="min-w-0 flex-1 text-xs">
    <button type="button" disabled={disabled} title="PDF, DOCX, Markdown or text · up to 10 MB and 10,000 extracted characters per file" className="flex min-h-8 items-center gap-1.5 rounded-md px-1.5 font-bold text-stone-600 hover:bg-stone-100 disabled:opacity-50" onClick={() => upload.current?.click()}>
      <Paperclip className="h-3.5 w-3.5" />Attach documents
    </button>
    <input ref={upload} type="file" multiple accept=".pdf,.docx,.md,.markdown,.txt" className="hidden" disabled={disabled} aria-label="Choose documents" onChange={event => {
      const added = Array.from(event.target.files ?? []);
      event.target.value = '';
      if (added.length) update([...files, ...added]);
    }} />
    {!!files.length && <>
      <p role="status" className="text-[11px] text-stone-500">{disabled ? 'Reading documents…' : `${files.length} ${files.length === 1 ? 'file' : 'files'} · 10 MB and 10,000 characters per file`}</p>
      <div className="max-h-28 overflow-y-auto">
        {files.map((file, index) => <div key={index} className="mt-1 flex items-center gap-2 rounded-lg bg-cloud-light px-2 py-1">
          <span title={file.name} className="min-w-0 flex-1 truncate">{file.name}</span>
          <button type="button" disabled={disabled} aria-label={`Remove ${file.name}`} className="p-1" onClick={() => update(files.filter((_, i) => i !== index))}><X className="h-4 w-4" /></button>
        </div>)}
      </div>
    </>}
  </div>;
}
