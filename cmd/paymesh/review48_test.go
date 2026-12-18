package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/ids"
)

// recordingSandbox is the sandbox adapter, noting the transfer ids of each CreateTransfers call: an
// idempotent provider (Cashfree) keys a request by exactly that set.
type recordingSandbox struct {
	*all.Sandbox
	mu    sync.Mutex
	calls []string
}

func (r *recordingSandbox) CreateTransfers(ctx context.Context, conn sdk.Connection, req sdk.CreateTransfersRequest) ([]sdk.TransferObservation, error) {
	var ids []string
	for _, t := range req.Transfers {
		ids = append(ids, t.TransferID)
	}
	slices.Sort(ids)
	r.mu.Lock()
	r.calls = append(r.calls, strings.Join(ids, ","))
	r.mu.Unlock()
	return r.Sandbox.CreateTransfers(ctx, conn, req)
}

// recordTransfers puts a recordingSandbox in place of the sandbox adapter until the test ends.
func (b *batchTest) recordTransfers() *recordingSandbox {
	b.t.Helper()
	a, ok := b.s.reg.Adapter("sandbox")
	if !ok {
		b.t.Fatal("no sandbox adapter")
	}
	sb, ok := a.Provider.(*all.Sandbox)
	if !ok {
		b.t.Fatalf("sandbox provider %T", a.Provider)
	}
	rec := &recordingSandbox{Sandbox: sb}
	a.Provider = rec
	b.t.Cleanup(func() { a.Provider = sb })
	return rec
}

// Two requests for the same payment at the same instant shared their creation time, so the job asked an
// idempotent provider again for both together: a set of ids neither request was sent with, which Cashfree
// takes as a new split (its idempotency key is made from the set), splitting the money a second time.
func TestReview48ResendKeepsEachRequestApart(t *testing.T) {
	b := newBatchTest(t)
	b.sandboxProfile(`{"transfer_idempotent":true}`)
	pay, _ := b.pay(100000)
	r1, r2 := b.recipient("acc_one"), b.recipient("acc_two")
	fixed := time.Now()
	b.s.xfr.Now = func() time.Time { return fixed }
	idA := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":10000}]}`, r1), 201)[0]["id"].(string)
	idB := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":20000}]}`, r2), 201)[0]["id"].(string)
	b.s.xfr.Now = nil
	// Both answers lost.
	b.exec(`UPDATE transfers SET status = 'creating', provider_transfer_id = NULL, check_at = now() WHERE id = ANY($1)`, []string{idA, idB})
	rec := b.recordTransfers()
	b.xfrCheckNow()
	slices.Sort(rec.calls)
	if want := []string{idA, idB}; !slices.Equal(rec.calls, want) {
		t.Fatalf("asked again with %q, want each request on its own %q", rec.calls, want)
	}
	for _, id := range []string{idA, idB} {
		if o := b.call(200, "GET", "/v1/transfers/"+id, ""); o["status"] != "processed" {
			t.Fatalf("transfer %v", o)
		}
	}
}

// A request whose transfers were recorded in part (an event about one of them came first) was asked again
// with only the rest: another set of ids than the first time, so another idempotency key at Cashfree. The
// whole request is asked again, and only the transfers still creating take the answer.
func TestReview48ResendSendsTheWholeRequest(t *testing.T) {
	b := newBatchTest(t)
	b.sandboxProfile(`{"transfer_idempotent":true}`)
	pay, _ := b.pay(100000)
	r1, r2 := b.recipient("acc_one"), b.recipient("acc_two")
	got := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":10000},{"recipient_id":%q,"amount":20000}]}`, r1, r2), 201)
	ids := []string{got[0]["id"].(string), got[1]["id"].(string)}
	slices.Sort(ids)
	b.exec(`UPDATE transfers SET status = 'creating', provider_transfer_id = NULL, check_at = now() WHERE id = $1`, ids[1])
	// The recorded one has moved on since; the answer repeated must not take it back.
	b.exec(`UPDATE transfers SET settlement_status = 'settled' WHERE id = $1`, ids[0])
	rec := b.recordTransfers()
	b.xfrCheckNow()
	if want := []string{strings.Join(ids, ",")}; !slices.Equal(rec.calls, want) {
		t.Fatalf("asked again with %q, want the request's own transfers %q", rec.calls, want)
	}
	if o := b.call(200, "GET", "/v1/transfers/"+ids[1], ""); o["status"] != "processed" {
		t.Fatalf("transfer %v", o)
	}
	if o := b.call(200, "GET", "/v1/transfers/"+ids[0], ""); o["status"] != "processed" || o["settlement_status"] != "settled" {
		t.Fatalf("the transfer recorded before %v", o)
	}
}

