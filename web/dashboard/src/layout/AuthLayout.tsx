import type { ReactNode } from 'react';
import { Glyph, LogoMark } from '../components/Icon';
import type { GlyphName } from '../components/Icon';

const POINTS: { icon: GlyphName; title: string; text: string }[] = [
  { icon: 'routing', title: 'Smart routing and failover', text: 'Rules, weights and circuit breakers decide where each payment goes.' },
  { icon: 'payments', title: 'One timeline per payment', text: 'Every attempt, webhook and status inquiry, in order, with the reason.' },
  { icon: 'risk', title: 'A sandbox for the hard cases', text: 'Simulate declines, timeouts and late successes before you go live.' },
];

/**
 * Layout of the signed-out pages (sign in, accept invitation): the form card, and on wide screens
 * a brand panel beside it. The form comes first in the document so it is first for keyboard and
 * screen-reader users; the panel is moved to the left visually.
 */
export function AuthLayout({ title, lead, children, footer }: { title: string; lead?: ReactNode; children: ReactNode; footer?: ReactNode }) {
  return (
    <div className="login">
      <main className="login__main" id="main">
        <div className="login__card">
          <p className="brand brand--dark">
            <LogoMark />
            <span>PayMesh</span>
          </p>
          <h1>{title}</h1>
          {lead && <p className="login__lead">{lead}</p>}
          {children}
          {footer && <p className="login__foot">{footer}</p>}
        </div>
      </main>
      <aside className="login__aside" aria-label="About PayMesh">
        <span className="brand">
          <LogoMark size={34} />
          <span>PayMesh</span>
        </span>
        <div className="login__pitch">
          <p className="login__headline">Run every payment provider through one API.</p>
          <p>
            PayMesh routes each payment to the best connection, fails over when a provider is down, and keeps one record of
            what happened.
          </p>
        </div>
        <ul className="login__points">
          {POINTS.map((p) => (
            <li key={p.title}>
              <Glyph name={p.icon} size={20} />
              <span>
                <strong>{p.title}</strong>
                {p.text}
              </span>
            </li>
          ))}
        </ul>
      </aside>
    </div>
  );
}
