import { useQuery } from '@tanstack/react-query';
import { Code, Users } from 'lucide-react';
import { graphqlClient, type StepHistory, type StepStateInfo } from '~/lib/graphql';
import { RecordedActor } from './RecordedActor';

interface ParticipantsViewProps {
  threadId: string;
  steps: StepStateInfo[];
  stepHistory?: StepHistory[];
  selectedService?: string | null;
  onServiceSelect?: (service: string | null) => void;
}

export function ParticipantsView({
  steps,
  stepHistory,
  selectedService = null,
  onServiceSelect,
}: ParticipantsViewProps) {
  // Extract unique services and actor IDs from StepHistory objects
  const services = new Set<string>();
  const actorServices = new Map<string, Set<string>>();
  function collect({ actor, actorService }: Pick<StepStateInfo, 'actor' | 'actorService'>) {
    const service = actorService?.trim();
    if (service) services.add(service);
    if (!actor) return;
    const recorded = actorServices.get(actor) ?? new Set<string>();
    if (service) recorded.add(service);
    actorServices.set(actor, recorded);
  }
  steps.forEach(collect);
  stepHistory?.forEach(collect);
  const actorIds = Array.from(actorServices.keys());

  // Fetch resolved actor names - MUST be called before any conditional returns
  const { data: resolvedActors, isLoading: isLoadingActors, isError: actorLookupFailed } = useQuery({
    queryKey: ['resolveActors', actorIds],
    queryFn: () => graphqlClient.resolveActors(actorIds),
    enabled: actorIds.length > 0,
  });
  const actorsById = new Map(resolvedActors?.map(actor => [actor.id, actor]));

  return (
    <div className="space-y-6">
      {/* Services */}
      <div>
        <h5 className="font-semibold text-gray-900 mb-3 flex items-center gap-2 text-sm">
          <Code className="w-4 h-4" />
          Services ({services.size})
        </h5>
        {services.size > 0 ? (
          <div className="space-y-2">
            {Array.from(services).map(service => {
              const isSelected = selectedService === service;
              return (
                <button
                  key={service}
                  type="button"
                  aria-pressed={isSelected}
                  onClick={() => onServiceSelect?.(isSelected ? null : service)}
                  className={`w-full rounded-lg border-2 p-3 text-left transition-all ${
                    isSelected
                      ? 'border-ink bg-violet-200 shadow-sm'
                      : selectedService
                        ? 'border-ink/30 bg-gray-50 opacity-40 hover:opacity-70'
                        : 'border-ink/30 bg-white hover:border-ink hover:bg-sun-light'
                  }`}
                  title={isSelected ? 'Show all services' : `Show only steps from ${service}`}
                >
                  <div className="break-all font-mono text-sm text-gray-900">{service}</div>
                  <div className="mt-1 text-xs text-gray-500">
                    {steps.filter(step => step.actorService === service).length} step(s)
                  </div>
                </button>
              );
            })}
          </div>
        ) : (
          <p className="text-sm text-gray-500">No service information available</p>
        )}
      </div>

      {/* Actors */}
      <div>
        <h5 className="font-semibold text-gray-900 mb-3 flex items-center gap-2 text-sm">
          <Users className="w-4 h-4" />
          Actors ({actorIds.length})
        </h5>
        {isLoadingActors ? (
          <p className="text-sm text-gray-500">Loading actor information...</p>
        ) : actorIds.length > 0 ? (
          <div className="space-y-2">
            {Array.from(actorServices, ([id, recorded]) => {
              const actor = actorsById.get(id);
              return (
                <div key={id} className="bg-gray-50 border-2 border-ink rounded-md p-3">
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0 flex-1">
                      {actor?.name?.trim() ? (
                        <div className="font-medium text-sm text-gray-900 break-all">{actor.name}</div>
                      ) : (
                        <RecordedActor id={id} services={Array.from(recorded)} failed={actorLookupFailed} />
                      )}
                      {actor?.companyName && (
                        <div className="text-xs text-gray-500 mt-1">{actor.companyName}</div>
                      )}
                    </div>
                    {actor && (
                      <span className={`shrink-0 text-xs px-2 py-1 rounded-full ${
                        actor.type === 'user'
                          ? 'bg-blue-200 text-ink ring-2 ring-inset ring-ink'
                          : 'bg-purple-200 text-ink ring-2 ring-inset ring-ink'
                      }`}>
                        {actor.type === 'user' ? 'User' : actor.type === 'connector' ? 'Connector' : 'Service Account'}
                      </span>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        ) : (
          <p className="text-sm text-gray-500">No actor information available</p>
        )}
      </div>

      {/* Step Count */}
      <div className="border-t border-gray-200 pt-6">
        <div className="rounded-xl border-[2.5px] border-ink bg-sun p-4 text-ink shadow-sm">
          <div className="font-display text-3xl">{steps.length}</div>
          <div className="text-sm font-bold text-ink/80">Total Steps</div>
        </div>
      </div>
    </div>
  );
}
