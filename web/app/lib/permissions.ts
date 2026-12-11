/**
 * Permission matching mirroring the Engine's rbac.Loader.CheckPermission:
 * exact match or trailing `.*` prefix wildcard (e.g. `rulebook.read.*` matches
 * `rulebook.read` and `rulebook.read.<id>`).
 */
export function hasPermission(
  permissions: readonly string[] | undefined | null,
  required: string,
): boolean {
  if (!required || !permissions || permissions.length === 0) return false;
  for (const perm of permissions) {
    if (perm === required) return true;
    if (perm.endsWith('.*')) {
      const prefix = perm.slice(0, -2);
      if (required === prefix || required.startsWith(prefix + '.')) {
        return true;
      }
    }
  }
  return false;
}

export function hasAnyPermission(
  permissions: readonly string[] | undefined | null,
  required: readonly string[],
): boolean {
  return required.some((perm) => hasPermission(permissions, perm));
}

export function hasAllPermissions(
  permissions: readonly string[] | undefined | null,
  required: readonly string[],
): boolean {
  return required.length > 0 && required.every((perm) => hasPermission(permissions, perm));
}
