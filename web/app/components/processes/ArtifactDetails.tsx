import ProcessMarkdown from './ProcessMarkdown';
import { FileText, ListChecks } from 'lucide-react';
import { GuideDisclosure } from '~/components/GettingStartedGuide';
import type { ProcessArtifact, ProcessUnderstanding } from '~/lib/process-design';

export default function ArtifactDetails({ artifact, understanding }: {
  artifact: ProcessArtifact; understanding?: ProcessUnderstanding;
}) {
  const requirements = new Map(understanding?.requirements.map(item => [item.id, item.text]));
  const resources = new Map(understanding?.artifacts.map(item => [item.id, item.name]));
  return <div className="space-y-3">
    <div>
      <h3 className="mb-1 text-xs font-bold text-stone-700">{artifact.summary ? 'Implementation summary' : 'Resource purpose'}</h3>
      <ProcessMarkdown>{artifact.summary || artifact.purpose}</ProcessMarkdown>
    </div>
    <GuideDisclosure openLabel={`Linked requirements (${artifact.requirementIds.length})`} closeLabel="Hide linked requirements" icon={ListChecks} className="rounded-lg border border-stone-200 bg-stone-50 p-3">
      {artifact.requirementIds.length ? <ul className="list-disc space-y-2 pl-4 text-xs leading-5 text-stone-600">
        {artifact.requirementIds.map(id => <li key={id}>{requirements.get(id) || 'This requirement is no longer available in the process understanding.'}</li>)}
      </ul> : <p className="mt-2 text-xs text-stone-500">No requirements linked.</p>}
    </GuideDisclosure>
    {!!artifact.dependsOn.length && <p className="text-xs leading-5 text-stone-500">Depends on: {artifact.dependsOn.map(id => resources.get(id) || 'Unavailable resource').join(', ')}</p>}
    {!!artifact.notes && <GuideDisclosure openLabel="Implementation details" closeLabel="Hide implementation details" icon={FileText} className="rounded-lg border border-stone-200 bg-stone-50 p-3">
      <ProcessMarkdown>{artifact.notes}</ProcessMarkdown>
    </GuideDisclosure>}
  </div>;
}
