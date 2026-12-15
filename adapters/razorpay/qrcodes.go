package razorpay

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// UPI QR codes (contract 2.11), from the QR Codes API [Verified 2026-12-14:
// https://razorpay.com/docs/api/qr-codes/ (create, fetch, fetch-all, close, fetch-payments) and
// https://razorpay.com/docs/webhooks/qr-codes/]. Razorpay enables the feature per account on request.
//
// The docs contradict themselves on close_by: at least 2 or 15 minutes ahead, and single-use codes
// close after at most 2 hours or 45 days. The adapter declares the narrowest reading (15 minutes to
// 2 hours) [Unverified]. Multiple-use codes take no close_by ("will generate an error"); PayMesh closes
// them itself. Creating a code has no idempotency key: the code's PayMesh id goes in its notes, and
// FindQR looks for it in the codes made around the time it was asked for.

const (
	noteQR        = "paymesh_qr_code_id"
	qrMinLife     = 15 * time.Minute
	qrMaxLife     = 2 * time.Hour
	qrFindBefore  = 5 * time.Minute  // FindQR searches codes made from this long before the request
	qrFindAfter   = 10 * time.Minute // to this long after it
	qrPageSize    = 100              // "count": at most 100
	qrMaxPages    = 10
	qrNameMaxLen  = 40
	qrClosedOnDmd = "on_demand"
)

var _ sdk.QRCoder = (*Adapter)(nil)

func qrCaps() *sdk.QRCaps {
	return &sdk.QRCaps{Usages: []string{sdk.QRSingleUse, sdk.QRMultipleUse}, Currencies: []string{"INR"},
		FixedMultiple:    true, // fixed_amount is not restricted to single use in the docs [Unverified]
		SingleUseMinLife: qrMinLife, SingleUseMaxLife: qrMaxLife}
}

// qrCode is the QR code entity.
type qrCode struct {
	ID          string          `json:"id"`
	Entity      string          `json:"entity"`
	Status      string          `json:"status"` // active | closed
	Usage       string          `json:"usage"`
	ImageURL    string          `json:"image_url"`
	CloseReason *string         `json:"close_reason"` // on_demand | paid | null
	CloseBy     *int64          `json:"close_by"`
	ClosedAt    *int64          `json:"closed_at"`
	Notes       json.RawMessage `json:"notes"`
	CreatedAt   int64           `json:"created_at"`
}

func (q qrCode) observation(now time.Time) sdk.QRCodeObservation {
	o := sdk.QRCodeObservation{ProviderQRID: q.ID, QRCodeID: notesMap(q.Notes)[noteQR], ImageURL: q.ImageURL, State: sdk.QRActive}
	if q.Status != "closed" {
		return o
	}
	o.State = sdk.QRClosed
	switch {
	case q.CloseReason != nil && *q.CloseReason == "paid":
		o.CloseReason = sdk.QRClosedPaid
	case q.CloseReason != nil && *q.CloseReason == qrClosedOnDmd:
		o.CloseReason = sdk.QRClosedClosed
	case q.CloseBy != nil && !unixTime(*q.CloseBy).After(now):
		o.CloseReason = sdk.QRClosedExpired
	default:
		o.CloseReason = sdk.QRClosedClosed
	}
	return o
}

type qrCodeList struct {
	Count int      `json:"count"`
	Items []qrCode `json:"items"`
}

type paymentList struct {
	Count int       `json:"count"`
	Items []payment `json:"items"`
}

// CreateQR implements sdk.QRCoder: POST /v1/payments/qr_codes.
func (a *Adapter) CreateQR(ctx context.Context, conn sdk.Connection, req sdk.CreateQRRequest) (sdk.QRCodeObservation, error) {
	if req.Currency != "INR" {
		return sdk.QRCodeObservation{}, badRequest("razorpay QR codes are in INR only")
	}
	body := map[string]any{"type": "upi_qr", "usage": req.Usage, "fixed_amount": req.Amount != nil,
		"notes": map[string]string{noteQR: req.QRCodeID}}
	if req.Name != "" {
		name := []rune(req.Name)
		if len(name) > qrNameMaxLen {
			name = name[:qrNameMaxLen]
		}
		body["name"] = string(name)
	}
	if req.Description != "" {
		body["description"] = req.Description
	}
	if req.Amount != nil {
		body["payment_amount"] = req.Amount.Amount
	}
	switch req.Usage {
	case sdk.QRSingleUse:
		if req.Amount == nil {
			return sdk.QRCodeObservation{}, badRequest("a single-use QR code needs a fixed amount")
		}
		if !req.ExpiresAt.IsZero() {
			body["close_by"] = req.ExpiresAt.Unix()
		}
	case sdk.QRMultipleUse:
	default:
		return sdk.QRCodeObservation{}, badRequest("unknown QR code usage %q", req.Usage)
	}
	var q qrCode
	if err := a.call(ctx, conn, "create_qr_code", "POST", "/v1/payments/qr_codes", nil, body, nil, &q); err != nil {
		return sdk.QRCodeObservation{}, err
	}
	return q.observation(conn.Now()), nil
}

