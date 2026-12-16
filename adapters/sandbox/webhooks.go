package sandbox

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// replayWindow bounds the signed timestamp's age (07 §7.1.3).
const replayWindow = 5 * time.Minute

// event is the simulated provider webhook body (the sandbox's own shape; emulated families
// render it in theirs, see emulate.go).
type event struct {
	ID      string    `json:"id"`
	Type    string    `json:"type"`
	Created int64     `json:"created"`
	Data    eventData `json:"data"`
	// raw is the status token as the body states it (decodeEvent); Data.Status is then the
	// normalized state.
	raw string
}

type eventData struct {
	Object            string   `json:"object"` // payment | refund | mandate | dispute
	ID                string   `json:"id"`
	ProviderPaymentID string   `json:"provider_payment_id,omitempty"`
	Reference         string   `json:"reference"`
	AttemptID         string   `json:"attempt_id,omitempty"`
	Amount            int64    `json:"amount"`
	Currency          string   `json:"currency"`
	Status            string   `json:"status"`
	Sequence          int64    `json:"sequence,omitempty"`
	FailureCode       string   `json:"failure_code,omitempty"`
	FailureMessage    string   `json:"failure_message,omitempty"`
	Authorized        int64    `json:"amount_authorized,omitempty"`
	Captured          int64    `json:"amount_captured,omitempty"`
	CaptureBefore     string   `json:"capture_before,omitempty"`
	UTR               string   `json:"utr,omitempty"`
	RRN               string   `json:"rrn,omitempty"`
	ARN               string   `json:"arn,omitempty"`
	VPAMasked         string   `json:"vpa_masked,omitempty"`
	Fee               int64    `json:"fee,omitempty"`
	Tax               int64    `json:"tax,omitempty"`
	Duplicates        []string `json:"duplicate_payment_ids,omitempty"`
	// Refunds and disputes: the payment they belong to.
	PaymentReference string `json:"payment_reference,omitempty"`
	Speed            string `json:"speed,omitempty"`
	Origin           string `json:"origin,omitempty"`
	Reason           string `json:"reason,omitempty"`
	EvidenceDueBy    string `json:"evidence_due_by,omitempty"`
	CloseReason      string `json:"close_reason,omitempty"` // QR codes, virtual accounts
	// Credits to virtual accounts.
	TransferMode      string `json:"transfer_mode,omitempty"`
	PayerAccountLast4 string `json:"payer_account_last4,omitempty"`
	PayerIFSC         string `json:"payer_ifsc,omitempty"`
	// Transfers.
	AmountReversed int64  `json:"amount_reversed,omitempty"`
	OnHold         bool   `json:"on_hold,omitempty"`
	ObservedAt     string `json:"observed_at"`
}

func eventType(o *object) string {
	if o.Kind == "refund" && o.Data.Reversed {
		return "refund.reversed"
	}
	if o.Kind == "dispute" {
		if o.Data.Seq <= 1 {
			return "dispute.created"
		}
		return "dispute.updated"
	}
	return o.Kind + "." + o.State
}

