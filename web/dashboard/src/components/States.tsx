import type { ReactNode } from 'react';
import { Button } from './Button';
import { Glyph, StatusIcon } from './Icon';
import { isApiError } from '../api/errors';

export function EmptyState({ title, children, action }: { title: string; children?: ReactNode; action?: ReactNode }) {
  return (
    <div className="empty-state">
      <span className="empty-state__icon">
        <Glyph name="inbox" size={22} />
      </span>
      <h3>{title}</h3>
      {children && <div className="empty-state__body">{children}</div>}
      {action && <div className="empty-state__action">{action}</div>}
    </div>
  );
}

export function Loading({ label = 'Loading…' }: { label?: string }) {
  return (
    <div className="loading" role="status" aria-live="polite">
      <span className="spinner" aria-hidden="true" />
      <span>{label}</span>
    </div>
  );
}

export function ErrorState({ error, onRetry, title = 'Could not load this data' }: { error: unknown; onRetry?: () => void; title?: string }) {
  const msg = error instanceof Error ? error.message : 'Unexpected error.';
  const reqId = isApiError(error) ? error.requestId : null;
  const code = isApiError(error) ? error.code : null;
  return (
    <div className="error-state" role="alert">
      <StatusIcon tone="danger" />
      <div>
        <h3>{title}</h3>
        <p>{msg}</p>
        {(code || reqId) && (
          <p className="muted small">
            {code && <>Code: <code>{code}</code> </>}
            {reqId && <>Request ID: <code>{reqId}</code></>}
          </p>
        )}
        {onRetry && (
          <Button size="sm" onClick={onRetry}>
            Retry
          </Button>
        )}
      </div>
    </div>
  );
}

interface QueryLike {
  isPending: boolean;
  isError: boolean;
  data?: unknown;
  error: unknown;
  refetch: () => unknown;
}

/** Renders the loading / error / empty states of a query, otherwise its children. A failed refresh keeps what is shown. */
export function QueryState({
  query,
  isEmpty,
  empty,
  children,
  loadingLabel,
}: {
  query: QueryLike;
  isEmpty?: boolean;
  empty?: ReactNode;
  children: ReactNode;
  loadingLabel?: string;
}) {
  if (query.isPending) return <Loading label={loadingLabel} />;
  if (query.isError && query.data === undefined) return <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  if (isEmpty) return <>{empty ?? <EmptyState title="Nothing here yet" />}</>;
  return <>{children}</>;
}

export function Pagination({
  page,
  hasPrev,
  hasNext,
  onPrev,
  onNext,
  isFetching,
  label = 'Pagination',
}: {
  page: number;
  hasPrev: boolean;
  hasNext: boolean;
  onPrev: () => void;
  onNext: () => void;
  isFetching?: boolean;
  label?: string;
}) {
  if (!hasPrev && !hasNext) return null;
  return (
    <nav className="pagination" aria-label={label}>
      <Button size="sm" onClick={onPrev} disabled={!hasPrev}>
        ← Previous
      </Button>
      <span aria-live="polite">
        Page {page}
        {isFetching ? ' (loading…)' : ''}
      </span>
      <Button size="sm" onClick={onNext} disabled={!hasNext}>
        Next →
      </Button>
    </nav>
  );
}
