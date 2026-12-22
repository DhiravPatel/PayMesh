package connections

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/stamp"
)

// webhookOverdue is how long after the first payment a missing webhook is a fault.
const webhookOverdue = 5 * time.Minute

// Verification is the response of GET /v1/admin/connections/{id}/verification: what the
// connection has proved with real traffic since its credentials or settings last changed.
type Verification struct {
	Object       string      `json:"object"`
	ConnectionID string      `json:"connection_id"`
	Verified     bool        `json:"verified"`
	VerifiedAt   *stamp.Time `json:"verified_at,omitempty"`
	Checks       []Check     `json:"checks"`
	Livemode     bool        `json:"livemode"`
}

// Check is one step: credentials, payment, webhook, status_lookup or refund.
type Check struct {
	Name      string      `json:"name"`
	Status    string      `json:"status"` // passed, pending or failed
	PassedAt  *stamp.Time `json:"passed_at,omitempty"`
	Message   string      `json:"message,omitempty"`
	PaymentID string      `json:"payment_id,omitempty"`
	RefundID  string      `json:"refund_id,omitempty"`
}

const (
	checkPassed  = "passed"
	checkPending = "pending"
	checkFailed  = "failed"
)

// Proved stores what a payment or refund proved (payments.Engine.Proved); only the first proof of
// each check is kept. It reports false when the payment is older than the connection's setup.
func (s *Service) Proved(ctx context.Context, sc db.Scope, p payments.Proof) (bool, error) {
	stored := false
	err := s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		// FOR SHARE waits for a rotation in progress, which then makes this proof too old.
		tag, err := tx.Exec(ctx, `INSERT INTO connection_checks (connection_id, tenant_id, environment, name, passed_at, payment_id, refund_id)
			SELECT id, tenant_id, environment, $4, $5, $6, NULLIF($7,'') FROM provider_connections
			WHERE id=$1 AND tenant_id=$2 AND environment=$3 AND coalesce(setup_changed_at, '-infinity') <= $8 FOR SHARE
			ON CONFLICT (connection_id, name) DO UPDATE SET name=EXCLUDED.name`,
			p.ConnectionID, sc.TenantID, sc.Environment, p.Check, s.now(), p.PaymentID, p.RefundID, p.StartedAt)
		stored = err == nil && tag.RowsAffected() > 0
		return err
	})
	return stored, err
}

