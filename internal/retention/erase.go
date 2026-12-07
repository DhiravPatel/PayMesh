package retention

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/payments"
)

// JobEraseCopies completes a customer erasure that stopped after the customer was anonymised.
const JobEraseCopies = "customers.erase_copies"

const (
	// eraseTimeout bounds the removal of one customer's copies by Erase.
	eraseTimeout = 10 * time.Minute
	// eraseCopiesDelay is when JobEraseCopies takes over; Erase has ended by then.
	eraseCopiesDelay = eraseTimeout + 5*time.Minute
)

// Eraser erases customers (09 §9.6). DELETE /v1/customers/{id} and the retention job both use
// it, so both remove every copy.
type Eraser struct {
	DB        *db.DB
	Customers *customers.Store
	// Payments removes the copies outside the customer row (payments, checkout sessions,
	// mandates, stored responses, request logs, blocklist display values). May be nil.
	Payments *payments.Engine
	Log      *slog.Logger
}

// EraseParams are the caller's parts of the transaction that anonymises the customer.
type EraseParams struct {
	// Check, when set, runs first; its error stops the erasure with nothing changed.
	Check func(ctx context.Context, tx db.Tx) error
	// Audit writes the customer.anonymised event.
	Audit func(ctx context.Context, tx db.Tx) error
}

// Erase anonymises a customer and then removes the copies of its personal data, in batches that
// commit one by one; a caller that goes away does not stop it. The job that completes an
// interrupted erasure is queued with the anonymisation, and repeating Erase completes it too.
// The customer is returned once it is anonymised, also with an error from removing the copies.
func (e *Eraser) Erase(ctx context.Context, sc db.Scope, id string, p EraseParams) (c *customers.Customer, sum payments.ErasureSummary, err error) {
	err = e.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		if p.Check != nil {
			if err := p.Check(ctx, tx); err != nil {
				return err
			}
		}
		before, after, err := e.Customers.Erase(ctx, tx, sc, id)
		if err != nil {
			return err
		}
		c = after
		if e.Payments != nil {
			if _, err := e.Payments.EraseSubjectLists(ctx, tx, sc, before); err != nil {
				return err
			}
			if err := jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobEraseCopies, TenantID: sc.TenantID, Environment: sc.Environment,
				Payload: eraseCopiesJob{CustomerID: id}, RunAt: time.Now().Add(eraseCopiesDelay), UniqueKey: eraseCopiesKey(id)}); err != nil {
				return err
			}
		}
		return p.Audit(ctx, tx) // last: it holds the global lock of the audit chain
	})
	if err != nil {
		return nil, sum, err
	}
	if e.Payments == nil {
		return c, sum, nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), eraseTimeout)
	defer cancel()
	if sum, err = e.Payments.EraseCustomerData(ctx, sc, id); err != nil {
		return c, sum, err
	}
	// Not needed any more, also when it failed before. Left over, it would find nothing to do.
	if err := e.DB.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM jobs WHERE unique_key=$1 AND (claimed_until IS NULL OR claimed_until < now())`, eraseCopiesKey(id))
		return err
	}); err != nil {
		e.Log.Warn("could not remove a finished customer erasure job", "customer_id", id, "error", err)
	}
	return c, sum, nil
}

type eraseCopiesJob struct {
	CustomerID string `json:"customer_id"`
}

func eraseCopiesKey(id string) string { return JobEraseCopies + ":" + id }

// handleEraseCopies runs JobEraseCopies. It only touches customers that are already anonymised:
// a job alone never decides that a customer is erased.
func (e *Eraser) handleEraseCopies(ctx context.Context, j *jobs.Job) error {
	var p eraseCopiesJob
	if err := j.Decode(&p); err != nil {
		return &jobs.Permanent{Err: err}
	}
	sc, ok := j.Scope()
	if !ok || p.CustomerID == "" {
		return &jobs.Permanent{Err: errors.New("the job names no customer or tenant")}
	}
	var anonymised bool
	err := e.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT anonymised_at IS NOT NULL FROM customers WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
			p.CustomerID, sc.TenantID, sc.Environment).Scan(&anonymised)
	})
	if errors.Is(db.NotFound(err), db.ErrNotFound) || (err == nil && !anonymised) {
		return &jobs.Permanent{Err: fmt.Errorf("customer %s is not an anonymised customer of the job's tenant", p.CustomerID)}
	}
	if err != nil {
		return err
	}
	sum, err := e.Payments.EraseCustomerData(ctx, sc, p.CustomerID)
	if err == nil {
		e.Log.Info("interrupted customer erasure completed", "tenant_id", sc.TenantID, "environment", sc.Environment,
			"customer_id", p.CustomerID, "payments", sum.Payments)
	}
	return err
}
