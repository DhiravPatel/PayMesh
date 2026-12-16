package adaptersdk

import (
	"fmt"
	"slices"
	"time"
)

// Capabilities declares what an adapter supports for a connection (05 §5.3.3).
// REQ-ADP-001: a capability MUST NOT be declared true unless a conformance test for it passes
// against the provider's test environment or a dated recorded fixture.
type Capabilities struct {
	Methods     []MethodCapability `json:"methods"`
	Currencies  []string           `json:"currencies"`
	Countries   []string           `json:"countries,omitempty"`
	Payment     PaymentCaps        `json:"payment"`
	Refund      RefundCaps         `json:"refund"`
	Webhooks    WebhookCaps        `json:"webhooks"`
	Idempotency IdempotencyCaps    `json:"idempotency"`
	Status      StatusCaps         `json:"status"`
	Mandates    *MandateCaps       `json:"mandates,omitempty"`
	Settlement  *SettlementCaps    `json:"settlement,omitempty"`
	Disputes    *DisputeCaps       `json:"disputes,omitempty"`
	QRCodes     *QRCaps            `json:"qr_codes,omitempty"` // contract 2.11
	// VirtualAccounts: contract 2.12.
	VirtualAccounts *VACaps `json:"virtual_accounts,omitempty"`
	// Transfers: contract 2.13.
	Transfers *TransferCaps `json:"transfers,omitempty"`
	Limits    []Limit       `json:"limits,omitempty"`
	Sandbox   bool          `json:"sandbox"`
}

// MethodCapability declares one method and its flows.
type MethodCapability struct {
	Type     MethodType `json:"type"`
	Flows    []string   `json:"flows"`
	Networks []string   `json:"networks,omitempty"`
	Banks    []string   `json:"banks,omitempty"`
	Wallets  []string   `json:"wallets,omitempty"`
	Verified Maturity   `json:"verified"`
}

// PaymentCaps are payment-operation capabilities.
//
// ThreeDS declares that the adapter honours CreatePaymentRequest.RequestThreeDS for card
// payments (contract 2.1): it asks the provider for 3-D Secure when requested. The core relies on
// it to re-attempt an authentication_required soft decline on the same connection (06 §6.9.5).
// Do not declare it merely because the provider's hosted page may run 3DS on its own.
type PaymentCaps struct {
	ManualCapture            bool   `json:"manual_capture"`
	PartialCapture           bool   `json:"partial_capture"`
	MultipleCapture          bool   `json:"multiple_capture"`
	Void                     bool   `json:"void"`
	CancelPending            bool   `json:"cancel_pending"`
	ThreeDS                  bool   `json:"three_ds"` // honours CreatePaymentRequest.RequestThreeDS (see PaymentCaps doc)
	SaveMethod               bool   `json:"save_method"`
	ProviderReferenceMaxLen  int    `json:"provider_reference_max_len"`
	ProviderReferenceCharset string `json:"provider_reference_charset,omitempty"` // regex
}

// IdempotencyStrength of a provider operation.
//
//	strong = provider documents that a repeated request with the same key never creates a
//	         second side effect and returns the original result.
//	weak   = provider rejects a duplicate merchant reference but does not return the original
//	         result; the core must then use status inquiry.
//	none   = no protection; never resend.
type IdempotencyStrength string

// Idempotency strengths.
const (
	IdempotencyNone   IdempotencyStrength = "none"
	IdempotencyWeak   IdempotencyStrength = "weak"
	IdempotencyStrong IdempotencyStrength = "strong"
)

// IdempotencyCaps declares provider idempotency for side-effecting operations.
type IdempotencyCaps struct {
	CreatePayment IdempotencyStrength `json:"create_payment"`
	CreateRefund  IdempotencyStrength `json:"create_refund"`
	Capture       IdempotencyStrength `json:"capture,omitempty"`
	Void          IdempotencyStrength `json:"void,omitempty"`
	Mandate       IdempotencyStrength `json:"mandate,omitempty"`
	KeyHeader     string              `json:"key_header,omitempty"`
	KeyMaxLen     int                 `json:"key_max_len,omitempty"`
	KeyValidity   time.Duration       `json:"key_validity,omitempty"` // minimum documented validity
}

// For returns the idempotency strength for an operation kind (see operations kinds in core).
func (c IdempotencyCaps) For(op string) IdempotencyStrength {
	var s IdempotencyStrength
	switch op {
	case "payment_create", "payment_confirm", "mandate_execute":
		s = c.CreatePayment
	case "refund_create":
		s = c.CreateRefund
	case "capture":
		s = c.Capture
	case "void", "cancel_pending":
		s = c.Void
	case "mandate_create", "mandate_revoke":
		s = c.Mandate
	}
	if s == "" {
		return IdempotencyNone
	}
	return s
}

// StatusCaps declares status inquiry support.
type StatusCaps struct {
	ByProviderReference bool          `json:"by_provider_reference"` // critical for lost responses
	ByProviderID        bool          `json:"by_provider_id"`
	VisibilityDelay     time.Duration `json:"visibility_delay"`
	ConsistentRead      bool          `json:"consistent_read"`
	RefundStatus        bool          `json:"refund_status"`
}

