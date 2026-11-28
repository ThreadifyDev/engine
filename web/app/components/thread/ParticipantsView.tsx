import { useQuery } from '@tanstack/react-query';
import { Code, Users } from 'lucide-react';
import { graphqlClient, type StepStateInfo } from '~/lib/graphql';

interface ParticipantsViewProps {
  threadId: string;
  steps: StepStateInfo[];
  stepHistory?: any[];
  selectedService?: string | null;
  onServiceSelect?: (service: string | null) => void;
}

export function ParticipantsView({
  threadId,
  steps,
  stepHistory,
  selectedService = null,
  onServiceSelect,
}: ParticipantsViewProps) {
  // Extract unique services and actor IDs from StepHistory objects
  const services = new Set<string>();
  const actorIds = new Set<string>();

  steps.forEach(step => {
    if (step.actorService) services.add(step.actorService);
    if (step.actor) actorIds.add(step.actor);
  });
  
  stepHistory?.forEach(item => {
    if (item.actorService) services.add(item.actorService);
    if (item.actor) actorIds.add(item.actor);
  });

  // Fetch resolved actor names - MUST be called before any conditional returns
  const { data: resolvedActors, isLoading: isLoadingActors } = useQuery({
    queryKey: ['resolveActors', Array.from(actorIds)],
    queryFn: () => graphqlClient.resolveActors(Array.from(actorIds)),
    enabled: actorIds.size > 0,
  });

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

      {/* Actors/Service Accounts */}
      <div>
        <h5 className="font-semibold text-gray-900 mb-3 flex items-center gap-2 text-sm">
          <Users className="w-4 h-4" />
          Actors ({actorIds.size})
        </h5>
        {isLoadingActors ? (
          <p className="text-sm text-gray-500">Loading actor information...</p>
        ) : actorIds.size > 0 && resolvedActors ? (
          <div className="space-y-2">
            {resolvedActors.map(actor => (
              <div key={actor.id} className="bg-gray-50 border-2 border-ink rounded-md p-3">
                <div className="flex items-start justify-between">
                  <div className="flex-1">
                    <div className="font-medium text-sm text-gray-900">{actor.name}</div>
                    {actor.companyName && (
                      <div className="text-xs text-gray-500 mt-1">{actor.companyName}</div>
                    )}
                  </div>
                  <span className={`text-xs px-2 py-1 rounded-full ${
                    actor.type === 'user' 
                      ? 'bg-blue-200 text-ink ring-2 ring-inset ring-ink' 
                      : 'bg-purple-200 text-ink ring-2 ring-inset ring-ink'
                  }`}>
                    {actor.type === 'user' ? 'User' : 'Service Account'}
                  </span>
                </div>
              </div>
            ))}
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