// FindQR implements sdk.QRCoder: by id, else among the codes made around ref.CreatedAt.
func (a *Adapter) FindQR(ctx context.Context, conn sdk.Connection, ref sdk.QRRef) (*sdk.QRCodeObservation, error) {
	if ref.ProviderQRID != "" {
		var q qrCode
		err := a.call(ctx, conn, "get_qr_code", "GET", "/v1/payments/qr_codes/"+url.PathEscape(ref.ProviderQRID), nil, nil, nil, &q)
		if isNotFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		o := q.observation(conn.Now())
		return &o, nil
	}
	if ref.QRCodeID == "" || ref.CreatedAt.IsZero() {
		return nil, badRequest("a QR code is looked up by its id or by when it was made")
	}
	from, to := ref.CreatedAt.Add(-qrFindBefore).Unix(), ref.CreatedAt.Add(qrFindAfter).Unix()
	for page := range qrMaxPages {
		var l qrCodeList
		q := map[string]string{"from": strconv.FormatInt(from, 10), "to": strconv.FormatInt(to, 10),
			"count": strconv.Itoa(qrPageSize), "skip": strconv.Itoa(page * qrPageSize)}
		if err := a.call(ctx, conn, "get_qr_code", "GET", "/v1/payments/qr_codes", q, nil, nil, &l); err != nil {
			return nil, err
		}
		for _, c := range l.Items {
			if notesMap(c.Notes)[noteQR] == ref.QRCodeID {
				o := c.observation(conn.Now())
				return &o, nil
			}
		}
		if len(l.Items) < qrPageSize {
			return nil, nil
		}
	}
	return nil, &sdk.AdapterError{Class: sdk.ErrProtocol, ReachedProvider: sdk.ReachYes,
		Err: errString("razorpay: too many QR codes made around that time to search them all")}
}

// CloseQR implements sdk.QRCoder: POST /v1/payments/qr_codes/{id}/close. Closing a closed code is
// not documented; a refusal is checked against the code's state.
func (a *Adapter) CloseQR(ctx context.Context, conn sdk.Connection, ref sdk.QRRef) (sdk.QRCodeObservation, error) {
	if ref.ProviderQRID == "" {
		found, err := a.FindQR(ctx, conn, ref)
		if err != nil {
			return sdk.QRCodeObservation{}, err
		}
		if found == nil {
			return sdk.QRCodeObservation{}, badRequest("no such QR code at razorpay")
		}
		ref.ProviderQRID = found.ProviderQRID
	}
	var q qrCode
	err := a.call(ctx, conn, "close_qr_code", "POST", "/v1/payments/qr_codes/"+url.PathEscape(ref.ProviderQRID)+"/close", nil, nil, nil, &q)
	if err == nil {
		return q.observation(conn.Now()), nil
	}
	if ae := sdk.AsAdapterError(err); ae.Class != sdk.ErrBadRequest {
		return sdk.QRCodeObservation{}, err
	}
	cur, ferr := a.FindQR(ctx, conn, ref)
	if ferr == nil && cur != nil && cur.State == sdk.QRClosed {
		return *cur, nil
	}
	return sdk.QRCodeObservation{}, err
}

// ListQRPayments implements sdk.QRCoder: GET /v1/payments/qr_codes/{id}/payments, oldest first.
func (a *Adapter) ListQRPayments(ctx context.Context, conn sdk.Connection, ref sdk.QRRef, since time.Time, limit int) ([]sdk.QRPayment, error) {
	if ref.ProviderQRID == "" {
		return nil, badRequest("the QR code's razorpay id is needed")
	}
	var all []payment
	for page := range qrMaxPages {
		var l paymentList
		q := map[string]string{"from": strconv.FormatInt(since.Unix(), 10), "count": strconv.Itoa(qrPageSize),
			"skip": strconv.Itoa(page * qrPageSize)}
		if err := a.call(ctx, conn, "list_qr_payments", "GET", "/v1/payments/qr_codes/"+url.PathEscape(ref.ProviderQRID)+"/payments",
			q, nil, nil, &l); err != nil {
			return nil, err
		}
		all = append(all, l.Items...)
		if len(l.Items) < qrPageSize {
			break
		}
	}
	slices.SortStableFunc(all, func(x, y payment) int { return int(x.CreatedAt - y.CreatedAt) })
	var out []sdk.QRPayment
	for _, p := range all {
		if p.ID == "" || p.state() != sdk.AttemptSucceeded && p.state() != sdk.AttemptAuthorized {
			continue
		}
		if len(out) == limit {
			break
		}
		out = append(out, qrPayment(p, sdk.SourceStatusInquiry, conn.Now()))
	}
	return out, nil
}

func qrPayment(p payment, src sdk.ObservationSource, now time.Time) sdk.QRPayment {
	obs := paymentObservation(p, src, now)
	if at := unixTime(p.CreatedAt); !at.IsZero() {
		obs.ObservedAt = at
	}
	return sdk.QRPayment{Amount: sdk.Money{Amount: p.Amount, Currency: p.Currency}, Payment: obs}
}

// qrEvent maps qr_code.credited and qr_code.closed.
func qrEvent(ev *webhookEvent, at time.Time) (sdk.Observation, bool) {
	if ev.Payload.QRCode == nil || ev.Payload.QRCode.Entity.ID == "" {
		return sdk.Observation{}, false
	}
	obs := ev.Payload.QRCode.Entity.observation(at)
	if ev.Event == "qr_code.credited" {
		if ev.Payload.Payment == nil || ev.Payload.Payment.Entity.ID == "" {
			return sdk.Observation{}, false
		}
		p := qrPayment(ev.Payload.Payment.Entity, sdk.SourceWebhook, at)
		obs.Payment = &p
	}
	return sdk.Observation{Kind: sdk.ObsQRCode, EventType: ev.Event, QRCode: &obs}, true
}

type errString string

func (e errString) Error() string { return string(e) }
