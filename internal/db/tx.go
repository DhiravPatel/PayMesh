package db

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// hookTx is the transaction handed to callbacks. It saves round trips to the database, which are
// most of a payment's latency when PostgreSQL runs on another host: BEGIN and the tenant scope are
// sent with the first statement, and writes queued with Later with the statement after them or
// with COMMIT. It also holds the functions to run after the commit. Every attempt of a retried
// transaction gets its own, so what an attempt that was rolled back registered is forgotten.
type hookTx struct {
	Tx    // nil until the first statement is sent
	conn  *pgx.Conn
	opts  pgx.TxOptions
	scope statement

	queued []statement
	// lost is why BEGIN or queued writes failed. The transaction then only returns this error and
	// cannot commit, even if the caller ignored the error of the statement they were sent with.
	lost error

	after   []func()
	wakeups *wakeups
}

type statement struct {
	sql  string
	args []any
}

// Later queues a write whose result nobody needs. Its error is returned by the next statement of
// tx, or fails the commit: use it only for writes that fail the whole transaction anyway, never
// where the caller handles a conflict.
func Later(ctx context.Context, tx Tx, sql string, args ...any) error {
	if h, ok := tx.(*hookTx); ok {
		h.queued = append(h.queued, statement{sql, args})
		return nil
	}
	_, err := tx.Exec(ctx, sql, args...)
	return err
}

// send sends what is waiting, followed by the given statements, and reads the results of what was
// waiting. The caller reads the rest and closes the results.
func (h *hookTx) send(ctx context.Context, then ...statement) (pgx.BatchResults, error) {
	if h.lost != nil {
		return nil, h.lost
	}
	b := &pgx.Batch{}
	if h.Tx == nil {
		b.BeginTx(h.opts)
		b.Queue(h.scope.sql, h.scope.args...)
	}
	for _, s := range h.queued {
		b.Queue(s.sql, s.args...)
	}
	h.queued = nil
	waiting := b.Len()
	for _, s := range then {
		b.Queue(s.sql, s.args...)
	}
	var res pgx.BatchResults
	if h.Tx == nil {
		res = h.conn.SendBatch(ctx, b)
		h.Tx = res.Tx()
	} else {
		res = h.Tx.SendBatch(ctx, b)
	}
	for range waiting {
		if _, h.lost = res.Exec(); h.lost != nil {
			_ = res.Close()
			return nil, h.lost
		}
	}
	return res, nil
}

// idle reports that nothing waits to be sent, so a statement can go out by itself.
func (h *hookTx) idle() bool { return h.Tx != nil && len(h.queued) == 0 && h.lost == nil }

// flush sends what is waiting.
func (h *hookTx) flush(ctx context.Context) error {
	if h.idle() {
		return nil
	}
	res, err := h.send(ctx)
	if err != nil {
		return err
	}
	h.lost = res.Close()
	return h.lost
}

// commit commits, together with the writes still queued. A transaction without a statement never
// reached the server.
func (h *hookTx) commit(ctx context.Context) error {
	switch {
	case h.lost != nil:
		return h.lost
	case h.Tx == nil && len(h.queued) == 0:
		return nil
	case len(h.queued) == 0:
		return h.Tx.Commit(ctx)
	}
	res, err := h.send(ctx, statement{sql: "commit"})
	if err != nil {
		return err
	}
	tag, err := res.Exec()
	if cerr := res.Close(); err == nil {
		err = cerr
	}
	if err == nil && tag.String() == "ROLLBACK" {
		err = pgx.ErrTxCommitRollback
	}
	return err
}

// rollback ends a transaction that did not commit.
func (h *hookTx) rollback(ctx context.Context) {
	if h.Tx != nil && !h.conn.IsClosed() && h.conn.PgConn().TxStatus() != 'I' {
		_ = h.Tx.Rollback(ctx)
	}
}

