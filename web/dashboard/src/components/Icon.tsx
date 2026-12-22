import type { ReactElement } from 'react';

export type Tone = 'success' | 'danger' | 'warning' | 'info' | 'neutral' | 'live';

/**
 * Small decorative status icons. Always paired with visible text (status is never conveyed
 * by colour or icon alone), hence aria-hidden.
 */
export function StatusIcon({ tone }: { tone: Tone }) {
  const common = { width: 14, height: 14, viewBox: '0 0 16 16', 'aria-hidden': true, focusable: false, className: 'icon' } as const;
  switch (tone) {
    case 'success':
      return (
        <svg {...common}>
          <circle cx="8" cy="8" r="7" fill="none" stroke="currentColor" strokeWidth="1.6" />
          <path d="M4.8 8.2l2.1 2.1 4.3-4.6" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" />
        </svg>
      );
    case 'danger':
      return (
        <svg {...common}>
          <circle cx="8" cy="8" r="7" fill="none" stroke="currentColor" strokeWidth="1.6" />
          <path d="M5.5 5.5l5 5M10.5 5.5l-5 5" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" />
        </svg>
      );
    case 'warning':
    case 'live':
      return (
        <svg {...common}>
          <path d="M8 1.5L15 14H1z" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinejoin="round" />
          <path d="M8 6v4" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" />
          <circle cx="8" cy="12" r="0.9" fill="currentColor" />
        </svg>
      );
    case 'info':
      return (
        <svg {...common}>
          <circle cx="8" cy="8" r="7" fill="none" stroke="currentColor" strokeWidth="1.6" />
          <path d="M8 7.2v4" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" />
          <circle cx="8" cy="4.8" r="0.9" fill="currentColor" />
        </svg>
      );
    default:
      return (
        <svg {...common}>
          <circle cx="8" cy="8" r="6" fill="none" stroke="currentColor" strokeWidth="1.6" strokeDasharray="3 2" />
        </svg>
      );
  }
}

export type GlyphName =
  | 'home'
  | 'payments'
  | 'refunds'
  | 'invoices'
  | 'disputes'
  | 'links'
  | 'pages'
  | 'qr'
  | 'bank'
  | 'split'
  | 'batches'
  | 'alerts'
  | 'customers'
  | 'mandates'
  | 'subscriptions'
  | 'providers'
  | 'routing'
  | 'risk'
  | 'webhooks'
  | 'reconciliation'
  | 'payouts'
  | 'analytics'
  | 'reports'
  | 'developers'
  | 'settings'
  | 'volume'
  | 'rate'
  | 'question'
  | 'breaker'
  | 'menu'
  | 'inbox'
  | 'arrow'
  | 'logout'
  | 'phone'
  | 'key'
  | 'flag';

