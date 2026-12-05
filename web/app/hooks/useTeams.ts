import { useMemo } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { graphqlClient, type TeamInfo, type TeamRef } from '~/lib/graphql';

export type SessionTeamLike =
  | TeamRef
  | {
      id: string;
      name: string;
      slug: string;
      isDefault?: boolean;
      is_default?: boolean;
      deleted?: boolean;
    };

function isTeamMap<T extends TeamRef>(
  value: ReadonlyMap<string, T> | Record<string, T>,
): value is ReadonlyMap<string, T> {
  return value instanceof Map;
}

/**
 * Resolve a resource's team reference strictly by its teamId.
 * Never falls back to the default team when teamId is absent from teamById
 * (e.g. while teams are still loading or for a deleted team).
 */
export function resolveTeamRef<T extends TeamRef = TeamRef>(
  teamId: string | undefined,
  teamById: ReadonlyMap<string, T> | Record<string, T>,
  sessionUser?: { team?: SessionTeamLike | null } | null,
): TeamRef | undefined {
  if (!teamId) return undefined;

  const matched = isTeamMap(teamById) ? teamById.get(teamId) : teamById[teamId];
  if (matched) return matched;

  const sessionTeam = sessionUser?.team;
  if (sessionTeam && sessionTeam.id === teamId) {
    return {
      id: sessionTeam.id,
      name: sessionTeam.name,
      slug: sessionTeam.slug,
      isDefault:
        'isDefault' in sessionTeam && typeof sessionTeam.isDefault === 'boolean'
          ? sessionTeam.isDefault
          : Boolean('is_default' in sessionTeam && sessionTeam.is_default),
      deleted:
        'deleted' in sessionTeam && typeof sessionTeam.deleted === 'boolean'
          ? sessionTeam.deleted
          : false,
    };
  }

  return undefined;
}

export function useTeams(options: { includeDeleted?: boolean; withDetails?: boolean; enabled?: boolean } = {}) {
  const { includeDeleted = false, withDetails = false, enabled = true } = options;
  const queryClient = useQueryClient();

  const query = useQuery<TeamInfo[]>({
    queryKey: ['teams', includeDeleted, withDetails],
    queryFn: () => graphqlClient.getTeams({ includeDeleted, withDetails }),
    enabled,
    staleTime: 30_000,
  });

  const teams = query.data ?? [];
  const activeTeams = useMemo(() => teams.filter(t => !t.deleted), [teams]);
  const defaultTeam = useMemo(() => activeTeams.find(t => t.isDefault) ?? activeTeams[0], [activeTeams]);
  const teamById = useMemo(() => {
    const map: Record<string, TeamInfo> = {};
    for (const t of teams) map[t.id] = t;
    return map;
  }, [teams]);

  const invalidate = () => queryClient.invalidateQueries({ queryKey: ['teams'] });

  return {
    ...query,
    teams,
    activeTeams,
    defaultTeam,
    teamById,
    invalidate,
  };
}
