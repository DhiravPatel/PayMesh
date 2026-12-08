package connections

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/stamp"
)

// emitted returns the connection's events as "type data", oldest first.
func (h *harness) emitted(id string) (out []string) {
	h.t.Helper()
	if err := h.d.TenantRead(context.Background(), h.s, func(tx db.Tx) error {
		rows, err := tx.Query(context.Background(), `SELECT type, coalesce(extra, '{}') FROM outbox_events WHERE tenant_id=$1 AND object_id=$2 ORDER BY sequence`, h.s.TenantID, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var typ string
			var data json.RawMessage
			if err := rows.Scan(&typ, &data); err != nil {
				return err
			}
			out = append(out, typ+" "+string(data))
		}
		return rows.Err()
	}); err != nil {
		h.t.Fatal(err)
	}
	return out
}

func (h *harness) sandboxConn() string {
	h.t.Helper()
	code, c := h.do(keyPrincipal(h.s.TenantID, "test"), "POST", "/v1/admin/connections", map[string]any{"provider": "sandbox"})
	if code != 201 {
		h.t.Fatalf("create: %d %v", code, c)
	}
	return c["id"].(string)
}

// A live call with refused credentials marks the connection and emits
// connection.credentials_invalid once; a later success clears the mark.
func TestCredentialsSeen(t *testing.T) {
	h := newHarness(t)
	id, ctx := h.sandboxConn(), context.Background()
	now := time.Now()
	h.svc.nowFn = func() time.Time { return now }
	status := func() string {
		c, err := h.reg.Get(ctx, h.s, id)
		if err != nil {
			t.Fatal(err)
		}
		return c.CredentialsStatus
	}
	see := func(accepted bool, want string, events int) {
		t.Helper()
		if err := h.svc.CredentialsSeen(ctx, h.s, id, accepted); err != nil {
			t.Fatal(err)
		}
		if got := status(); got != want {
			t.Errorf("credentials_status %s, want %s", got, want)
		}
		if evs := h.emitted(id); len(evs) != events {
			t.Errorf("%d events, want %d: %v", len(evs), events, evs)
		}
	}
	see(true, "valid", 0)
	see(false, "invalid", 1)
	see(false, "invalid", 1)
	see(true, "invalid", 1) // the provider answers both ways: no flapping
	now = now.Add(recoverAfter + time.Second)
	see(true, "valid", 1)
	see(false, "invalid", 2)
	if ev := h.emitted(id)[0]; !strings.HasPrefix(ev, EventCredentialsInvalid) {
		t.Errorf("event %s", ev)
	}
	if err := h.svc.CredentialsSeen(ctx, h.s, "conn_gone", false); err != nil {
		t.Errorf("a deleted connection: %v", err)
	}
}

// The event carries which method changed, and how (checked against the contract by the harness).
func TestHealthChangedEvent(t *testing.T) {
	h := newHarness(t)
	id := h.sandboxConn()
	if err := h.d.Tenant(context.Background(), h.s, func(tx db.Tx) error {
		return h.svc.HealthChanged(context.Background(), tx, h.s, id, HealthChange{Method: sdk.MethodUPI, State: "open", PreviousState: "closed", Since: stamp.At(time.Now())})
	}); err != nil {
		t.Fatal(err)
	}
	if evs := h.emitted(id); len(evs) != 1 || !strings.HasPrefix(evs[0], EventHealthChanged) || !strings.Contains(strings.ReplaceAll(evs[0], " ", ""), `"previous_state":"closed"`) {
		t.Fatalf("events %v", evs)
	}
}

// Documented fields that were refused or missing.
func TestConnectionOperationsMatchTheContract(t *testing.T) {
	h := newHarness(t)
	p := keyPrincipal(h.s.TenantID, "test")
	base := "/v1/admin/connections/" + h.sandboxConn()
	id := strings.TrimPrefix(base, "/v1/admin/connections/")
	if code, out := h.do(p, "POST", base+"/validate", nil); code != 200 || out["connection_id"] != id || out["validated_at"] == nil {
		t.Errorf("validate: %d %v", code, out)
	}
	if code, out := h.do(p, "GET", base+"/capabilities", nil); code != 200 || out["adapter"] == nil || out["capabilities"] == nil {
		t.Errorf("capabilities: %d %v", code, out)
	}
	if code, out := h.do(p, "POST", base+"/health/override", map[string]any{"method": "upi", "state": "forced_open", "reason": "bank outage"}); code != 200 {
		t.Errorf("override with a reason: %d %v", code, out)
	}
	var n int
	if err := h.d.System(context.Background(), func(tx db.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND details::text LIKE '%bank outage%'`, h.s.TenantID).Scan(&n)
	}); err != nil || n != 1 {
		t.Errorf("the reason is in %d audit events, %v", n, err)
	}
}
