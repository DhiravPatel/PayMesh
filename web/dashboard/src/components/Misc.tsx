import { useId, useState } from 'react';
import type { ReactNode } from 'react';
import { Link } from 'react-router-dom';
import { Button } from './Button';
import { Dialog } from './Dialog';
import { useToast } from './Toasts';
import { formatMoney } from '../lib/money';

export function PageHeader({
  title,
  subtitle,
  actions,
  breadcrumb,
}: {
  title: ReactNode;
  subtitle?: ReactNode;
  actions?: ReactNode;
  breadcrumb?: { to: string; label: string };
}) {
  return (
    <div className="page-header">
      <div>
        {breadcrumb && (
          <nav aria-label="Breadcrumb" className="breadcrumb">
            <Link to={breadcrumb.to}>← {breadcrumb.label}</Link>
          </nav>
        )}
        <h1>{title}</h1>
        {subtitle && <p className="page-header__subtitle">{subtitle}</p>}
      </div>
      {actions && <div className="page-header__actions">{actions}</div>}
    </div>
  );
}

export function Section({ title, children, actions, id }: { title: string; children: ReactNode; actions?: ReactNode; id?: string }) {
  return (
    <section className="card" aria-labelledby={id}>
      <div className="card__header">
        <h2 id={id}>{title}</h2>
        {actions && <div className="card__actions">{actions}</div>}
      </div>
      {children}
    </section>
  );
}

export function DescriptionList({ items }: { items: ReadonlyArray<[ReactNode, ReactNode] | null | false> }) {
  return (
    <dl className="dl">
      {items.filter(Boolean).map((item, i) => {
        const [k, v] = item as [ReactNode, ReactNode];
        return (
          <div key={i} className="dl__row">
            <dt>{k}</dt>
            <dd>{v ?? '—'}</dd>
          </div>
        );
      })}
    </dl>
  );
}

export function Money({ amount, currency }: { amount?: number | null; currency?: string | null }) {
  return <span className="money">{formatMoney(amount ?? null, currency ?? null)}</span>;
}

export function Mono({ children }: { children: ReactNode }) {
  return <code className="mono">{children}</code>;
}

export function CopyButton({ value, label = 'Copy' }: { value: string; label?: string }) {
  const toast = useToast();
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(value);
      toast.success('Copied to clipboard.');
    } catch {
      toast.error('Could not copy. Select the text and copy it manually.');
    }
  };
  return (
    <Button size="sm" onClick={copy} aria-label={`${label}: ${value.length > 40 ? 'value' : value}`}>
      {label}
    </Button>
  );
}

/** Pretty JSON viewer. React escapes all text; no HTML injection. */
export function JsonViewer({ value, label = 'JSON', collapsed = false }: { value: unknown; label?: string; collapsed?: boolean }) {
  const text = JSON.stringify(value, null, 2) ?? 'undefined';
  if (collapsed) {
    return (
      <details className="json-details">
        <summary>{label}</summary>
        <pre className="json" aria-label={label}>
          {text}
        </pre>
      </details>
    );
  }
  return (
    <pre className="json" aria-label={label}>
      {text}
    </pre>
  );
}

/** Shows a secret exactly once with a copy button and explicit acknowledgement. */
export function SecretOnceDialog({
  open,
  onClose,
  title,
  secret,
  description,
}: {
  open: boolean;
  onClose: () => void;
  title: string;
  secret: string | null | undefined;
  description: ReactNode;
}) {
  const [ack, setAck] = useState(false);
  const ackId = useId();
  return (
    <Dialog
      open={open}
      onClose={() => {
        setAck(false);
        onClose();
      }}
      title={title}
      footer={
        <Button
          variant="primary"
          disabled={!ack}
          onClick={() => {
            setAck(false);
            onClose();
          }}
        >
          Done
        </Button>
      }
    >
      <p>{description}</p>
      <p className="callout callout--warning">
        This secret is shown <strong>only once</strong>. PayMesh stores only a verifier and cannot show it again.
      </p>
      <div className="secret-box">
        <code className="mono" data-testid="secret-value">
          {secret}
        </code>
        {secret && <CopyButton value={secret} label="Copy secret" />}
      </div>
      <div className="field field--checkbox">
        <input id={ackId} type="checkbox" checked={ack} onChange={(e) => setAck(e.target.checked)} />
        <label htmlFor={ackId}>I have stored this secret somewhere safe</label>
      </div>
    </Dialog>
  );
}

export function Callout({ tone = 'info', children }: { tone?: 'info' | 'warning' | 'danger'; children: ReactNode }) {
  return <div className={`callout callout--${tone}`}>{children}</div>;
}

export function IdLink({ to, id }: { to: string; id: string }) {
  return (
    <Link to={to} className="mono">
      {id}
    </Link>
  );
}