// eventBody renders the webhook for the object in state, in the shape of the profile's
// emulated family (or the sandbox's own).
func (a *Adapter) eventBody(ctx context.Context, tx pgx.Tx, o *object, prof Profile, state string, seq int64, at time.Time) ([]byte, error) {
	var parent *object
	if o.Kind == "refund" || o.Kind == "dispute" {
		var err error
		parent, err = scanObject(tx.QueryRow(ctx, `SELECT `+objCols+` FROM sandbox_objects WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
			o.ParentID, o.TenantID, o.Environment))
		if err != nil {
			return nil, err
		}
	}
	return renderEvent(newID("sbxevt_"), o, parent, prof.family(), state, seq, at, a.realNow())
}

// renderEvent renders event id for object o (parent: the payment of a refund or dispute) in
// state at sandbox time at, sent at real time sent. fam nil is the sandbox's own shape.
func renderEvent(id string, o, parent *object, fam *family, state string, seq int64, at, sent time.Time) ([]byte, error) {
	d := eventData{Object: o.Kind, ID: o.ID, Reference: baseReference(o.Reference), AttemptID: o.Data.AttemptID, Amount: o.Amount,
		Currency: o.Currency, Status: state, Sequence: seq, FailureCode: o.Data.FailureCode, FailureMessage: o.Data.FailureMessage,
		Authorized: o.Data.Authorized, Captured: o.Data.Captured, UTR: o.Data.UTR, RRN: o.Data.RRN, ARN: o.Data.ARN,
		VPAMasked: o.Data.VPAMasked, Fee: o.Data.Fee, Tax: o.Data.Tax, Duplicates: o.Data.Duplicates, Speed: o.Data.Speed,
		Reason: o.Data.Reason, ObservedAt: at.UTC().Format(time.RFC3339Nano)}
	if o.Kind == "payment" {
		d.ProviderPaymentID = o.ID
	}
	if o.Data.CaptureBefore != nil {
		d.CaptureBefore = o.Data.CaptureBefore.UTC().Format(time.RFC3339)
	}
	if o.Data.EvidenceDue != nil {
		d.EvidenceDueBy = o.Data.EvidenceDue.UTC().Format(time.RFC3339)
	}
	if o.Scenario == "provider_auto" {
		d.Origin = "provider_auto"
	}
	if parent != nil {
		d.ProviderPaymentID, d.PaymentReference, d.AttemptID = parent.ID, baseReference(parent.Reference), parent.Data.AttemptID
	}
	typ := o.Kind + "." + state
	if state == o.State {
		typ = eventType(o)
	}
	k := emitKey{kind: o.Kind, state: state, reversed: o.Kind == "refund" && o.Data.Reversed && state == o.State,
		opened: o.Kind == "dispute" && o.Data.Seq <= 1}
	k.raw = fam.raw(k.kind, state, k.reversed)
	return encodeEvent(fam, &event{ID: id, Type: typ, Created: sent.Unix(), Data: d}, k)
}

// emit queues the webhooks for the object's current state at sandbox time now, following
// the scenario and the profile's delay, duplicate and reorder settings.
func (a *Adapter) emit(ctx context.Context, tx pgx.Tx, o *object, prof Profile, now time.Time) error {
	if o.Scenario == "13" { // webhook never sent; only status inquiry reveals the outcome
		return nil
	}
	o.Data.Seq++
	seq := o.Data.Seq
	body, err := a.eventBody(ctx, tx, o, prof, o.State, seq, now)
	if err != nil {
		return err
	}
	key := o.ID + "/" + strconv.FormatInt(seq, 10)
	at := now.Add(prof.webhookDelay(key))
	switch o.Scenario {
	case "14": // a forged webhook first, then the real one
		// The forgery claims the opposite outcome under its own event id, so a core that
		// accepted it would visibly fail the payment instead of deduplicating it away.
		forged, err := a.eventBody(ctx, tx, o, prof, string(sdk.AttemptFailed), seq, now)
		if err != nil {
			return err
		}
		if err := queueWebhook(ctx, tx, o, forged, true, at); err != nil {
			return err
		}
		return queueWebhook(ctx, tx, o, body, false, at.Add(time.Second))
	case "10": // the same event delivered three times
		for i := 0; i < 3; i++ {
			if err := queueWebhook(ctx, tx, o, body, false, at.Add(time.Duration(i)*500*time.Millisecond)); err != nil {
				return err
			}
		}
		return nil
	}
	if err := queueWebhook(ctx, tx, o, body, false, at); err != nil {
		return err
	}
	if prof.WebhookDuplicateRate > 0 && frac(key, "dup") < prof.WebhookDuplicateRate {
		if err := queueWebhook(ctx, tx, o, body, false, at.Add(time.Second)); err != nil {
			return err
		}
	}
	// Out of order: a stale "processing" event arrives after the final one.
	final := o.Kind == "payment" && (o.State == string(sdk.AttemptSucceeded) || o.State == string(sdk.AttemptAuthorized))
	if final && (o.Scenario == "11" || (prof.WebhookReorderRate > 0 && frac(key, "reorder") < prof.WebhookReorderRate)) {
		stale, err := a.eventBody(ctx, tx, o, prof, string(sdk.AttemptProcessing), max(seq-1, 0), now.Add(-time.Second))
		if err != nil {
			return err
		}
		return queueWebhook(ctx, tx, o, stale, false, at.Add(2*time.Second))
	}
	return nil
}

// Sign returns the PayMesh-Sandbox-Signature value for a body: v1=hex(HMAC-SHA256(secret,
// timestamp + "." + body)).
func Sign(secret []byte, timestamp string, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(timestamp))
	m.Write([]byte{'.'})
	m.Write(body)
	return "v1=" + hex.EncodeToString(m.Sum(nil))
}

// VerifyWebhook implements sdk.Provider.
func (a *Adapter) VerifyWebhook(ctx context.Context, conn sdk.Connection, in sdk.WebhookInput) (sdk.VerifiedWebhook, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.VerifiedWebhook{}, err
	}
	secret, err := conn.Credentials.Get(ctx, credWebhookSecret)
	if err != nil || secret.Empty() {
		return sdk.VerifiedWebhook{}, sdk.ErrMissingSecret
	}
	defer secret.Close()
	ts := in.Headers.Get(HeaderTimestamp)
	sigs := in.Headers.Get(HeaderSignature)
	if ts == "" || sigs == "" {
		return sdk.VerifiedWebhook{}, fmt.Errorf("%w: missing signature headers", sdk.ErrInvalidSignature)
	}
	secs, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return sdk.VerifiedWebhook{}, fmt.Errorf("%w: bad timestamp", sdk.ErrInvalidSignature)
	}
	want := Sign(secret.Bytes(), ts, in.RawBody)
	ok := false
	for _, s := range strings.Split(sigs, ",") {
		if hmac.Equal([]byte(strings.TrimSpace(s)), []byte(want)) {
			ok = true
		}
	}
	if !ok {
		return sdk.VerifiedWebhook{}, sdk.ErrInvalidSignature
	}
	sent := time.Unix(secs, 0)
	if err := sdk.CheckReplayWindow(sent, conn.Now(), replayWindow); err != nil {
		return sdk.VerifiedWebhook{}, err
	}
	id, typ, ok := eventHead(in.RawBody)
	if !ok {
		return sdk.VerifiedWebhook{}, fmt.Errorf("%w: body has no event id", sdk.ErrInvalidSignature)
	}
	return sdk.VerifiedWebhook{DedupeKey: id, ProviderEventID: id, EventType: typ, Timestamp: sent,
		RawBody: in.RawBody, Headers: in.Headers}, nil
}

// eventHead returns the event id (the dedupe key, in every shape) and type of a body.
func eventHead(body []byte) (id, typ string, ok bool) {
	if f := shapeOf(body); f != nil {
		ev, err := f.decode(body)
		if err != nil || ev.ID == "" {
			return "", "", false
		}
		return ev.ID, ev.Type, true
	}
	var head struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(body, &head); err != nil || head.ID == "" {
		return "", "", false
	}
	return head.ID, head.Type, true
}

// ParseWebhook implements sdk.Provider. Bodies of every shape parse, whatever the
// connection's current profile: an emulated family's raw status becomes ProviderStatusRaw and
// its event type the observation's, while the state is the same as in the sandbox's own shape.
func (a *Adapter) ParseWebhook(_ context.Context, _ sdk.Connection, v sdk.VerifiedWebhook) ([]sdk.Observation, error) {
	ev, err := decodeEvent(v.RawBody)
	if err != nil {
		return nil, fmt.Errorf("sandbox webhook: %w", err)
	}
	d := ev.Data
	observed, _ := time.Parse(time.RFC3339Nano, d.ObservedAt)
	var failure *sdk.Failure
	if d.FailureCode != "" {
		failure = sdk.NewFailure(sdk.FailureCode(d.FailureCode), "SBX_"+strings.ToUpper(d.FailureCode), d.FailureMessage)
	}
	pref := sdk.PaymentRef{AttemptID: d.AttemptID, ProviderReference: d.Reference, ProviderPaymentID: d.ProviderPaymentID,
		Amount: sdk.Money{Amount: d.Amount, Currency: d.Currency}}
	switch d.Object {
	case "payment":
		obs := &sdk.PaymentObservation{State: sdk.AttemptState(d.Status), ProviderPaymentID: d.ID, ProviderStatusRaw: ev.raw,
			AmountAuthorized: d.Authorized, AmountCaptured: d.Captured, Failure: failure, UTR: d.UTR, RRN: d.RRN,
			ObservedAt: observed, Sequence: d.Sequence, Source: sdk.SourceWebhook, DuplicateProviderPayments: d.Duplicates,
			MethodDetails: sdk.MethodDetails{PayerVPAMasked: d.VPAMasked}}
		if d.CaptureBefore != "" {
			obs.CaptureBefore, _ = time.Parse(time.RFC3339, d.CaptureBefore)
		}
		if d.Fee > 0 {
			obs.ProviderFee = &sdk.Money{Amount: d.Fee, Currency: d.Currency}
			obs.ProviderTax = &sdk.Money{Amount: d.Tax, Currency: d.Currency}
		}
		if !validAttemptState(obs.State) {
			return []sdk.Observation{{Kind: sdk.ObsPayment, EventType: ev.Type, Ignored: true}}, nil
		}
		return []sdk.Observation{{Kind: sdk.ObsPayment, EventType: ev.Type, Payment: obs, PaymentRef: &pref}}, nil
	case "refund":
		pref.ProviderReference = d.PaymentReference
		obs := &sdk.RefundObservation{State: sdk.RefundState(d.Status), ProviderRefundID: d.ID, ProviderStatusRaw: ev.raw,
			Amount: sdk.Money{Amount: d.Amount, Currency: d.Currency}, SpeedProcessed: d.Speed, ARN: d.ARN, UTR: d.UTR,
			Failure: failure, ObservedAt: observed, Sequence: d.Sequence, Source: sdk.SourceWebhook, Origin: d.Origin}
		ref := &sdk.RefundRef{ProviderReference: d.Reference, ProviderRefundID: d.ID, Payment: pref}
		return []sdk.Observation{{Kind: sdk.ObsRefund, EventType: ev.Type, Refund: obs, RefundRef: ref}}, nil
	case "mandate":
		obs := &sdk.MandateObservation{State: sdk.MandateState(d.Status), ProviderMandateID: d.ID, ProviderStatusRaw: ev.raw,
			Failure: failure, ObservedAt: observed, Source: sdk.SourceWebhook}
		ref := &sdk.MandateRef{ProviderReference: d.Reference, ProviderMandateID: d.ID}
		return []sdk.Observation{{Kind: sdk.ObsMandate, EventType: ev.Type, Mandate: obs, MandateRef: ref}}, nil
	case "dispute":
		pref.ProviderReference = d.PaymentReference
		obs := &sdk.DisputeObservation{ProviderDisputeID: d.ID, Payment: pref, Amount: sdk.Money{Amount: d.Amount, Currency: d.Currency},
			Reason: d.Reason, NetworkReasonCode: "SBX-4853", Status: sdk.DisputeStatus(d.Status), ObservedAt: observed}
		if d.EvidenceDueBy != "" {
			obs.EvidenceDueBy, _ = time.Parse(time.RFC3339, d.EvidenceDueBy)
		}
		return []sdk.Observation{{Kind: sdk.ObsDispute, EventType: ev.Type, Dispute: obs}}, nil
	case "qr_code":
		return []sdk.Observation{qrObservation(ev, observed)}, nil
	case "virtual_account":
		return []sdk.Observation{vaObservation(ev, observed)}, nil
	case "transfer":
		return []sdk.Observation{transferObservation(ev, observed)}, nil
	}
	return []sdk.Observation{{EventType: ev.Type, Ignored: true}}, nil
}

func validAttemptState(s sdk.AttemptState) bool {
	switch s {
	case sdk.AttemptRequiresAction, sdk.AttemptProcessing, sdk.AttemptAuthorized, sdk.AttemptSucceeded,
		sdk.AttemptFailed, sdk.AttemptCancelled, sdk.AttemptExpired:
		return true
	}
	return false
}

// deliverDue sends due simulated webhooks through the core's inbound pipeline.
func (a *Adapter) deliverDue(ctx context.Context) error {
	if a.cfg.Deliver == nil || a.cfg.Conn == nil {
		return nil
	}
	return a.tx(ctx, "", "", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT w.id, w.connection_id, w.body, w.bad_signature, w.attempts FROM sandbox_webhooks w
			LEFT JOIN sandbox_clocks c ON c.tenant_id = w.tenant_id
			WHERE w.delivered_at IS NULL AND w.attempts < 10
			  AND w.deliver_at <= $1::timestamptz + make_interval(secs => coalesce(c.offset_seconds, 0))
			ORDER BY w.deliver_at, w.id LIMIT 200 FOR UPDATE OF w SKIP LOCKED`, a.realNow())
		if err != nil {
			return err
		}
		type item struct {
			id       int64
			conn     string
			body     []byte
			bad      bool
			attempts int
		}
		var items []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.id, &it.conn, &it.body, &it.bad, &it.attempts); err != nil {
				rows.Close()
				return err
			}
			items = append(items, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, it := range items {
			derr := a.deliverOne(ctx, it.conn, it.body, it.bad)
			if derr != nil {
				_, err = tx.Exec(ctx, `UPDATE sandbox_webhooks SET attempts=attempts+1, last_error=$2,
					deliver_at = deliver_at + make_interval(secs => 5 * (attempts + 1)) WHERE id=$1`, it.id, truncate(derr.Error(), 500))
			} else {
				_, err = tx.Exec(ctx, `UPDATE sandbox_webhooks SET delivered_at=now(), attempts=attempts+1 WHERE id=$1`, it.id)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func (a *Adapter) deliverOne(ctx context.Context, connID string, body []byte, bad bool) error {
	conn, err := a.cfg.Conn(ctx, connID)
	if err != nil {
		return err
	}
	secret, err := conn.Credentials.Get(ctx, credWebhookSecret)
	if err != nil || secret.Empty() {
		return errors.New("connection has no webhook_secret")
	}
	key := secret.Bytes()
	if bad {
		key = []byte("forged-" + strconv.Itoa(len(key)))
	}
	ts := strconv.FormatInt(a.realNow().Unix(), 10)
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set(HeaderTimestamp, ts)
	h.Set(HeaderSignature, Sign(key, ts, body))
	secret.Close()
	err = a.cfg.Deliver(ctx, connID, sdk.WebhookInput{RawBody: body, Headers: h, ReceivedAt: a.realNow()})
	if bad && err != nil {
		return nil // the forged copy is expected to be rejected
	}
	return err
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