func (h *hookTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if len(args) == 0 { // may be several statements, which batches do not support
		if err := h.flush(ctx); err != nil {
			return pgconn.CommandTag{}, err
		}
		return h.Tx.Exec(ctx, sql)
	}
	if alone, err := h.alone(ctx, args); err != nil {
		return pgconn.CommandTag{}, err
	} else if alone {
		return h.Tx.Exec(ctx, sql, args...)
	}
	res, err := h.send(ctx, statement{sql, args})
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	tag, err := res.Exec()
	if cerr := res.Close(); err == nil {
		err = cerr
	}
	return tag, err
}

func (h *hookTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if alone, err := h.alone(ctx, args); err != nil {
		return nil, err
	} else if alone {
		return h.Tx.Query(ctx, sql, args...)
	}
	res, err := h.send(ctx, statement{sql, args})
	if err != nil {
		return nil, err
	}
	rows, err := res.Query()
	if err != nil {
		_ = res.Close()
		return nil, err
	}
	return &batchRows{Rows: rows, res: res}, nil
}

func (h *hookTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if h.idle() {
		return h.Tx.QueryRow(ctx, sql, args...)
	}
	rows, err := h.Query(ctx, sql, args...)
	return row{rows, err}
}

// alone reports that the statement must go out by itself: nothing is waiting, or its arguments
// start with a pgx option, which batches do not support (what is waiting is then sent first).
func (h *hookTx) alone(ctx context.Context, args []any) (bool, error) {
	if len(args) > 0 {
		switch args[0].(type) {
		case pgx.QueryExecMode, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
			return true, h.flush(ctx)
		}
	}
	return h.idle(), nil
}

func (h *hookTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	if err := h.flush(ctx); err != nil {
		return pgx.FailedBatchResults(b, err)
	}
	return h.Tx.SendBatch(ctx, b)
}

func (h *hookTx) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, src pgx.CopyFromSource) (int64, error) {
	if err := h.flush(ctx); err != nil {
		return 0, err
	}
	return h.Tx.CopyFrom(ctx, table, columns, src)
}

// Begin starts a savepoint. What was queued before it is not undone with it.
func (h *hookTx) Begin(ctx context.Context) (Tx, error) {
	if err := h.flush(ctx); err != nil {
		return nil, err
	}
	return h.Tx.Begin(ctx)
}

func (h *hookTx) Prepare(ctx context.Context, name, sql string) (*pgconn.StatementDescription, error) {
	if err := h.flush(ctx); err != nil {
		return nil, err
	}
	return h.Tx.Prepare(ctx, name, sql)
}

var errManaged = errors.New("db: the transaction ends when its function returns")

// Commit and Rollback belong to Tenant, TenantRead and System.
func (h *hookTx) Commit(context.Context) error   { return errManaged }
func (h *hookTx) Rollback(context.Context) error { return errManaged }

// batchRows are the rows of the last statement of a batch. Like the rows of a single query, they
// free the connection when they are closed, read to the end or fail to scan.
type batchRows struct {
	pgx.Rows
	res pgx.BatchResults
	err error
}

func (r *batchRows) Close() {
	r.Rows.Close()
	if r.res != nil {
		r.err = r.res.Close()
		r.res = nil
	}
}

func (r *batchRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.Close()
	return false
}

func (r *batchRows) Err() error {
	if err := r.Rows.Err(); err != nil {
		return err
	}
	return r.err
}

func (r *batchRows) Scan(dest ...any) error {
	err := r.Rows.Scan(dest...)
	if err != nil {
		r.Close()
	}
	return err
}

func (r *batchRows) Values() ([]any, error) {
	v, err := r.Rows.Values()
	if err != nil {
		r.Close()
	}
	return v, err
}

// row is the first of rows, with the errors of pgx's own Row.
type row struct {
	rows pgx.Rows
	err  error
}

func (r row) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	defer r.rows.Close()
	if !r.rows.Next() {
		if err := r.rows.Err(); err != nil {
			return err
		}
		return pgx.ErrNoRows
	}
	if err := r.rows.Scan(dest...); err != nil {
		return err
	}
	r.rows.Close()
	return r.rows.Err()
}
