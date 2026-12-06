package scenario

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
)

// step runs one step and settles background work after actions.
func (v *env) step(ctx context.Context, st Step) error {
	args, _ := st.Arg.(map[string]any)
	var err error
	switch st.Kind {
	case "create_payment":
		err = v.createPayment(ctx, args)
	case "confirm":
		err = v.withPayment(func(id string) error {
			cp := payments.ConfirmParams{}
			if m, ok := args["payment_method"]; ok {
				pm, perr := method(m)
				if perr != nil {
					return perr
				}
				cp.Method = pm
			}
			_, e := v.e.Confirm(ctx, v.s, id, cp)
			return e
		})
	case "capture":
		err = v.withPayment(func(id string) error {
			var amt *int64
			if a, ok := num(args["amount"]); ok {
				amt = &a
			}
			final := true
			if f, ok := args["final"].(bool); ok {
				final = f
			}
			_, e := v.e.Capture(ctx, v.s, id, amt, final)
			return e
		})
	case "cancel":
		err = v.withPayment(func(id string) error {
			reason, _ := args["reason"].(string)
			if reason == "" {
				reason = "requested_by_customer"
			}
			_, e := v.e.Cancel(ctx, v.s, id, reason)
			return e
		})
	case "refund":
		err = v.withPayment(func(id string) error {
			rp := payments.RefundParams{PaymentID: id, Reason: "requested_by_customer", IdempotencyKey: ids.New("scn_")}
			if a, ok := num(args["amount"]); ok {
				rp.Amount = &a
			}
			if s, ok := args["speed"].(string); ok {
				rp.Speed = s
			}
			r, e := v.e.CreateRefund(ctx, v.s, rp)
			if e == nil {
				v.refund = r.ID
			}
			return e
		})
	case "cancel_refund":
		if v.refund == "" {
			return errors.New("no refund yet: refund first")
		}
		_, err = v.e.CancelRefund(ctx, v.s, v.refund)
	case "sync":
		err = v.withPayment(func(id string) error { _, e := v.e.Sync(ctx, v.s, id); return e })
	case "advance_clock":
		s, _ := st.Arg.(string) // validated by Parse
		d, err := time.ParseDuration(s)
		if err != nil {
			return err
		}
		v.offset.Add(int64(d))
		if _, e := v.sbx.AdvanceClock(ctx, v.s.TenantID, d); e != nil {
			return e
		}
	case "settle":
	case "provider":
		return v.provider(ctx, st)
	case "customer":
		action, _ := st.Arg.(string) // validated by Parse
		err = v.simAct(ctx, "", action)
	case "expect":
		want, _ := st.Arg.(map[string]any) // validated by Parse
		return v.expect(ctx, want)
	}
	if want, ok := st.Opts["expect_error"].(string); ok {
		ae, isAPI := apierr.As(err)
		switch {
		case err == nil:
			return fmt.Errorf("expected error %s, the step succeeded", want)
		case !isAPI || ae.Code != want:
			return fmt.Errorf("expected error %s, got %w", want, err)
		}
		err = nil
	}
	if err != nil {
		return err
	}
	return v.settle(ctx)
}

func (v *env) withPayment(fn func(id string) error) error {
	if v.payment == "" {
		return errors.New("no payment yet: create_payment first")
	}
	return fn(v.payment)
}