const GLYPHS: Record<GlyphName, ReactElement> = {
  phone: (
    <>
      <rect x="6" y="2" width="12" height="20" rx="2.5" />
      <path d="M11 18.5h2" />
    </>
  ),
  key: (
    <>
      <circle cx="7.5" cy="15.5" r="4.5" />
      <path d="m10.7 12.3 9.3-9.3M16 7l3 3M18.5 4.5l1.5 1.5" />
    </>
  ),
  flag: <path d="M5 21V4M5 4h11l-2 4 2 4H5" />,
  home: <path d="M3 10.5 12 3l9 7.5V20a1 1 0 0 1-1 1h-5v-7H9v7H4a1 1 0 0 1-1-1z" />,
  payments: (
    <>
      <rect x="2" y="5" width="20" height="14" rx="2.5" />
      <path d="M2 10h20M6 15h4" />
    </>
  ),
  refunds: (
    <>
      <path d="M3 4v6h6" />
      <path d="M3.5 15a9 9 0 1 0 2.1-9.4L3 10" />
    </>
  ),
  invoices: (
    <>
      <path d="M6 2h8.5L19 6.5V21a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V3a1 1 0 0 1 1-1z" />
      <path d="M14 2v5h5M9 12h6M9 16h6" />
    </>
  ),
  disputes: (
    <>
      <path d="M5 15s1-1 4-1 4.5 2 7.5 2 3.5-1 3.5-1V4s-.5 1-3.5 1S12 3 9 3 5 4 5 4z" />
      <path d="M5 22V4" />
    </>
  ),
  links: (
    <>
      <path d="M10 13a5 5 0 0 0 7.5.5l3-3a5 5 0 0 0-7-7l-1.7 1.7" />
      <path d="M14 11a5 5 0 0 0-7.5-.5l-3 3a5 5 0 0 0 7 7l1.7-1.7" />
    </>
  ),
  pages: (
    <>
      <rect x="3" y="3" width="18" height="18" rx="2.5" />
      <path d="M3 8.5h18M7 13h10M7 17h5" />
    </>
  ),
  qr: (
    <>
      <rect x="3" y="3" width="7" height="7" rx="1.5" />
      <rect x="14" y="3" width="7" height="7" rx="1.5" />
      <rect x="3" y="14" width="7" height="7" rx="1.5" />
      <path d="M14 14h3v3M21 14v.01M14 21h3M20 17v4M17 20.5h.01" />
    </>
  ),
  bank: (
    <>
      <path d="M3 9.5 12 4l9 5.5" />
      <path d="M3 9.5h18M5 20h14M6 12.5v5M10 12.5v5M14 12.5v5M18 12.5v5" />
    </>
  ),
  split: (
    <>
      <circle cx="5" cy="12" r="2" />
      <path d="M7 12h4c2 0 3-1.5 4-3.5S17 5 19 5h2M11 12c2 0 3 1.5 4 3.5s2 3.5 4 3.5h2" />
      <path d="m18.5 2.5 2.5 2.5-2.5 2.5M18.5 16.5l2.5 2.5-2.5 2.5" />
    </>
  ),
  batches: <path d="M9 6h12M9 12h12M9 18h12M3.5 6h1M3.5 12h1M3.5 18h1" />,
  alerts: (
    <>
      <path d="M18 8a6 6 0 0 0-12 0c0 7-3 9-3 9h18s-3-2-3-9" />
      <path d="M13.7 21a2 2 0 0 1-3.4 0" />
    </>
  ),
  customers: (
    <>
      <path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2" />
      <circle cx="9" cy="7" r="4" />
      <path d="M22 21v-2a4 4 0 0 0-3-3.87M16 3.13a4 4 0 0 1 0 7.75" />
    </>
  ),
  subscriptions: (
    <>
      <rect x="3" y="4" width="18" height="17" rx="2" />
      <path d="M3 9h18M8 2v4M16 2v4" />
      <path d="m9 15 2 2 4-4" />
    </>
  ),
  mandates: (
    <>
      <path d="m17 2 4 4-4 4" />
      <path d="M3 11v-1a4 4 0 0 1 4-4h14" />
      <path d="m7 22-4-4 4-4" />
      <path d="M21 13v1a4 4 0 0 1-4 4H3" />
    </>
  ),
  providers: (
    <>
      <path d="m12 2 10 5-10 5L2 7z" />
      <path d="m2 12 10 5 10-5" />
      <path d="m2 17 10 5 10-5" />
    </>
  ),
  routing: (
    <>
      <path d="M16 3h5v5" />
      <path d="M4 20 21 3" />
      <path d="M21 16v5h-5" />
      <path d="m15 15 6 6" />
      <path d="m4 4 5 5" />
    </>
  ),
  risk: (
    <>
      <path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z" />
      <path d="m9 12 2 2 4-4" />
    </>
  ),
  webhooks: <path d="M13 2 3 14h9l-1 8 10-12h-9z" />,
  payouts: <path d="M3 21h18M4 10h16M12 3 4 7v3h16V7zM6 10v8M10 10v8M14 10v8M18 10v8" />,
  reconciliation: (
    <>
      <path d="m9 11 3 3L22 4" />
      <path d="M21 12v7a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11" />
    </>
  ),
  analytics: <path d="M18 20V10M12 20V4M6 20v-6" />,
  reports: (
    <>
      <rect x="3" y="5" width="18" height="14" rx="2" />
      <path d="m3 7 9 6 9-6" />
    </>
  ),
  developers: (
    <>
      <path d="m16 18 6-6-6-6" />
      <path d="m8 6-6 6 6 6" />
    </>
  ),
  settings: <path d="M4 21v-7M4 10V3M12 21v-9M12 8V3M20 21v-5M20 12V3M1 14h6M9 8h6M17 16h6" />,
  volume: (
    <>
      <path d="M12 1v22" />
      <path d="M17 5H9.5a3.5 3.5 0 0 0 0 7h5a3.5 3.5 0 0 1 0 7H6" />
    </>
  ),
  rate: (
    <>
      <path d="m23 6-9.5 9.5-5-5L1 18" />
      <path d="M17 6h6v6" />
    </>
  ),
  question: (
    <>
      <circle cx="12" cy="12" r="10" />
      <path d="M9.1 9a3 3 0 0 1 5.8 1c0 2-3 3-3 3" />
      <path d="M12 17h.01" />
    </>
  ),
  breaker: (
    <>
      <path d="M18.4 6.6a9 9 0 1 1-12.8 0" />
      <path d="M12 2v10" />
    </>
  ),
  menu: <path d="M3 6h18M3 12h18M3 18h18" />,
  inbox: (
    <>
      <path d="M22 12h-6l-2 3h-4l-2-3H2" />
      <path d="M5.5 5.1 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.5-6.9A2 2 0 0 0 16.8 4H7.2a2 2 0 0 0-1.7 1.1z" />
    </>
  ),
  arrow: <path d="M5 12h14M13 6l6 6-6 6" />,
  logout: (
    <>
      <path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4" />
      <path d="m16 17 5-5-5-5" />
      <path d="M21 12H9" />
    </>
  ),
};

/** Decorative line icon (navigation, metric tiles, empty states). Always paired with text. */
export function Glyph({ name, size = 18 }: { name: GlyphName; size?: number }) {
  return (
    <svg
      className="nav-icon"
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.8"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      focusable="false"
    >
      {GLYPHS[name]}
    </svg>
  );
}

/** The PayMesh mark: an "M" drawn as a mesh of connected nodes. Decorative; the name is text. */
export function LogoMark({ size = 30 }: { size?: number }) {
  return (
    <span className="brand__mark" style={{ width: size, height: size }} aria-hidden="true">
      <svg width={size * 0.62} height={size * 0.62} viewBox="0 0 24 24" fill="none" focusable="false">
        <path d="M5 19V6l7 8 7-8v13" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" />
        <circle cx="5" cy="6" r="2.3" fill="currentColor" />
        <circle cx="19" cy="6" r="2.3" fill="currentColor" />
        <circle cx="12" cy="14" r="2.3" fill="currentColor" />
      </svg>
    </span>
  );
}
