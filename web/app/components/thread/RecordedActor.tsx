// An actor can submit steps for several services. Only show services recorded
// on the current step, attempt, or participant in this thread.
export function RecordedActor({ id, services, failed }: {
  id: string;
  services: (string | undefined)[];
  failed: boolean;
}) {
  const names = services.map(service => service?.trim()).filter(Boolean);
  return (
    <div className="space-y-1">
      <div className="font-medium text-gray-900 break-words">
        {names.length ? names.join(', ') : 'Name unavailable'}
      </div>
      {names.length > 0 && (
        <div className="text-xs text-gray-600">{names.length === 1 ? 'Recorded service' : 'Recorded services'}</div>
      )}
      {failed && <div className="text-xs text-gray-600">Actor details could not be loaded</div>}
      <details className="text-xs text-gray-600">
        <summary className="cursor-pointer">{failed ? 'Actor ID' : 'Recorded actor ID'}</summary>
        <code className="mt-1 block break-all select-all">{id}</code>
      </details>
    </div>
  );
}
