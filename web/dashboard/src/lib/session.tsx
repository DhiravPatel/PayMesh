import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { api } from '../api/client';
import { auth } from '../api/endpoints';
import { isApiError } from '../api/errors';
import type { Environment, Membership, Role, SessionResponse, SessionUser } from '../api/types';

export type SessionStatus = 'loading' | 'anonymous' | 'authenticated' | 'error';

export interface SessionContextValue {
  status: SessionStatus;
  user: SessionUser | null;
  memberships: Membership[];
  tenantId: string | null;
  environment: Environment;
  role: Role | null;
  loadError: string | null;
  /** Applies a login/session response (stores the CSRF token in memory only). */
  establish: (s: SessionResponse) => void;
  logout: () => Promise<void>;
  switchTenant: (tenantId: string) => void;
  setEnvironment: (env: Environment) => void;
  retryLoad: () => void;
}

const SessionContext = createContext<SessionContextValue | null>(null);

export function SessionProvider({ children }: { children: ReactNode }) {
  const queryClient = useQueryClient();
  const [status, setStatus] = useState<SessionStatus>('loading');
  const [user, setUser] = useState<SessionUser | null>(null);
  const [memberships, setMemberships] = useState<Membership[]>([]);
  const [tenantId, setTenantId] = useState<string | null>(null);
  const [environment, setEnv] = useState<Environment>('test');
  const [loadError, setLoadError] = useState<string | null>(null);
  const [attempt, setAttempt] = useState(0);
  const tenantRef = useRef<string | null>(null);

  const resetCache = useCallback(async () => {
    await queryClient.cancelQueries();
    queryClient.getMutationCache().clear();
    queryClient.removeQueries({ type: 'inactive' });
    await queryClient.resetQueries({ type: 'active' });
  }, [queryClient]);

  const establish = useCallback((s: SessionResponse) => {
    api.csrfToken = s.csrf_token;
    const keep = tenantRef.current && s.memberships.some((m) => m.tenant_id === tenantRef.current);
    const t = keep ? tenantRef.current : (s.memberships[0]?.tenant_id ?? null);
    tenantRef.current = t;
    api.setContext({ tenantId: t });
    setUser(s.user);
    setMemberships(s.memberships);
    setTenantId(t);
    setLoadError(null);
    setStatus('authenticated');
  }, []);

  const becomeAnonymous = useCallback(() => {
    api.reset();
    tenantRef.current = null;
    setUser(null);
    setMemberships([]);
    setTenantId(null);
    setEnv('test');
    setStatus('anonymous');
    queryClient.clear();
  }, [queryClient]);

  // Load the session (and CSRF token) on start.
  useEffect(() => {
    let cancelled = false;
    auth
      .session()
      .then((s) => {
        if (!cancelled) establish(s);
      })
      .catch((e: unknown) => {
        if (cancelled) return;
        if (isApiError(e) && e.status === 401) {
          becomeAnonymous();
        } else {
          setLoadError(isApiError(e) ? e.message : 'Could not load your session.');
          setStatus('error');
        }
      });
    return () => {
      cancelled = true;
    };
  }, [attempt, establish, becomeAnonymous]);

  // Any 401 from the API ends the session in the UI.
  useEffect(() => {
    api.onUnauthorized = () => becomeAnonymous();
    return () => {
      api.onUnauthorized = null;
    };
  }, [becomeAnonymous]);

  const logout = useCallback(async () => {
    try {
      await auth.logout();
    } catch {
      // ignore: we drop local state regardless
    }
    becomeAnonymous();
  }, [becomeAnonymous]);

  const switchTenant = useCallback(
    (id: string) => {
      if (id === tenantRef.current) return;
      tenantRef.current = id;
      api.setContext({ tenantId: id });
      setTenantId(id);
      void resetCache();
    },
    [resetCache],
  );

  const setEnvironment = useCallback(
    (env: Environment) => {
      if (env === api.environment) return;
      api.setContext({ environment: env });
      setEnv(env);
      void resetCache();
    },
    [resetCache],
  );

  const role = memberships.find((m) => m.tenant_id === tenantId)?.role ?? null;

  const value = useMemo<SessionContextValue>(
    () => ({
      status,
      user,
      memberships,
      tenantId,
      environment,
      role,
      loadError,
      establish,
      logout,
      switchTenant,
      setEnvironment,
      retryLoad: () => {
        setStatus('loading');
        setAttempt((a) => a + 1);
      },
    }),
    [status, user, memberships, tenantId, environment, role, loadError, establish, logout, switchTenant, setEnvironment],
  );

  return <SessionContext.Provider value={value}>{children}</SessionContext.Provider>;
}

export function useSession(): SessionContextValue {
  const ctx = useContext(SessionContext);
  if (!ctx) throw new Error('useSession must be used inside <SessionProvider>');
  return ctx;
}