// The sandbox, asked again for a transfer it made, counted that transfer twice against the payment: a
// transfer of more than half the payment was refused (definitive), so PayMesh marked failed a transfer the
// sandbox had made.
func TestReview48SandboxReplaysALargeTransfer(t *testing.T) {
	b := newBatchTest(t)
	b.sandboxProfile(`{"transfer_idempotent":true}`)
	pay, _ := b.pay(100000)
	r := b.recipient("acc_seller")
	id := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":60000}]}`, r), 201)[0]["id"].(string)
	b.exec(`UPDATE transfers SET status = 'creating', provider_transfer_id = NULL, check_at = now() WHERE id = $1`, id)
	b.xfrCheckNow()
	if o := b.call(200, "GET", "/v1/transfers/"+id, ""); o["status"] != "processed" {
		t.Fatalf("asked again %v", o)
	}
	if n := b.count(`SELECT count(*) FROM sandbox_objects WHERE kind = 'transfer' AND reference = $1`, id); n != 1 {
		t.Fatalf("%d transfers at the sandbox", n)
	}
}

// The sandbox, asked again for a reversal that took the whole transfer back, refused it because the
// transfer was no longer processed (definitive): PayMesh marked failed a reversal the sandbox had made.
func TestReview48SandboxReplaysAFullReversal(t *testing.T) {
	b := newBatchTest(t)
	b.sandboxProfile(`{"transfer_idempotent":true}`)
	pay, _ := b.pay(100000)
	r := b.recipient("acc_seller")
	id := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":30000}]}`, r), 201)[0]["id"].(string)
	rv := b.call(201, "POST", "/v1/transfers/"+id+"/reversals", `{"amount":30000}`)["id"].(string)
	b.exec(`UPDATE transfer_reversals SET status = 'creating', provider_reversal_id = NULL, check_at = now() WHERE id = $1`, rv)
	b.exec(`UPDATE transfers SET amount_reversed = 0, status = 'processed' WHERE id = $1`, id)
	b.xfrCheckNow()
	if n := b.count(`SELECT count(*) FROM transfer_reversals WHERE id = $1 AND status = 'succeeded'`, rv); n != 1 {
		t.Fatalf("reversal not recorded: %d", n)
	}
	if o := b.call(200, "GET", "/v1/transfers/"+id, ""); o["amount_reversed"] != float64(30000) || o["status"] != "reversed" {
		t.Fatalf("transfer %v", o)
	}
	if n := b.count(`SELECT count(*) FROM sandbox_objects WHERE kind = 'reversal' AND reference = $1`, rv); n != 1 {
		t.Fatalf("%d reversals at the sandbox", n)
	}
}

// A transfer asked for too soon after the capture is refused with "try again then", but the answer was kept
// under the request's Idempotency-Key: the same request sent again at that time got the old refusal back
// for as long as the key lived (Cashfree's split window is 1 to 2 days). Nothing was done, so the key is
// left free, as for a request refused before anything happened.
func TestReview48TooEarlyLeavesTheIdempotencyKeyFree(t *testing.T) {
	b := newBatchTest(t)
	b.sandboxProfile(`{"transfer_delay":"3m"}`)
	pay, _ := b.pay(100000)
	r := b.recipient("acc_seller")
	body, key := fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":1000}]}`, r), ids.New("idem_")
	b.call(409, "POST", "/v1/payments/"+pay+"/transfers", body, "Idempotency-Key", key)
	b.s.xfr.Now = func() time.Time { return time.Now().Add(4 * time.Minute) }
	defer func() { b.s.xfr.Now = nil }()
	if _, err := b.s.sbx.AdvanceClock(b.ctx, b.sc.TenantID, 4*time.Minute); err != nil {
		t.Fatal(err)
	}
	got := b.call(201, "POST", "/v1/payments/"+pay+"/transfers", body, "Idempotency-Key", key)["data"].([]any)
	if o := got[0].(map[string]any); o["status"] != "processed" {
		t.Fatalf("transfer %v", o)
	}
}
