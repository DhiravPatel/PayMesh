import type { ReactNode } from 'react';
import { Link } from 'react-router-dom';
import { Badge } from './Badge';
import { Glyph } from './Icon';
import type { GlyphName } from './Icon';

/** A key-figure tile (Home, subscription revenue): label, big value, icon, and a note, status or link underneath. */
export function Metric({
  label,
  value,
  icon,
  tone,
  to,
  note,
}: {
  label: string;
  value: string;
  icon: GlyphName;
  tone?: 'danger' | 'warning' | 'success';
  to?: string;
  note?: ReactNode;
}) {
  const body = (
    <>
      <span className="metric__label">{label}</span>
      <span className="metric__value">{value}</span>
      <span className="metric__icon">
        <Glyph name={icon} size={20} />
      </span>
      <span className="metric__foot">
        {tone ? (
          <Badge tone={tone}>{tone === 'success' ? 'OK' : tone === 'warning' ? 'Needs attention' : 'Action required'}</Badge>
        ) : (
          <span>{note}</span>
        )}
        {to && (
          <span className="metric__more">
            View <Glyph name="arrow" size={14} />
          </span>
        )}
      </span>
    </>
  );
  return (
    <div className={`metric${tone ? ` metric--${tone}` : ''}`}>
      {to ? (
        <Link to={to} className="metric__link">
          {body}
        </Link>
      ) : (
        <div className="metric__body">{body}</div>
      )}
    </div>
  );
}
