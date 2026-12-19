package cashfree

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Transfers (contract 2.14), from Easy Split [Verified 2026-12-18: https://www.cashfree.com/docs/
// api-reference/payments/latest/easy-split (create-vendor, split-after-payment, get-split-and-settlement-
// details-by-orderid, create-on-demand-transfer) and docs/payments/split (overview, features, faq)].
// Cashfree turns Easy Split on for an account on request; recipients are vendors the merchant adds and
// verifies at Cashfree (KYC, bank account or UPI).
//
// A split has no id of its own: PayMesh names it "split:<order_id>:<vendor_id>:<PayMesh id>". Every call
// carries an x-idempotency-key derived from PayMesh's ids, so a repeated request returns the original
// result (TransferCaps.Idempotent): after a lost answer the core asks again. A split is taken from about
// 2 minutes after the payment ("Transaction is not synced, please retry after 2 mins"), at most 5 vendors
// per payment, within the order's split window (1 to 2 days by default). There is no transfer reversal:
// money comes back from the vendor's unsettled balance by an adjustment (at least ₹10). There is no hold
// that PayMesh can release, so Hold is not declared.

const (
	easySplitAPIVersion = "2026-01-01"
	splitMinDelay       = 3 * time.Minute // 2 documented, with a margin for the payment's own timing
	splitMaxVendors     = 5
	splitPrefix         = "split:"
	minAdjustment       = 1000 // paise: "Transfer amount should be greater than or equal to 10"
)

var _ sdk.Transferrer = (*Adapter)(nil)

func transferCaps() *sdk.TransferCaps {
	// No MandateDebits: a split names a Cashfree order, which a subscription payment created by PayMesh does
	// not have. Cashfree splits those by a static configuration of the subscription instead.
	return &sdk.TransferCaps{Currencies: []string{"INR"}, Idempotent: true, MinDelay: splitMinDelay, MaxPerRequest: splitMaxVendors}
}

// splitID names one split; parseSplitID reads it back.
func splitID(orderID, vendorID, transferID string) string {
	return splitPrefix + orderID + ":" + vendorID + ":" + transferID
}

func parseSplitID(id string) (orderID, vendorID, transferID string, ok bool) {
	rest, found := strings.CutPrefix(id, splitPrefix)
	if !found {
		return "", "", "", false
	}
	// Neither an order id (validated charset) nor a PayMesh id holds ':'; a vendor id may.
	orderID, rest, _ = strings.Cut(rest, ":")
	i := strings.LastIndex(rest, ":")
	if i < 0 || orderID == "" || rest[:i] == "" || rest[i+1:] == "" {
		return "", "", "", false
	}
	return orderID, rest[:i], rest[i+1:], true
}

func easySplitHeaders(key string) map[string]string {
	h := map[string]string{"x-api-version": easySplitAPIVersion}
	if key != "" {
		h["x-idempotency-key"] = key
	}
	return h
}

// orderOf is the Cashfree order of a payment: PayMesh's attempt reference.
func orderOf(ref sdk.PaymentRef) string {
	if ref.ProviderReference != "" {
		return ref.ProviderReference
	}
	return ref.ProviderOrderID
}

type splitDetails struct {
	Settlement *struct {
		OrderID string `json:"order_id"`
	} `json:"settlement"`
	Vendors []struct {
		VendorID                  string      `json:"vendor_id"`
		SettlementID              json.Number `json:"settlement_id"`
		SettlementAmount          json.Number `json:"settlement_amount"`
		SettlementEligibilityDate string      `json:"settlement_eligibility_date"`
	} `json:"vendors"`
}

// CreateTransfers implements sdk.Transferrer: POST /easy-split/orders/{order_id}/split. Cashfree answers
// only that the split was created; each split is then processed (the money is the vendor's, settled on
// its schedule).
func (a *Adapter) CreateTransfers(ctx context.Context, conn sdk.Connection, req sdk.CreateTransfersRequest) ([]sdk.TransferObservation, error) {
	order := orderOf(req.Payment)
	if order == "" {
		return nil, badRequest("the payment's cashfree order is needed for a split")
	}
	if len(req.Transfers) == 0 || len(req.Transfers) > splitMaxVendors {
		return nil, badRequest("a cashfree split takes 1 to %d vendors", splitMaxVendors)
	}
	// In the order of the ids, as the key: a request asked again is the same request, whatever the order
	// the core lists its transfers in.
	specs := slices.SortedFunc(slices.Values(req.Transfers), func(x, y sdk.TransferSpec) int { return strings.Compare(x.TransferID, y.TransferID) })
	split := make([]map[string]any, 0, len(specs))
	ids := make([]string, 0, len(specs))
	for _, t := range specs {
		if t.Amount.Currency != "INR" {
			return nil, badRequest("cashfree splits are in INR only")
		}
		if t.OnHold {
			return nil, badRequest("cashfree splits cannot be held by PayMesh")
		}
		amount, err := sdk.FormatDecimal(t.Amount.Amount, t.Amount.Currency)
		if err != nil {
			return nil, badRequest("amount: %v", err)
		}
		split = append(split, map[string]any{"vendor_id": t.Account, "amount": json.Number(amount),
			"tags": map[string]string{"paymesh_transfer_id": t.TransferID}})
		ids = append(ids, t.TransferID)
	}
	body := map[string]any{"split": split, "disable_split": false}
	var out struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if err := a.call(ctx, conn, "create_split", "POST", "/easy-split/orders/"+url.PathEscape(order)+"/split", body,
		easySplitHeaders(idempotencyKey(append([]string{"create_split", order}, ids...)...)), &out); err != nil {
		return nil, err
	}
	if !strings.EqualFold(out.Status, "OK") {
		return nil, &sdk.AdapterError{Class: sdk.ErrProtocol, ReachedProvider: sdk.ReachYes,
			Err: fmt.Errorf("cashfree split: unexpected status %q", out.Status)}
	}
	now := conn.Now()
	obs := make([]sdk.TransferObservation, 0, len(req.Transfers))
	for _, t := range req.Transfers {
		obs = append(obs, sdk.TransferObservation{ProviderTransferID: splitID(order, t.Account, t.TransferID), TransferID: t.TransferID,
			State: sdk.TransferProcessed, Amount: t.Amount, SettlementStatus: "pending", ObservedAt: now})
	}
	return obs, nil
}

func (a *Adapter) splitDetails(ctx context.Context, conn sdk.Connection, order string) (*splitDetails, error) {
	var d splitDetails
	if err := a.call(ctx, conn, "get_split", "GET", "/easy-split/orders/"+url.PathEscape(order), nil, easySplitHeaders(""), &d); err != nil {
		return nil, err
	}
	return &d, nil
}

// FindTransfers implements sdk.Transferrer. Cashfree does not return the splits' tags, so the result
// carries no PayMesh ids; the core asks again instead (Idempotent).
func (a *Adapter) FindTransfers(ctx context.Context, conn sdk.Connection, payment sdk.PaymentRef) ([]sdk.TransferObservation, error) {
	order := orderOf(payment)
	if order == "" {
		return nil, badRequest("the payment's cashfree order is needed for a split")
	}
	d, err := a.splitDetails(ctx, conn, order)
	if isNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []sdk.TransferObservation
	for _, v := range d.Vendors {
		amount, err := amountOf(v.SettlementAmount, "INR")
		if err != nil {
			return nil, err
		}
		out = append(out, sdk.TransferObservation{State: sdk.TransferProcessed, Amount: sdk.Money{Amount: amount, Currency: "INR"},
			SettlementStatus: settlementStatus(v.SettlementID.String()), ObservedAt: conn.Now()})
	}
	return out, nil
}

func settlementStatus(settlementID string) string {
	if settlementID != "" && settlementID != "0" {
		return "settled"
	}
	return "pending"
}

// GetTransfer implements sdk.Transferrer: the vendor's share in the order's split details.
func (a *Adapter) GetTransfer(ctx context.Context, conn sdk.Connection, providerTransferID string) (sdk.TransferObservation, error) {
	order, vendor, xfr, ok := parseSplitID(providerTransferID)
	if !ok {
		return sdk.TransferObservation{}, badRequest("not a cashfree split id")
	}
	d, err := a.splitDetails(ctx, conn, order)
	if err != nil {
		return sdk.TransferObservation{}, err
	}
	obs := sdk.TransferObservation{ProviderTransferID: providerTransferID, TransferID: xfr, State: sdk.TransferPending, ObservedAt: conn.Now()}
	for _, v := range d.Vendors {
		if v.VendorID == vendor {
			obs.State, obs.SettlementStatus = sdk.TransferProcessed, settlementStatus(v.SettlementID.String())
		}
	}
	return obs, nil
}

// ReverseTransfer implements sdk.Transferrer with an adjustment that takes the amount back from the
// vendor's unsettled balance: POST /easy-split/vendors/{vendor_id}/transfer.
func (a *Adapter) ReverseTransfer(ctx context.Context, conn sdk.Connection, req sdk.ReverseTransferRequest) (sdk.ReversalObservation, error) {
	order, vendor, _, ok := parseSplitID(req.ProviderTransferID)
	if !ok {
		return sdk.ReversalObservation{}, badRequest("not a cashfree split id")
	}
	if req.Amount.Amount < minAdjustment {
		return sdk.ReversalObservation{}, badRequest("cashfree takes back at least INR 10.00")
	}
	amount, err := sdk.FormatDecimal(req.Amount.Amount, req.Amount.Currency)
	if err != nil {
		return sdk.ReversalObservation{}, badRequest("amount: %v", err)
	}
	body := map[string]any{"transfer_from": "VENDOR", "transfer_type": "ADJUSTMENT", "transfer_amount": json.Number(amount),
		"remark": "PayMesh reversal of order " + order, "tags": map[string]string{"paymesh_reversal_id": req.ReversalID}}
	var out struct {
		SettlementID json.Number `json:"settlement_id"`
	}
	if err := a.call(ctx, conn, "reverse_split", "POST", "/easy-split/vendors/"+url.PathEscape(vendor)+"/transfer", body,
		easySplitHeaders(idempotencyKey("reverse_split", req.ReversalID)), &out); err != nil {
		return sdk.ReversalObservation{}, err
	}
	pid := out.SettlementID.String()
	if pid == "" {
		pid = "adjustment:" + req.ReversalID
	}
	return sdk.ReversalObservation{ProviderReversalID: pid, ReversalID: req.ReversalID, Amount: req.Amount, ObservedAt: conn.Now()}, nil
}

// FindReversals implements sdk.Transferrer. Cashfree lists no adjustments by tag; the core asks again
// instead (Idempotent).
func (a *Adapter) FindReversals(context.Context, sdk.Connection, string) ([]sdk.ReversalObservation, error) {
	return nil, nil
}

// SetTransferHold implements sdk.Transferrer: not offered (Hold is not declared).
func (a *Adapter) SetTransferHold(context.Context, sdk.Connection, string, bool, time.Time) (sdk.TransferObservation, error) {
	return sdk.TransferObservation{}, &sdk.AdapterError{Class: sdk.ErrUnsupported, ReachedProvider: sdk.ReachNo, NotProcessed: true,
		Err: fmt.Errorf("cashfree: holds of splits are configured in the Cashfree dashboard")}
}