func (v *env) createPayment(ctx context.Context, a map[string]any) error {
	p := payments.CreateParams{Currency: "INR", Confirm: true, ReturnURL: "https://merchant.example/return",
		OrderID: "scn_" + ids.Random(12), IdempotencyKey: ids.New("scn_")}
	amt, ok := num(a["amount"])
	if !ok {
		return errors.New("create_payment needs amount")
	}
	p.Amount = amt
	if s, ok := a["currency"].(string); ok {
		p.Currency = s
	}
	if s, ok := a["order_id"].(string); ok {
		p.OrderID = s
	}
	if b, ok := a["confirm"].(bool); ok {
		p.Confirm = b
	}
	if s, ok := a["capture_method"].(string); ok {
		p.CaptureMethod = sdk.CaptureMethod(s)
	}
	if s, ok := a["scenario"].(string); ok {
		p.Scenario = s
	}
	if n, ok := num(a["expires_in"]); ok {
		p.ExpiresIn = int(n)
	}
	if bi, ok := a["browser_info"]; ok {
		b, err := json.Marshal(bi)
		if err != nil {
			return err
		}
		p.BrowserInfo = &sdk.BrowserInfo{}
		if err := json.Unmarshal(b, p.BrowserInfo); err != nil {
			return fmt.Errorf("browser_info: %w", err)
		}
	}
	m := a["payment_method"]
	if m == nil {
		m = a["method"]
	}
	if m != nil {
		pm, err := method(m)
		if err != nil {
			return err
		}
		p.Method = pm
	}
	for k := range a {
		switch k {
		case "amount", "currency", "order_id", "confirm", "capture_method", "scenario", "expires_in", "payment_method", "method",
			"browser_info":
		default:
			return fmt.Errorf("create_payment: unsupported field %q", k)
		}
	}
	o, err := v.e.Create(ctx, v.s, p)
	if o != nil {
		v.payment = o.ID
	}
	return err
}

func method(m any) (*sdk.PaymentMethod, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	var pm sdk.PaymentMethod
	if err := json.Unmarshal(b, &pm); err != nil {
		return nil, fmt.Errorf("payment method: %w", err)
	}
	return &pm, nil
}

func num(v any) (int64, bool) {
	switch t := v.(type) {
	case int:
		return int64(t), true
	case int64:
		return t, true
	case float64:
		return int64(t), true
	case string:
		n, err := strconv.ParseInt(t, 10, 64)
		return n, err == nil
	}
	return 0, false
}

// provider arms a fault or performs a provider-side action.
func (v *env) provider(ctx context.Context, st Step) error {
	name, _ := st.Arg.(string)
	do, _ := st.Opts["do"].(string)
	if on, ok := st.Opts["on"].(string); ok {
		always, _ := st.Opts["always"].(bool)
		return v.fp.script(name, on, do, always)
	}
	action := do
	if do == "send_webhook" {
		with, _ := st.Opts["with"].(map[string]any)
		status := strings.ToLower(fmt.Sprint(with["status"]))
		switch status {
		case "success", "succeeded", "captured", "paid":
			action = "approve"
		case "failed", "failure", "declined":
			action = "decline"
		default:
			return fmt.Errorf("send_webhook: unsupported status %q (SUCCESS or FAILED)", status)
		}
	}
	if err := v.simAct(ctx, name, action); err != nil {
		return err
	}
	return v.settle(ctx)
}

// simAct performs a simulator action on the current payment's latest provider object (on the
// named connection when given).
func (v *env) simAct(ctx context.Context, conn, action string) error {
	if v.payment == "" {
		return errors.New("no payment yet")
	}
	var sbxID string
	err := v.opts.DB.System(ctx, func(tx db.Tx) error {
		q := `SELECT o.id FROM sandbox_objects o JOIN payment_attempts a ON a.id = o.data->>'attempt_id'
			WHERE a.payment_id = $1 AND o.kind = 'payment' AND ($2 = '' OR o.connection_id = $2)
			  AND NOT coalesce((o.data->>'provider_duplicate')::boolean, false)
			ORDER BY o.created_at DESC, a.sequence DESC LIMIT 1` // the latest attempt's object on equal (simulated) clock
		return tx.QueryRow(ctx, q, v.payment, v.conns[conn]).Scan(&sbxID)
	})
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return fmt.Errorf("the provider has no payment for this attempt (did the request reach it?)")
	}
	if err != nil {
		return err
	}
	if _, err := v.sbx.SimAct(ctx, sbxID, action); err != nil {
		return fmt.Errorf("simulator %s: %w", action, err)
	}
	return nil
}

