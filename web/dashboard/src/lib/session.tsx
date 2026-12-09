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
  /** The session ended: the user signs in again over the page, which keeps what they typed. */
  expired: boolean;
  /** Ends the wait: with the new session, or without one (sign in as somebody else). */
  signedInAgain: (s: SessionResponse | null) => void;
}

/**
 * The mode and account this tab works in, kept for a reload. Nothing else is stored, and an account
 * only counts when the session's memberships have it.
 */
const PLACE = 'paymesh_place';
interface Place {
  account?: string | null;
  mode?: string;
}

function readPlace(): Place {
  try {
    return (JSON.parse(window.sessionStorage.getItem(PLACE) ?? '{}') as Place | null) ?? {};
  } catch {
    return {};
  }
}

function savePlace(): void {
  try {
    window.sessionStorage.setItem(PLACE, JSON.stringify({ account: api.tenantId, mode: api.environment }));
  } catch {
    // storage disabled: a reload starts in test mode
  }
}

function forgetPlace(): void {
  try {
    window.sessionStorage.removeItem(PLACE);
  } catch {
    // storage disabled
  }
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
  const [expired, setExpired] = useState(false);
  const waiting = useRef<{ promise: Promise<boolean>; resolve: (ok: boolean) => void } | null>(null);
  const tabs = useRef<BroadcastChannel | null>(null);

  const stopWaiting = useCallback((ok: boolean) => {
    waiting.current?.resolve(ok);
    waiting.current = null;
    setExpired(false);
  }, []);

  const establish = useCallback((s: SessionResponse) => {
    const place = api.userId ? { account: tenantRef.current, mode: api.environment } : readPlace();
    if (api.userId !== s.user.id) tabs.current?.postMessage(s.user.id);
    api.userId = s.user.id;
    api.csrfToken = s.csrf_token;
    const t = (s.memberships.find((m) => m.tenant_id === place.account) ?? s.memberships[0])?.tenant_id ?? null;
    const env = place.mode === 'live' ? 'live' : 'test';
    tenantRef.current = t;
    api.setContext({ tenantId: t, environment: env });
    setEnv(env);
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
    // The gates are those of the account asked about: ask again for the remembered one.
    if (t && s.tenant_id && s.tenant_id !== t) void refreshRef.current();
  }, []);
  const refreshRef = useRef<() => Promise<void>>(async () => undefined);

  const becomeAnonymous = useCallback(() => {
    api.reset();
    tenantRef.current = null;
    setUser(null);
    setMemberships([]);
    setTenantId(null);
    setEnv('test');
    setFlags(NO_FLAGS);
    setStatus('anonymous');
    stopWaiting(false);
    queryClient.clear();
  }, [queryClient, stopWaiting]);

  /** Somebody else signed in in this browser: nothing of the last user stays. */
  const changeUser = useCallback(
    (s: SessionResponse) => {
      forgetPlace();
      becomeAnonymous();
      establish(s);
    },
    [becomeAnonymous, establish],
  );

  const signedInAgain = useCallback(
    (s: SessionResponse | null) => {
      if (!s) {
        forgetPlace();
        return becomeAnonymous();
      }
      if (s.user.id !== api.userId) return changeUser(s);
      establish(s);
      stopWaiting(true);
    },
    [becomeAnonymous, changeUser, establish, stopWaiting],
  );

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

  // A 401 from the API: the user signs in again over the page, then the request is repeated.
  useEffect(() => {
    api.onUnauthorized = () => {
      if (!api.userId) return;
      if (!waiting.current) {
        let resolve!: (ok: boolean) => void;
        const promise = new Promise<boolean>((r) => (resolve = r));
        waiting.current = { promise, resolve };
        setExpired(true);
      }
      return waiting.current.promise;
    };
    api.onUserChanged = changeUser;
    return () => {
      api.onUnauthorized = null;
      api.onUserChanged = null;
    };
  }, [changeUser]);

  // Other tabs say who signed in (a user ID) or that the user signed out (null).
  useEffect(() => {
    if (typeof BroadcastChannel === 'undefined') return;
    const channel = new BroadcastChannel('paymesh_session');
    tabs.current = channel;
    channel.onmessage = (e: MessageEvent<string | null>) => {
      if (!api.userId) return;
      if (e.data === null) becomeAnonymous();
      else if (e.data !== api.userId || waiting.current) auth.session().then(signedInAgain, () => undefined);
    };
    return () => {
      tabs.current = null;
      channel.close();
    };
  }, [becomeAnonymous, signedInAgain]);

  const refresh = useCallback(() => {
    // Concurrent callers (several requests refused by the same gate) share one request.
    if (!refreshing.current) {
      refreshing.current = auth
        .session()
        .finally(() => {
          refreshing.current = null; // first: establish may have to ask again
        })
        .then((s) => (api.userId && s.user.id !== api.userId ? changeUser(s) : establish(s)), (e: unknown) => {
          if (isApiError(e) && e.status === 401) becomeAnonymous();
        });
    }
    return refreshing.current;
  }, [establish, changeUser, becomeAnonymous]);
  refreshRef.current = refresh;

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
    tabs.current?.postMessage(null);
    forgetPlace();
    becomeAnonymous();
  }, [becomeAnonymous]);

  const switchTenant = useCallback(
    (id: string) => {
      if (id === tenantRef.current) return;
      tenantRef.current = id;
      api.setContext({ tenantId: id });
      savePlace();
      setTenantId(id);
      queryClient.clear();
      // The two-step verification requirement is per account: re-read the gates for this one.
      void refresh();
    },
    [queryClient, refresh],
  );

  const setEnvironment = useCallback(
    (env: Environment) => {
      if (env === api.environment) return;
      api.setContext({ environment: env });
      savePlace();
      setEnv(env);
      queryClient.clear();
    },
    [queryClient],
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
      expired,
      signedInAgain,
    }),
    [status, user, memberships, tenantId, environment, role, loadError, flags, establish, refresh, logout, switchTenant, setEnvironment, expired, signedInAgain],
  );

  return <SessionContext.Provider value={value}>{children}</SessionContext.Provider>;
}

export function useSession(): SessionContextValue {
  const ctx = useContext(SessionContext);
  if (!ctx) throw new Error('useSession must be used inside <SessionProvider>');
  return ctx;
}
