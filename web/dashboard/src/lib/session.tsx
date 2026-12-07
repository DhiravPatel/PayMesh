import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { api } from '../api/client';
import { auth } from '../api/endpoints';
import { isApiError } from '../api/errors';
import type { Environment, Membership, RequireMfa, Role, SessionResponse, SessionUser } from '../api/types';

export type SessionStatus = 'loading' | 'anonymous' | 'authenticated' | 'error';

export interface SessionContextValue {
  status: SessionStatus;
  user: SessionUser | null;
  memberships: Membership[];
  tenantId: string | null;
  environment: Environment;
  role: Role | null;
  loadError: string | null;
  /** Gate: the user must choose a new password before using the dashboard. */
  passwordChangeRequired: boolean;
  /** Gate: the account requires two-step verification and this session has not passed it. */
  mfaEnrollmentRequired: boolean;
  /** The session was confirmed with a second factor. */
  mfaVerified: boolean;
  tenantRequireMfa: RequireMfa;
  /** Applies a login/session response (stores the CSRF token in memory only). */
  establish: (s: SessionResponse) => void;
  /** Re-reads the session (after a password or factor change, or when the server names a gate). */
  refresh: () => Promise<void>;
  logout: () => Promise<void>;
  switchTenant: (tenantId: string) => void;
  setEnvironment: (env: Environment) => void;
  retryLoad: () => void;
}

interface SessionFlags {
  passwordChangeRequired: boolean;
  mfaEnrollmentRequired: boolean;
  mfaVerified: boolean;
  tenantRequireMfa: RequireMfa;
}

const NO_FLAGS: SessionFlags = { passwordChangeRequired: false, mfaEnrollmentRequired: false, mfaVerified: false, tenantRequireMfa: 'off' };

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
  const [flags, setFlags] = useState<SessionFlags>(NO_FLAGS);
  const tenantRef = useRef<string | null>(null);
  const refreshing = useRef<Promise<void> | null>(null);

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
    setFlags({
      passwordChangeRequired: s.password_change_required === true,
      mfaEnrollmentRequired: s.mfa_enrollment_required === true,
      mfaVerified: s.mfa_verified === true,
      tenantRequireMfa: s.tenant_require_mfa ?? 'off',
    });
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
    setFlags(NO_FLAGS);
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

  const refresh = useCallback(() => {
    // Concurrent callers (several requests refused by the same gate) share one request.
    if (!refreshing.current) {
      refreshing.current = auth
        .session()
        .then(establish, (e: unknown) => {
          if (isApiError(e) && e.status === 401) becomeAnonymous();
        })
        .finally(() => {
          refreshing.current = null;
        });
    }
    return refreshing.current;
  }, [establish, becomeAnonymous]);

  // A request refused with 403 password_change_required / mfa_enrollment_required: the session
  // changed under us (e.g. the account now requires two-step verification). Re-read it so the
  // gate screen appears.
  useEffect(() => {
    api.onSessionGate = () => void refresh();
    return () => {
      api.onSessionGate = null;
    };
  }, [refresh]);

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
      // The two-step verification requirement is per account: re-read the gates for this one.
      void refresh();
    },
    [resetCache, refresh],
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
      ...flags,
      establish,
      refresh,
      logout,
      switchTenant,
      setEnvironment,
      retryLoad: () => {
        setStatus('loading');
        setAttempt((a) => a + 1);
      },
    }),
    [status, user, memberships, tenantId, environment, role, loadError, flags, establish, refresh, logout, switchTenant, setEnvironment],
  );

  return <SessionContext.Provider value={value}>{children}</SessionContext.Provider>;
}

export function useSession(): SessionContextValue {
  const ctx = useContext(SessionContext);
  if (!ctx) throw new Error('useSession must be used inside <SessionProvider>');
  return ctx;
}
