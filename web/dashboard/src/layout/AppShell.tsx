import { Suspense, useEffect, useId, useState } from 'react';
import { NavLink, Outlet, useLocation, useNavigate } from 'react-router-dom';
import { useSession } from '../lib/session';
import type { Environment } from '../api/types';
import { Loading } from '../components/States';
import { StatusIcon } from '../components/Icon';
import { humanize } from '../lib/format';

export const NAV: { to: string; label: string; end?: boolean }[] = [
  { to: '/', label: 'Home', end: true },
  { to: '/payments', label: 'Payments' },
  { to: '/refunds', label: 'Refunds' },
  { to: '/disputes', label: 'Disputes' },
  { to: '/customers', label: 'Customers' },
  { to: '/mandates', label: 'Mandates' },
  { to: '/providers', label: 'Providers' },
  { to: '/routing', label: 'Routing' },
  { to: '/risk', label: 'Risk' },
  { to: '/webhooks', label: 'Webhooks' },
  { to: '/reconciliation', label: 'Reconciliation' },
  { to: '/analytics', label: 'Analytics' },
  { to: '/developers', label: 'Developers' },
  { to: '/settings', label: 'Settings' },
];

export function TenantSwitcher() {
  const { memberships, tenantId, switchTenant } = useSession();
  const id = useId();
  const navigate = useNavigate();
  const location = useLocation();
  if (memberships.length === 0) return null;
  return (
    <div className="header-control">
      <label htmlFor={id} className="header-control__label">
        Account
      </label>
      <select
        id={id}
        className="input input--header"
        value={tenantId ?? ''}
        onChange={(e) => {
          switchTenant(e.target.value);
          navigate(sectionRoot(location.pathname));
        }}
      >
        {memberships.map((m) => (
          <option key={m.tenant_id} value={m.tenant_id}>
            {m.tenant_name} ({humanize(m.role)})
          </option>
        ))}
      </select>
    </div>
  );
}

export function EnvironmentToggle() {
  const { environment, setEnvironment } = useSession();
  const navigate = useNavigate();
  const location = useLocation();
  const choose = (env: Environment) => {
    if (env === environment) return;
    setEnvironment(env);
    navigate(sectionRoot(location.pathname));
  };
  return (
    <div className="env-toggle" role="group" aria-label="Environment">
      {(['test', 'live'] as const).map((env) => (
        <button
          key={env}
          type="button"
          className={`env-toggle__btn${environment === env ? ' env-toggle__btn--on' : ''}`}
          aria-pressed={environment === env}
          onClick={() => choose(env)}
        >
          {env === 'test' ? 'Test' : 'Live'}
        </button>
      ))}
    </div>
  );
}

function sectionRoot(pathname: string): string {
  const seg = pathname.split('/').filter(Boolean)[0];
  return seg ? `/${seg}` : '/';
}

export function AppShell() {
  const { environment, user, logout } = useSession();
  const [navOpen, setNavOpen] = useState(false);
  const location = useLocation();
  const live = environment === 'live';
  const navId = useId();

  useEffect(() => setNavOpen(false), [location.pathname]);

  return (
    <div className={`shell${live ? ' shell--live' : ''}`}>
      <a href="#main" className="skip-link">
        Skip to main content
      </a>
      <header className={`header${live ? ' header--live' : ' header--test'}`}>
        <div className="header__left">
          <button
            type="button"
            className="nav-toggle"
            aria-expanded={navOpen}
            aria-controls={navId}
            onClick={() => setNavOpen((o) => !o)}
          >
            <span aria-hidden="true">☰</span>
            <span className="sr-only">Menu</span>
          </button>
          <span className="brand">PayMesh</span>
          {live ? (
            <span className="mode-label mode-label--live">
              <StatusIcon tone="live" /> LIVE MODE
            </span>
          ) : (
            <span className="mode-label mode-label--test">TEST MODE</span>
          )}
        </div>
        <div className="header__right">
          <TenantSwitcher />
          <EnvironmentToggle />
          <div className="header__user">
            <span className="header__email" title={user?.email}>
              {user?.email}
            </span>
            <button type="button" className="btn btn--ghost btn--sm btn--on-dark" onClick={() => void logout()}>
              Sign out
            </button>
          </div>
        </div>
      </header>
      <div className="shell__body">
        <nav id={navId} className={`sidenav${navOpen ? ' sidenav--open' : ''}`} aria-label="Main">
          <ul>
            {NAV.map((n) => (
              <li key={n.to}>
                <NavLink to={n.to} end={n.end} className={({ isActive }) => `sidenav__link${isActive ? ' sidenav__link--active' : ''}`}>
                  {n.label}
                </NavLink>
              </li>
            ))}
          </ul>
        </nav>
        <main id="main" className="main" tabIndex={-1}>
          <Suspense fallback={<Loading label="Loading page…" />}>
            <Outlet />
          </Suspense>
        </main>
      </div>
    </div>
  );
}