// state renders the objects assertions read.
func (v *env) state(ctx context.Context) (map[string]any, error) {
	st := map[string]any{}
	if v.payment == "" {
		return st, nil
	}
	o, err := v.e.Get(ctx, v.s, v.payment, payments.Expand{Attempts: true, Refunds: true})
	if err != nil {
		return nil, err
	}
	pm, err := toMap(o)
	if err != nil {
		return nil, err
	}
	st["payment"] = pm
	atts, err := v.e.Attempts(ctx, v.s, v.payment)
	if err != nil {
		return nil, err
	}
	al, err := toAny(atts)
	if err != nil {
		return nil, err
	}
	st["attempts"] = al
	if rs, ok := pm["refunds"].([]any); ok {
		st["refunds"] = rs
	} else {
		st["refunds"] = []any{}
	}
	if v.refund != "" {
		r, err := v.e.GetRefund(ctx, v.s, v.refund)
		if err != nil {
			return nil, err
		}
		if st["refund"], err = toMap(r); err != nil {
			return nil, err
		}
	}
	// The provider's raw status is not part of the API objects; assertions read it as
	// attempts.N.provider_status_raw and refund.provider_status_raw.
	attRaw, refRaw, err := v.rawStatuses(ctx)
	if err != nil {
		return nil, err
	}
	if list, ok := al.([]any); ok {
		for _, a := range list {
			if m, ok := a.(map[string]any); ok {
				id, _ := m["id"].(string)
				m["provider_status_raw"] = attRaw[id]
			}
		}
	}
	if m, ok := st["refund"].(map[string]any); ok {
		m["provider_status_raw"] = refRaw
	}
	return st, nil
}

// rawStatuses returns the provider's raw status of each attempt of the current payment (by
// attempt id) and of the current refund.
func (v *env) rawStatuses(ctx context.Context) (map[string]string, string, error) {
	atts, refund := map[string]string{}, ""
	err := v.opts.DB.TenantRead(ctx, v.s, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, coalesce(provider_status_raw,'') FROM payment_attempts
			WHERE payment_id = $1 AND tenant_id = $2 AND environment = $3`, v.payment, v.s.TenantID, v.s.Environment)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, raw string
			if err := rows.Scan(&id, &raw); err != nil {
				rows.Close()
				return err
			}
			atts[id] = raw
		}
		rows.Close()
		if err := rows.Err(); err != nil || v.refund == "" {
			return err
		}
		return tx.QueryRow(ctx, `SELECT coalesce(provider_status_raw,'') FROM refunds
			WHERE id = $1 AND tenant_id = $2 AND environment = $3`, v.refund, v.s.TenantID, v.s.Environment).Scan(&refund)
	})
	return atts, refund, err
}

// observations lists "<source>:<provider raw status>" for every observation recorded on the
// current payment's attempts, oldest first (the attempt timeline).
func (v *env) observations(ctx context.Context) ([]string, error) {
	var out []string
	err := v.opts.DB.TenantRead(ctx, v.s, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT o.source, coalesce(o.provider_status_raw,'') FROM attempt_observations o
			JOIN payment_attempts a ON a.id = o.attempt_id AND a.tenant_id = o.tenant_id
			WHERE a.payment_id = $1 AND o.tenant_id = $2 AND o.environment = $3 ORDER BY o.id`,
			v.payment, v.s.TenantID, v.s.Environment)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var src, raw string
			if err := rows.Scan(&src, &raw); err != nil {
				return err
			}
			out = append(out, src+":"+raw)
		}
		return rows.Err()
	})
	return out, err
}

func toMap(x any) (map[string]any, error) {
	var m map[string]any
	b, err := json.Marshal(x)
	if err != nil {
		return nil, err
	}
	return m, json.Unmarshal(b, &m)
}

func toAny(x any) (any, error) {
	var m any
	b, err := json.Marshal(x)
	if err != nil {
		return nil, err
	}
	return m, json.Unmarshal(b, &m)
}

// lookup resolves a dotted path ("payment.status", "attempts.0.status").
func lookup(root any, path string) (any, bool) {
	cur := root
	for _, part := range strings.Split(path, ".") {
		switch t := cur.(type) {
		case map[string]any:
			v, ok := t[part]
			if !ok {
				return nil, false
			}
			cur = v
		case []any:
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(t) {
				return nil, false
			}
			cur = t[i]
		default:
			return nil, false
		}
	}
	return cur, true
}

