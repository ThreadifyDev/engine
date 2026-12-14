const TEAM_ERROR_MESSAGES: Record<string, string> = {
  'team slug already in use': 'A team with that name or slug already exists. Choose a different name.',
  'team name is required': 'Enter a team name.',
  'default team name cannot contain an email address': 'Choose a default team name without an email address.',
  'team not found': 'The selected team could not be found. Refresh and try again.',
  team_not_found: 'The selected team could not be found. Refresh and try again.',
  'resource not found': 'The requested resource could not be found. Refresh and try again.',
  'cannot delete the default team': 'The default team cannot be deleted.',
  'target team is deleted': 'That team has been deleted. Choose an active team instead.',
  team_deleted: 'That team has been deleted. Choose an active team instead.',
  'move target must be a different active team': 'Choose a different active team as the destination.',
  'admins must belong to the default team': 'Administrators must belong to the default team.',
  admin_must_be_default_team: 'Administrators must belong to the default team.',
  'target team already has a profile type with the same ref keys':
    'The destination team already has a profile type with the same ref keys. Move or archive the conflicting profile type first.',
  invite_required: 'Joining another team\u2019s thread requires a valid invite token.',
  access_denied: 'Access denied. You do not have permission to perform this action.',
  'access denied': 'Access denied. You do not have permission to perform this action.',
  'thread not found': 'This thread could not be found.',
  'thread is not active': 'Only active threads can be joined or invited to.',
  team_operation_failed: 'The team operation failed. Please try again.',
  invite_check_failed: 'Could not verify access to create an invite. Please try again.',
  invalid_json: 'The request was invalid. Refresh and try again.',
  'role is required': 'Enter the role the invited party will play on this thread.',
};

const TEAM_ERROR_PATTERNS: ReadonlyArray<readonly [RegExp, string]> = [
  [/\binvite_required\b/i, TEAM_ERROR_MESSAGES.invite_required],
  [/\baccess[_\s]denied\b/i, TEAM_ERROR_MESSAGES['access denied']],
  [/team slug already in use/i, TEAM_ERROR_MESSAGES['team slug already in use']],
  [/team name is required/i, TEAM_ERROR_MESSAGES['team name is required']],
  [/cannot delete the default team/i, TEAM_ERROR_MESSAGES['cannot delete the default team']],
  [/target team is deleted|\bteam_deleted\b/i, TEAM_ERROR_MESSAGES['target team is deleted']],
  [
    /admins must belong to the default team|\badmin_must_be_default_team\b/i,
    TEAM_ERROR_MESSAGES['admins must belong to the default team'],
  ],
  [
    /target team already has a profile type with the same ref keys/i,
    TEAM_ERROR_MESSAGES['target team already has a profile type with the same ref keys'],
  ],
  [
    /move target must be a different active team/i,
    TEAM_ERROR_MESSAGES['move target must be a different active team'],
  ],
  [/\bteam[_\s]not[_\s]found\b/i, TEAM_ERROR_MESSAGES['team not found']],
  [/thread is not active/i, TEAM_ERROR_MESSAGES['thread is not active']],
];

/** Map backend team and invite error messages/codes to consistent, user-friendly text. */
export function formatTeamError(err: unknown, fallback: string): string {
  const raw = err instanceof Error ? err.message : typeof err === 'string' ? err : '';
  const trimmed = raw.trim();
  if (!trimmed) return fallback;

  const exact = TEAM_ERROR_MESSAGES[trimmed.toLowerCase()];
  if (exact) return exact;

  for (const [pattern, friendly] of TEAM_ERROR_PATTERNS) {
    if (pattern.test(trimmed)) return friendly;
  }

  return trimmed;
}