// WebhookCaps declares the provider webhook scheme.
type WebhookCaps struct {
	Supported       bool          `json:"supported"`
	SignatureScheme string        `json:"signature_scheme,omitempty"`
	HasEventID      bool          `json:"has_event_id"`
	HasTimestamp    bool          `json:"has_timestamp"`
	ReplayWindow    time.Duration `json:"replay_window,omitempty"`
	RequiresAckBody string        `json:"requires_ack_body,omitempty"`
	Events          []string      `json:"events,omitempty"`
}

// RefundCaps declares refund support.
type RefundCaps struct {
	Supported     bool `json:"supported"`
	Partial       bool `json:"partial"`
	Multiple      bool `json:"multiple"`
	Instant       bool `json:"instant"`
	StatusInquiry bool `json:"status_inquiry"`
	OnDisputed    bool `json:"on_disputed"`
	WindowDays    int  `json:"window_days"` // 0 = unknown
	// ByPayment: a refund goes to the provider payment named in PaymentRef.ProviderPaymentID, not
	// to an order, so one of several payments of an order can be refunded (contract 2.3). The
	// core then sends only the provider's ids, without our reference.
	ByPayment bool `json:"by_payment"`
}

// MandateCaps declares mandate support.
type MandateCaps struct {
	Methods          []MethodType     `json:"methods"`
	Pause            bool             `json:"pause"`
	PreDebitLeadTime time.Duration    `json:"pre_debit_lead_time,omitempty"`
	MaxAmountNoAuth  map[string]int64 `json:"max_amount_no_auth,omitempty"` // per currency; configurable data
	// MaxAmount is the highest limit a mandate may have, per currency (contract 2.7).
	MaxAmount map[string]int64 `json:"max_amount,omitempty"`
	// Flows and Currencies limit a method; one not listed accepts all flows (types of
	// international_apm) and all currencies of the connection.
	Flows      map[MethodType][]string `json:"flows,omitempty"`
	Currencies map[MethodType][]string `json:"currencies,omitempty"`
	// Frequencies lists the accepted frequencies per method; a method not listed accepts all.
	Frequencies map[MethodType][]string `json:"frequencies,omitempty"`
	// NeedsContact: the customer must have an e-mail address and a phone number.
	NeedsContact bool `json:"needs_contact"`
	// FirstPayment: CreateMandateRequest.FirstPayment is honoured.
	FirstPayment bool `json:"first_payment"`
	// SetupWithPayment: CreatePaymentRequest.MandateSetup is honoured.
	SetupWithPayment bool `json:"setup_with_payment"`
	// ScheduleAhead is how far ahead ExecuteMandateRequest.DebitAt may be. 0: the provider debits
	// as soon as its rules allow and takes no date.
	ScheduleAhead time.Duration `json:"schedule_ahead,omitempty"`
	// DebitWindow is how long after the debit date the result can take. 0: one day.
	DebitWindow time.Duration `json:"debit_window,omitempty"`
}

// SettlementCaps declares reconciliation data access.
type SettlementCaps struct {
	Settlements  bool `json:"settlements"`
	Transactions bool `json:"transactions"`
	// Reports: the provider announces report files in webhooks (ObsReport) and the adapter
	// downloads them (ReportFetcher). Contract 2.10.
	Reports bool `json:"reports,omitempty"`
}

// DisputeCaps declares dispute support.
type DisputeCaps struct {
	Webhooks bool `json:"webhooks"`
	API      bool `json:"api"`
	Evidence bool `json:"evidence"`
	Accept   bool `json:"accept"`
	List     bool `json:"list"`
	// Reasons: evidence needs a defence reason chosen from the provider's list for the dispute,
	// and each file the provider's document type for that reason (DefenseReasoner). Contract 2.10.
	Reasons bool `json:"reasons,omitempty"`
	// StatusByWebhook: the provider cannot be asked for a dispute's status; only webhooks report
	// it, and the core never calls GetDispute. Contract 2.10.
	StatusByWebhook bool `json:"status_by_webhook,omitempty"`
	// Rules are the provider's limits for evidence.
	Rules *EvidenceRules `json:"rules,omitempty"`
}

// Limit is a per-method amount range.
type Limit struct {
	Method   MethodType `json:"method"`
	Currency string     `json:"currency"`
	Min      int64      `json:"min"`
	Max      int64      `json:"max"` // 0 = no adapter-declared maximum
}

// SupportsMethod reports whether the method type and flow are declared, returning the capability.
func (c Capabilities) SupportsMethod(t MethodType, flow string) (MethodCapability, bool) {
	for _, m := range c.Methods {
		if m.Type != t {
			continue
		}
		if flow == "" || len(m.Flows) == 0 || slices.Contains(m.Flows, flow) {
			return m, true
		}
	}
	return MethodCapability{}, false
}

// SupportsCurrency reports whether a currency is declared.
func (c Capabilities) SupportsCurrency(cur string) bool {
	return len(c.Currencies) == 0 || slices.Contains(c.Currencies, cur)
}