func same(want, got any) bool {
	if l, ok := got.([]any); ok {
		if n, isNum := num(want); isNum {
			return int64(len(l)) == n
		}
	}
	wb, err1 := json.Marshal(want)
	gb, err2 := json.Marshal(got)
	return err1 == nil && err2 == nil && string(wb) == string(gb)
}

func (v *env) expect(ctx context.Context, want map[string]any) error {
	st, err := v.state(ctx)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var fails []string
	for _, k := range keys {
		w := want[k]
		switch k {
		case "provider_calls":
			m, _ := w.(map[string]any)
			for ck, cv := range m {
				n, _ := num(cv)
				if got := v.fp.Calls(ck); int64(got) != n {
					fails = append(fails, fmt.Sprintf("provider_calls.%s = %d, want %d", ck, got, n))
				}
			}
		case "provider_payments":
			m, _ := w.(map[string]any)
			for name, cv := range m {
				n, _ := num(cv)
				got, err := v.providerPayments(ctx, name)
				if err != nil {
					return err
				}
				if got != n {
					fails = append(fails, fmt.Sprintf("provider_payments.%s = %d, want %d", name, got, n))
				}
			}
		case "refund_events":
			if v.refund == "" {
				return errors.New("refund_events: no refund yet")
			}
			got, err := v.objectEvents(ctx, v.refund)
			if err != nil {
				return err
			}
			if list, _ := w.([]any); !same(list, toStrings(got)) {
				fails = append(fails, fmt.Sprintf("refund_events = %v, want %v", got, list))
			}
		case "provider_webhooks_sent":
			n, _ := num(w)
			got, err := v.providerWebhooksSent(ctx)
			if err != nil {
				return err
			}
			if got != n {
				fails = append(fails, fmt.Sprintf("provider_webhooks_sent = %d, want %d", got, n))
			}
		case "events", "events_include":
			got, err := v.events(ctx)
			if err != nil {
				return err
			}
			list, _ := w.([]any)
			if k == "events" {
				if !same(list, toStrings(got)) {
					fails = append(fails, fmt.Sprintf("events = %v, want %v", got, list))
				}
			} else {
				for _, e := range list {
					if !containsStr(got, fmt.Sprint(e)) {
						fails = append(fails, fmt.Sprintf("event %v not emitted (got %v)", e, got))
					}
				}
			}
		case "merchant_webhooks_delivered":
			n, _ := num(w)
			got, err := v.deliveredForPayment(ctx)
			if err != nil {
				return err
			}
			if got != n {
				fails = append(fails, fmt.Sprintf("merchant_webhooks_delivered = %d, want %d", got, n))
			}
		case "audit_include":
			list, _ := w.([]any)
			got, err := v.auditActions(ctx)
			if err != nil {
				return err
			}
			for _, a := range list {
				if !containsStr(got, fmt.Sprint(a)) {
					fails = append(fails, fmt.Sprintf("audit action %v not written", a))
				}
			}
		case "observations_include":
			list, _ := w.([]any)
			got, err := v.observations(ctx)
			if err != nil {
				return err
			}
			for _, o := range list {
				if !containsStr(got, fmt.Sprint(o)) {
					fails = append(fails, fmt.Sprintf("observation %v not recorded (got %v)", o, got))
				}
			}
		default:
			got, ok := lookup(st, k)
			if !ok {
				if w != nil {
					fails = append(fails, fmt.Sprintf("%s is absent, want %v", k, w))
				}
				continue
			}
			if !same(w, got) {
				fails = append(fails, fmt.Sprintf("%s = %v, want %v", k, got, w))
			}
		}
	}
	if len(fails) > 0 {
		return errors.New(strings.Join(fails, "; "))
	}
	return nil
}

