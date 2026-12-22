import { Suspense, useEffect, useId, useState } from 'react';
import { NavLink, Outlet, useLocation, useNavigate } from 'react-router-dom';
import { useSession } from '../lib/session';
import type { Environment } from '../api/types';
import { Loading } from '../components/States';
import { Glyph, LogoMark } from '../components/Icon';
import type { GlyphName } from '../components/Icon';
import { humanize } from '../lib/format';
import { confirmLeave } from '../lib/leave';

export type NavGroup = 'Overview' | 'Money movement' | 'Orchestration' | 'Operations' | 'Workspace';

export const NAV: { to: string; label: string; end?: boolean; icon: GlyphName; group: NavGroup }[] = [
  { to: '/', label: 'Home', end: true, icon: 'home', group: 'Overview' },
  { to: '/go-live', label: 'Go live', icon: 'flag', group: 'Overview' },
  { to: '/payments', label: 'Payments', icon: 'payments', group: 'Money movement' },
  { to: '/payment-links', label: 'Payment links', icon: 'links', group: 'Money movement' },
  { to: '/payment-pages', label: 'Payment pages', icon: 'pages', group: 'Money movement' },
  { to: '/qr-codes', label: 'QR codes', icon: 'qr', group: 'Money movement' },
  { to: '/virtual-accounts', label: 'Virtual accounts', icon: 'bank', group: 'Money movement' },
  { to: '/transfers', label: 'Transfers', icon: 'split', group: 'Money movement' },
  { to: '/refunds', label: 'Refunds', icon: 'refunds', group: 'Money movement' },
  { to: '/batches', label: 'Batches', icon: 'batches', group: 'Money movement' },
  { to: '/invoices', label: 'Invoices', icon: 'invoices', group: 'Money movement' },
  { to: '/payouts', label: 'Payouts', icon: 'payouts', group: 'Money movement' },
  { to: '/disputes', label: 'Disputes', icon: 'disputes', group: 'Money movement' },
  { to: '/customers', label: 'Customers', icon: 'customers', group: 'Money movement' },
  { to: '/subscriptions', label: 'Subscriptions', icon: 'subscriptions', group: 'Money movement' },
  { to: '/mandates', label: 'Mandates', icon: 'mandates', group: 'Money movement' },
  { to: '/providers', label: 'Providers', icon: 'providers', group: 'Orchestration' },
  { to: '/routing', label: 'Routing', icon: 'routing', group: 'Orchestration' },
  { to: '/risk', label: 'Risk', icon: 'risk', group: 'Orchestration' },
  { to: '/alerts', label: 'Alerts', icon: 'alerts', group: 'Operations' },
  { to: '/webhooks', label: 'Webhooks', icon: 'webhooks', group: 'Operations' },
  { to: '/customer-messages', label: 'Customer messages', icon: 'phone', group: 'Operations' },
  { to: '/reconciliation', label: 'Reconciliation', icon: 'reconciliation', group: 'Operations' },
  { to: '/analytics', label: 'Analytics', icon: 'analytics', group: 'Operations' },
  { to: '/reports', label: 'Reports', icon: 'reports', group: 'Operations' },
  { to: '/developers', label: 'Developers', icon: 'developers', group: 'Workspace' },
  { to: '/settings', label: 'Settings', icon: 'settings', group: 'Workspace' },
];

const NAV_GROUPS: NavGroup[] = ['Overview', 'Money movement', 'Orchestration', 'Operations', 'Workspace'];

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
          if (!confirmLeave()) return;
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
    if (env === environment || !confirmLeave()) return;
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
  const { environment, tenantId, user, role, logout } = useSession();
  const [navOpen, setNavOpen] = useState(false);
  const location = useLocation();
  const live = environment === 'live';
  const navId = useId();

  useEffect(() => setNavOpen(false), [location.pathname]);

  // The menu is a drawer on narrow screens: Escape closes it.
  useEffect(() => {
    if (!navOpen) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setNavOpen(false);
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [navOpen]);

  const initial = (user?.email ?? '?').trim().charAt(0).toUpperCase() || '?';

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
            <Glyph name="menu" size={20} />
            <span className="sr-only">Menu</span>
          </button>
          {/* Shown only on narrow screens, where the sidebar (which carries the brand) is a drawer. */}
          <span className="brand" aria-hidden="true">
            <LogoMark size={28} />
          </span>
          {live ? <span className="mode-label mode-label--live">LIVE MODE</span> : <span className="mode-label mode-label--test">TEST MODE</span>}
        </div>
        <div className="header__right">
          <TenantSwitcher />
          <EnvironmentToggle />
        </div>
      </header>
      {navOpen && (
        <button type="button" className="sidenav-backdrop" tabIndex={-1} aria-label="Close menu" onClick={() => setNavOpen(false)} />
      )}
      <div id={navId} className={`sidenav${navOpen ? ' sidenav--open' : ''}`}>
        <div className="sidenav__brand">
          <span className="brand">
            <LogoMark />
            <span>PayMesh</span>
          </span>
        </div>
        <nav className="sidenav__nav" aria-label="Main">
          {NAV_GROUPS.map((group) => {
            const headingId = `${navId}-${group.replace(/\s+/g, '-').toLowerCase()}`;
            return (
              <div key={group} className="sidenav__section">
                <p id={headingId} className="sidenav__heading">
                  {group}
                </p>
                <ul aria-labelledby={headingId}>
                  {NAV.filter((n) => n.group === group).map((n) => (
                    <li key={n.to}>
                      <NavLink
                        to={n.to}
                        end={n.end}
                        className={({ isActive }) => `sidenav__link${isActive ? ' sidenav__link--active' : ''}`}
                      >
                        <Glyph name={n.icon} />
                        <span>{n.label}</span>
                      </NavLink>
                    </li>
                  ))}
                </ul>
              </div>
            );
          })}
        </nav>
        {/* The signed-in user and sign out sit at the foot of the sidebar (in the drawer on narrow screens). */}
        <div className="sidenav__user">
          <span className="avatar" aria-hidden="true">
            {initial}
          </span>
          <span className="sidenav__who">
            <span className="sidenav__email" title={user?.email}>
              {user?.email}
            </span>
            {role && <span className="sidenav__role">{humanize(role)}</span>}
          </span>
          <button type="button" className="icon-btn" title="Sign out" onClick={() => void logout()}>
            <Glyph name="logout" size={17} />
            <span className="sr-only">Sign out</span>
          </button>
        </div>
      </div>
      <main id="main" className="main" tabIndex={-1}>
        {/* A new mode or account is a new page: no filter, page number or form of the old one. */}
        <Suspense key={`${tenantId} ${environment}`} fallback={<Loading label="Loading page…" />}>
          <Outlet />
        </Suspense>
      </main>
    </div>
  );
}