// resetChecks forgets what a connection has proved: its credentials or settings changed. The
// caller holds the connection's row lock.
func (s *Service) resetChecks(ctx context.Context, tx db.Tx, sc db.Scope, id string) error {
	if _, err := tx.Exec(ctx, `UPDATE provider_connections SET setup_changed_at=$2 WHERE id=$1 AND tenant_id=$3`, id, s.now(), sc.TenantID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM connection_checks WHERE connection_id=$1 AND tenant_id=$2`, id, sc.TenantID)
	return err
}

// verification reads the checks of a connection. Steps the adapter does not support are left out.
func (s *Service) verification(ctx context.Context, tx db.Tx, c *registry.Conn) (Verification, error) {
	v := Verification{Object: "connection_verification", ConnectionID: c.ID, Livemode: c.Environment == "live"}
	rows, err := tx.Query(ctx, `SELECT name, passed_at, payment_id, coalesce(refund_id,'') FROM connection_checks WHERE connection_id=$1 AND tenant_id=$2`,
		c.ID, c.TenantID)
	if err != nil {
		return v, err
	}
	defer rows.Close()
	passed := map[string]Check{}
	times := map[string]time.Time{}
	for rows.Next() {
		k := Check{Status: checkPassed}
		var at time.Time
		if err := rows.Scan(&k.Name, &at, &k.PaymentID, &k.RefundID); err != nil {
			return v, err
		}
		at = at.UTC()
		k.PassedAt = stamp.Ptr(&at)
		passed[k.Name], times[k.Name] = k, at
	}
	if err := rows.Err(); err != nil {
		return v, err
	}

	paidAt, paid := times[registry.CheckPayment]
	keys := Check{Name: "credentials", Status: checkPending, Message: "The provider has not confirmed the keys yet. Validate them."}
	switch {
	case c.CredentialsStatus == "invalid":
		keys.Status, keys.Message = checkFailed, "The provider refuses the keys. Rotate the credentials."
	case c.CredentialsStatus == "valid" || paid: // a payment went through, so the keys work
		keys.Status, keys.Message = checkPassed, ""
	}
	v.Checks = []Check{keys}
	secretMissing, err := s.webhookSecretMissing(ctx, tx, c)
	if err != nil {
		return v, err
	}
	add := func(supported bool, name, message string) {
		if !supported {
			return
		}
		if k, ok := passed[name]; ok {
			v.Checks = append(v.Checks, k)
			return
		}
		k := Check{Name: name, Status: checkPending, Message: message}
		if name == registry.CheckWebhook && secretMissing {
			k.Message = "Create the webhook in the provider's dashboard, then add its secret here. Until then PayMesh refuses the webhooks."
			v.Checks = append(v.Checks, k)
			return
		}
		if name == registry.CheckWebhook && paid && s.now().Sub(paidAt) > webhookOverdue {
			k.Status = checkFailed
			k.Message = "A payment went through, but the provider's webhook never arrived. Check the webhook URL, the webhook secret and the chosen events in the provider's dashboard."
		}
		v.Checks = append(v.Checks, k)
	}
	if c.Adapter != nil {
		caps, _ := s.reg.Capabilities(ctx, c)
		add(true, registry.CheckPayment, "Make a test payment.")
		add(caps.Webhooks.Supported, registry.CheckWebhook, "Waiting for the provider's webhook about a payment.")
		add(caps.Status.ByProviderReference || caps.Status.ByProviderID, registry.CheckStatusLookup, "PayMesh has not asked the provider about a payment yet.")
		add(caps.Refund.Supported, registry.CheckRefund, "Refund the test payment.")
	}

	v.Verified = c.Adapter != nil
	var last time.Time
	for _, k := range v.Checks {
		v.Verified = v.Verified && k.Status == checkPassed
		if times[k.Name].After(last) {
			last = times[k.Name]
		}
	}
	if v.Verified {
		v.VerifiedAt = stamp.Ptr(&last)
	}
	return v, nil
}

// webhookSecretMissing reports a connection that still waits for the secret the provider issues with
// the webhook.
func (s *Service) webhookSecretMissing(ctx context.Context, tx db.Tx, c *registry.Conn) (bool, error) {
	if c.Adapter == nil || c.Adapter.Manifest == nil {
		return false, nil
	}
	for _, f := range c.Adapter.Manifest.Credentials {
		if f.AfterWebhook {
			fields, err := s.vault.SecretFields(ctx, tx, registry.SecretRef(c))
			return err == nil && !slices.Contains(fields, f.Name), err
		}
	}
	return false, nil
}

func (s *Service) getVerification(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeConnectionsRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Connection)
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var v Verification
	err = s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		c, err := s.loadTx(ctx, tx, sc, id)
		if err != nil {
			return err
		}
		v, err = s.verification(ctx, tx, c)
		return err
	})
	if err != nil {
		return err
	}
	httpx.OK(w, v)
	return nil
}

// State is what the go-live check needs to know about one connection.
type State struct {
	ID                string
	Name              string
	Adapter           string
	Status            string
	CredentialsStatus string
	Verified          bool
	// OpenChecks are the steps of the connection check that have not passed yet.
	OpenChecks []string
}

// States reads the connections of a scope with their connection check, in routing order.
func (s *Service) States(ctx context.Context, tx db.Tx, sc db.Scope) ([]State, error) {
	list, err := s.reg.ListScope(ctx, tx, sc)
	if err != nil {
		return nil, err
	}
	out := make([]State, 0, len(list))
	for _, c := range list {
		v, err := s.verification(ctx, tx, c)
		if err != nil {
			return nil, err
		}
		name := c.DisplayName
		if name == "" {
			name = c.AdapterCode
		}
		out = append(out, State{ID: c.ID, Name: name, Adapter: c.AdapterCode, Status: c.Status,
			CredentialsStatus: c.CredentialsStatus, Verified: v.Verified, OpenChecks: nonNil(openChecks(v))})
	}
	return out, nil
}