func toStrings(s []string) []any {
	out := make([]any, len(s))
	for i, x := range s {
		out[i] = x
	}
	return out
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func (v *env) providerPayments(ctx context.Context, name string) (int64, error) {
	var n int64
	err := v.opts.DB.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM sandbox_objects o JOIN payment_attempts a ON a.id = o.data->>'attempt_id'
			WHERE a.payment_id = $1 AND o.kind = 'payment' AND o.connection_id = $2`, v.payment, v.conns[name]).Scan(&n)
	})
	return n, err
}

func (v *env) events(ctx context.Context) ([]string, error) { return v.objectEvents(ctx, v.payment) }

// providerWebhooksSent counts simulated provider webhooks delivered for the current payment's
// provider-side objects (forged copies included).
func (v *env) providerWebhooksSent(ctx context.Context) (int64, error) {
	var n int64
	err := v.opts.DB.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM sandbox_webhooks w JOIN sandbox_objects o ON o.id = w.object_id
			JOIN payment_attempts a ON a.id = o.data->>'attempt_id'
			WHERE a.payment_id = $1 AND o.kind = 'payment' AND w.delivered_at IS NOT NULL`, v.payment).Scan(&n)
	})
	return n, err
}

func (v *env) objectEvents(ctx context.Context, objectID string) ([]string, error) {
	var out []string
	err := v.opts.DB.TenantRead(ctx, v.s, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT type FROM outbox_events WHERE object_id = $1 AND tenant_id = $2 AND environment = $3
			ORDER BY created_at, sequence, id`, objectID, v.s.TenantID, v.s.Environment)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t string
			if err := rows.Scan(&t); err != nil {
				return err
			}
			out = append(out, t)
		}
		return rows.Err()
	})
	return out, err
}

// deliveredForPayment counts events of the current payment received and verified by the
// merchant endpoint.
func (v *env) deliveredForPayment(ctx context.Context) (int64, error) {
	var evIDs []string
	err := v.opts.DB.TenantRead(ctx, v.s, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM outbox_events WHERE object_id = $1 AND tenant_id = $2 AND environment = $3`,
			v.payment, v.s.TenantID, v.s.Environment)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			evIDs = append(evIDs, id)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, err
	}
	v.recvMu.Lock()
	defer v.recvMu.Unlock()
	var n int64
	for _, id := range evIDs {
		if v.delivered[id] {
			n++
		}
	}
	return n, nil
}

func (v *env) auditActions(ctx context.Context) ([]string, error) {
	var out []string
	err := v.opts.DB.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT action FROM audit_events WHERE tenant_id = $1 ORDER BY seq`, v.s.TenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a string
			if err := rows.Scan(&a); err != nil {
				return err
			}
			out = append(out, a)
		}
		return rows.Err()
	})
	return out, err
}

// invariants checks 03 §3.15 for the scenario's tenant.
func (v *env) invariants(ctx context.Context) []string {
	checks := []struct{ name, q string }{
		{"INV-02 refunded + pending ≤ captured", `SELECT count(*) FROM payments WHERE tenant_id = $1 AND amount_refunded + amount_refund_pending > amount_captured`},
		{"INV-03 at most one succeeded attempt", `SELECT count(*) FROM (SELECT a.payment_id FROM payment_attempts a JOIN payments p ON p.id = a.payment_id
			WHERE p.tenant_id = $1 AND a.status = 'succeeded' AND NOT a.duplicate_capture GROUP BY a.payment_id HAVING count(*) > 1) x`},
		// The provider's own duplicate (sandbox scenario 22) is not PayMesh's doing.
		{"no second provider payment for one attempt", `SELECT count(*) FROM (SELECT data->>'attempt_id' FROM sandbox_objects
			WHERE tenant_id = $1 AND kind = 'payment' AND state IN ('succeeded','authorized')
			  AND NOT coalesce((data->>'provider_duplicate')::boolean, false)
			GROUP BY data->>'attempt_id' HAVING count(*) > 1) x`},
	}
	var out []string
	for _, c := range checks {
		var n int64
		err := v.opts.DB.System(ctx, func(tx db.Tx) error { return tx.QueryRow(ctx, c.q, v.s.TenantID).Scan(&n) })
		switch {
		case err != nil:
			out = append(out, c.name+": "+err.Error())
		case n > 0:
			out = append(out, fmt.Sprintf("%s violated (%d)", c.name, n))
		}
	}
	return out
}