// LimitFor returns the adapter-declared limit for a method and currency.
func (c Capabilities) LimitFor(t MethodType, cur string) (Limit, bool) {
	for _, l := range c.Limits {
		if l.Method == t && (l.Currency == "" || l.Currency == cur) {
			return l, true
		}
	}
	return Limit{}, false
}

// CheckInterfaces verifies that optional interfaces match declared capabilities
// (REQ-ADP-002). The registry refuses to load an adapter on mismatch.
func CheckInterfaces(p Provider, c Capabilities) error {
	type pair struct {
		name     string
		declared bool
		has      bool
	}
	_, capturer := Optional[Capturer](p)
	_, voider := Optional[Voider](p)
	_, canceller := Optional[Canceller](p)
	_, mandates := Optional[MandateProvider](p)
	_, settle := Optional[SettlementReporter](p)
	_, txns := Optional[TransactionLister](p)
	_, disputes := Optional[DisputeProvider](p)
	_, accepter := Optional[DisputeAccepter](p)
	_, lister := Optional[DisputeLister](p)
	_, reasoner := Optional[DefenseReasoner](p)
	_, fetcher := Optional[ReportFetcher](p)
	_, qr := Optional[QRCoder](p)
	_, va := Optional[VirtualAccounter](p)
	_, xfr := Optional[Transferrer](p)
	checks := []pair{
		{"Capturer/manual_capture", c.Payment.ManualCapture, capturer},
		{"Voider/void", c.Payment.Void, voider},
		{"Canceller/cancel_pending", c.Payment.CancelPending, canceller},
		{"MandateProvider/mandates", c.Mandates != nil, mandates},
		{"SettlementReporter/settlement.settlements", c.Settlement != nil && c.Settlement.Settlements, settle},
		{"TransactionLister/settlement.transactions", c.Settlement != nil && c.Settlement.Transactions, txns},
		{"DisputeProvider/disputes.api", c.Disputes != nil && c.Disputes.API, disputes},
		{"DisputeAccepter/disputes.accept", c.Disputes != nil && c.Disputes.Accept, accepter},
		{"DisputeLister/disputes.list", c.Disputes != nil && c.Disputes.List, lister},
		{"DefenseReasoner/disputes.reasons", c.Disputes != nil && c.Disputes.Reasons, reasoner},
		{"ReportFetcher/settlement.reports", c.Settlement != nil && c.Settlement.Reports, fetcher},
		{"QRCoder/qr_codes", c.QRCodes != nil, qr},
		{"VirtualAccounter/virtual_accounts", c.VirtualAccounts != nil, va},
		{"Transferrer/transfers", c.Transfers != nil, xfr},
	}
	for _, ch := range checks {
		if ch.declared != ch.has {
			return fmt.Errorf("adapter %s: capability/interface mismatch for %s (declared=%v implemented=%v)",
				p.Code(), ch.name, ch.declared, ch.has)
		}
	}
	if c.Payment.PartialCapture && !c.Payment.ManualCapture {
		return fmt.Errorf("adapter %s: partial_capture requires manual_capture", p.Code())
	}
	if q := c.QRCodes; q != nil {
		if len(q.Usages) == 0 || len(q.Currencies) == 0 {
			return fmt.Errorf("adapter %s: qr_codes needs usages and currencies", p.Code())
		}
		for _, u := range q.Usages {
			if u != QRSingleUse && u != QRMultipleUse {
				return fmt.Errorf("adapter %s: unknown qr_codes usage %q", p.Code(), u)
			}
		}
	}
	if v := c.VirtualAccounts; v != nil {
		if len(v.Receivers) == 0 || len(v.Currencies) == 0 {
			return fmt.Errorf("adapter %s: virtual_accounts needs receivers and currencies", p.Code())
		}
		for _, r := range v.Receivers {
			if r != VAReceiverBankAccount && r != VAReceiverVPA {
				return fmt.Errorf("adapter %s: unknown virtual_accounts receiver %q", p.Code(), r)
			}
		}
	}
	if c.Transfers != nil && len(c.Transfers.Currencies) == 0 {
		return fmt.Errorf("adapter %s: transfers needs currencies", p.Code())
	}
	if c.Refund.Multiple && !c.Refund.Partial {
		return fmt.Errorf("adapter %s: refund.multiple requires refund.partial", p.Code())
	}
	for _, m := range c.Methods {
		if !m.Type.Valid() {
			return fmt.Errorf("adapter %s: unknown method type %q", p.Code(), m.Type)
		}
		if m.Verified != "" && !m.Verified.Valid() {
			return fmt.Errorf("adapter %s: unknown maturity %q for %s", p.Code(), m.Verified, m.Type)
		}
	}
	for _, s := range []IdempotencyStrength{c.Idempotency.CreatePayment, c.Idempotency.CreateRefund} {
		switch s {
		case "", IdempotencyNone, IdempotencyWeak, IdempotencyStrong:
		default:
			return fmt.Errorf("adapter %s: invalid idempotency strength %q", p.Code(), s)
		}
	}
	return nil
}
