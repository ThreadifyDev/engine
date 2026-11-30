import { createContext, useCallback, useContext, useMemo, type ReactNode } from 'react';
import { useLocation } from 'react-router';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { api, type User } from '~/lib/api';
import { hasAllPermissions, hasAnyPermission, hasPermission } from '~/lib/permissions';

export interface SessionContextValue {
  user: User | null;
  authenticated: boolean;
  loading: boolean;
  isServiceAccount: boolean;
  permissions: readonly string[];
  can: (permission: string) => boolean;
  canAny: (permissions: readonly string[]) => boolean;
  canAll: (permissions: readonly string[]) => boolean;
  refresh: () => Promise<void>;
}

const defaultSessionValue: SessionContextValue = {
  user: null,
  authenticated: false,
  loading: false,
  isServiceAccount: false,
  permissions: [],
  can: () => false,
  canAny: () => false,
  canAll: () => false,
  refresh: async () => {},
};

const SessionContext = createContext<SessionContextValue>(defaultSessionValue);

export function SessionProvider({ children }: { children: ReactNode }) {
  const location = useLocation();
  const queryClient = useQueryClient();
  const shouldFetch = location.pathname.startsWith('/u/');

  const { data, isPending } = useQuery({
    queryKey: ['auth-session'],
    queryFn: () => api.session(),
    enabled: shouldFetch,
    staleTime: 60_000,
    retry: false,
    refetchOnWindowFocus: true,
  });

  const user = data?.authenticated ? (data.user ?? null) : null;
  const permissions = useMemo<readonly string[]>(
    () => (Array.isArray(user?.permissions) ? user.permissions : []),
    [user?.permissions],
  );
  const isServiceAccount =
    data?.subject_kind === 'service_account' || user?.principal_type === 'service_account';

  const can = useCallback(
    (permission: string) => hasPermission(permissions, permission),
    [permissions],
  );
  const canAny = useCallback(
    (required: readonly string[]) => hasAnyPermission(permissions, required),
    [permissions],
  );
  const canAll = useCallback(
    (required: readonly string[]) => hasAllPermissions(permissions, required),
    [permissions],
  );
  const refresh = useCallback(async () => {
    await queryClient.invalidateQueries({ queryKey: ['auth-session'] });
  }, [queryClient]);

  const value = useMemo<SessionContextValue>(
    () => ({
      user,
      authenticated: Boolean(data?.authenticated),
      loading: shouldFetch && isPending,
      isServiceAccount,
      permissions,
      can,
      canAny,
      canAll,
      refresh,
    }),
    [user, data?.authenticated, shouldFetch, isPending, isServiceAccount, permissions, can, canAny, canAll, refresh],
  );

  return <SessionContext.Provider value={value}>{children}</SessionContext.Provider>;
}

export function useSession(): SessionContextValue {
  return useContext(SessionContext);
}

export function usePermissions() {
  const { permissions, loading, isServiceAccount, can, canAny, canAll } = useContext(SessionContext);
  return { permissions, loading, isServiceAccount, can, canAny, canAll };
}
