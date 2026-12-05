import { useMemo } from 'react';
import type { TeamRef } from '~/lib/graphql';

export interface TeamSelectProps {
  teams: readonly TeamRef[];
  value: string;
  onChange: (value: string) => void;
  valueKey?: 'id' | 'slug';
  includeDeleted?: boolean;
  excludeId?: string;
  includeAllOption?: boolean;
  allLabel?: string;
  showDefaultLabel?: boolean;
  emptyLabel?: string;
  loadingLabel?: string;
  loading?: boolean;
  disabled?: boolean;
  required?: boolean;
  id?: string;
  name?: string;
  title?: string;
  className?: string;
  'aria-label'?: string;
}

const DEFAULT_CLASS_NAME =
  'rounded-lg border-2 border-ink bg-white px-3 py-2 text-sm text-stone-900 outline-none transition focus:border-ink focus:ring-[3px] focus:ring-cloud-dark disabled:bg-stone-100 disabled:text-stone-600';

export function TeamSelect({
  teams,
  value,
  onChange,
  valueKey = 'id',
  includeDeleted = false,
  excludeId,
  includeAllOption = false,
  allLabel = 'All teams',
  showDefaultLabel,
  emptyLabel = 'No teams available',
  loadingLabel = 'Loading teams\u2026',
  loading = false,
  disabled = false,
  required,
  id,
  name,
  title,
  className = DEFAULT_CLASS_NAME,
  'aria-label': ariaLabel,
}: TeamSelectProps) {
  const showDefault = showDefaultLabel ?? !includeAllOption;

  const visibleTeams = useMemo(
    () =>
      teams.filter(
        team => (includeDeleted || !team.deleted) && (!excludeId || team.id !== excludeId),
      ),
    [teams, includeDeleted, excludeId],
  );

  const isDisabled =
    disabled || (!includeAllOption && (loading || visibleTeams.length === 0));

  return (
    <select
      id={id}
      name={name}
      title={title}
      required={required}
      aria-label={ariaLabel}
      value={value}
      disabled={isDisabled}
      onChange={event => onChange(event.target.value)}
      className={className}
    >
      {includeAllOption && <option value="">{allLabel}</option>}
      {!includeAllOption && visibleTeams.length === 0 ? (
        <option value="">{loading ? loadingLabel : emptyLabel}</option>
      ) : (
        visibleTeams.map(team => {
          const optionValue = valueKey === 'slug' ? team.slug : team.id;
          const label = team.deleted
            ? `${team.name} (deleted)`
            : showDefault && team.isDefault
              ? `${team.name} (Default)`
              : team.name;
          return (
            <option key={team.id} value={optionValue}>
              {label}
            </option>
          );
        })
      )}
    </select>
  );
}
