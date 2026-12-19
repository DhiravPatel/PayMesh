// Package adaptersdk defines the provider adapter contract (spec chapter 05).
//
// Every payment provider integration implements Provider. Optional capabilities are
// separate interfaces detected by type assertion and cross-checked against the
// declared Capabilities at registration (REQ-ADP-002).
//
// Rules every adapter MUST follow (05 §5.1):
//   - translate normalized requests to provider calls and provider responses/webhooks to
//     normalized observations;
//   - never decide payment state, choose providers, retry across operations, write to the
//     database, log secrets, or read other tenants' data;
//   - return Go errors only for transport/protocol problems (*AdapterError). A decline is a
//     PaymentObservation{State: Failed} with a nil error.
package adaptersdk

import (
	"context"
	"strconv"
	"strings"
)

// ContractVersion is the version of this contract. Adapters declare the contract version they
// were built against in AdapterInfo.ContractVersion (manifest `contract`); the core accepts any
// adapter of the current major whose minor is not newer than its own. A minor release only adds
// optional fields and capabilities; an adapter that declares an older minor is treated as not
// knowing them (see CanRequestThreeDS).
//
// Changelog:
//   - 2.16: setup help in the manifest: Manifest.Setup and CredentialField.Help, .Prefixes, .Pattern and
//     .AfterWebhook (a webhook secret the provider issues only once it has the webhook URL).
//   - 2.15: TransferCaps.MandateDebits (the payments of a mandate can be transferred too).
//   - 2.14: TransferCaps.Idempotent (the core repeats a lost CreateTransfers or ReverseTransfer with the
//     same ids) and TransferCaps.MinDelay (transfers only that long after the capture).
//   - 2.13: transfers of payments to recipient accounts: Transferrer (Capabilities.Transfers) and the
//     ObsTransfer observation.
//   - 2.12: virtual accounts: VirtualAccounter (Capabilities.VirtualAccounts), the ObsVirtualAccount
//     observation and MethodDetails.TransferMode, .PayerAccountLast4 and .PayerIFSC.
//   - 2.11: UPI QR codes: QRCoder (Capabilities.QRCodes) and the ObsQRCode observation. Payments made
//     with a code are started by the customer; the core records them from the observation.
//   - 2.10: DefenseReasoner (Disputes.Reasons), EvidenceRequest.Reason, EvidenceFile.ProviderType,
//     EvidenceRules.NoText and .ContentTypes, Disputes.StatusByWebhook (GetDispute is never called);
//     ReportFetcher (Settlement.Reports) and the ObsReport observation.
//   - 2.8: TxnRecord.BalanceCurrency.
//   - 2.9: Unreadable of TxnPage, SettlementPage and SettlementItemPage.
//   - 2.7: MandateCaps.MaxAmount.
//   - 2.6: mandates at real providers. MandateCaps.Flows, .Currencies, .Frequencies, .NeedsContact, .FirstPayment,
//     .SetupWithPayment, .ScheduleAhead and .DebitWindow; MandateRef.Method and .ProviderCustomerID;
//     MandateObservation.ProviderCustomerID; ExecuteMandateRequest.Customer and .Description;
//     PaymentRef.Mandate (set for mandate debits). RevokeMandate may return no State: the provider
//     accepted the revocation and confirms it later. CreateMandateRequest.ReturnURL is a PayMesh URL.
//   - 2.5: DisputeAccepter and DisputeLister (Disputes.Accept, .List), Disputes.Rules and
//     EvidenceFile.Type. DisputeObservation.ObservedAt decides whether a dispute may go back from
//     under review to needing a response, so it must be the provider's time of the event.
//   - 2.4: Settlement.Items and .ItemsIncluded (a payout listed together with its transactions).
//     An adapter may declare Settlement.Settlements without Settlement.Transactions.
//   - 2.3: PaymentObservation.CaptureFailed (an accepted capture that did not go through) and
//     RefundCaps.ByPayment (a refund names one provider payment, not an order).
//   - 2.2: saved methods with a provider-side customer record: CreatePaymentRequest
//     .ProviderCustomerID and .OffSession, SavedToken.ProviderCustomerID, and the optional
//     MethodRemover interface; CreatePaymentRequest.BillingAddress and .ShippingAddress.
//   - 2.1: CreatePaymentRequest.RequestThreeDS; PaymentCaps.ThreeDS now means "honours
//     RequestThreeDS" (an adapter that cannot map it must not declare ThreeDS).
//   - 2.0: initial contract of this major.
const ContractVersion = "2.16"

// CanRequestThreeDS reports whether the core may set CreatePaymentRequest.RequestThreeDS on a
// connection of this adapter: the adapter declares Payment.ThreeDS and was built against
// contract 2.1 or later of the current major (before 2.1, ThreeDS had no request field behind
// it). Fail-closed: an empty or unparsable contract version yields false.
func CanRequestThreeDS(info AdapterInfo, caps Capabilities) bool {
	if !caps.Payment.ThreeDS {
		return false
	}
	major, minor, ok := parseContract(info.ContractVersion)
	curMajor, _, _ := parseContract(ContractVersion)
	return ok && major == curMajor && minor >= 1
}

// ContractCompatible reports whether an adapter declaring contract version v can be loaded by
// this core: same major, minor not newer than ContractVersion.
func ContractCompatible(v string) bool {
	major, minor, ok := parseContract(v)
	curMajor, curMinor, _ := parseContract(ContractVersion)
	return ok && major == curMajor && minor <= curMinor
}

func parseContract(v string) (major, minor int, ok bool) {
	ma, mi, found := strings.Cut(v, ".")
	if !found {
		mi = "0"
	}
	var err error
	if major, err = strconv.Atoi(ma); err != nil || major < 0 {
		return 0, 0, false
	}
	if minor, err = strconv.Atoi(mi); err != nil || minor < 0 {
		return 0, 0, false
	}
	return major, minor, true
}

// Provider is the minimal interface every adapter implements.
type Provider interface {
	// Code is the stable lowercase identifier, e.g. "razorpay". Never changes.
	Code() string
	// Info returns adapter metadata (version, docs URL, reviewed API version, maintainer).
	Info() AdapterInfo
	// Capabilities returns what this adapter supports for the given connection config.
	// Capabilities can depend on account configuration (e.g. methods enabled on the account).
	Capabilities(ctx context.Context, conn Connection) (Capabilities, error)
	// ValidateCredentials makes a harmless authenticated call to verify credentials.
	ValidateCredentials(ctx context.Context, conn Connection) error

	CreatePayment(ctx context.Context, conn Connection, req CreatePaymentRequest) (PaymentObservation, error)
	GetPayment(ctx context.Context, conn Connection, ref PaymentRef) (PaymentObservation, error)

	CreateRefund(ctx context.Context, conn Connection, req CreateRefundRequest) (RefundObservation, error)
	GetRefund(ctx context.Context, conn Connection, ref RefundRef) (RefundObservation, error)

	// VerifyWebhook checks authenticity only. It MUST NOT parse business fields beyond what
	// the signature scheme requires. Returns a dedupe key. An authenticity failure MUST be
	// returned as ErrInvalidSignature (wrapped is fine); a timestamp outside the replay window
	// as ErrReplayWindow.
	VerifyWebhook(ctx context.Context, conn Connection, in WebhookInput) (VerifiedWebhook, error)
	// ParseWebhook converts a verified webhook into zero or more observations. Unknown
	// event types MUST yield an Observation with Ignored=true (or no observation), never an error.
	ParseWebhook(ctx context.Context, conn Connection, v VerifiedWebhook) ([]Observation, error)
}

// Capturer is implemented by adapters whose capabilities declare Payment.ManualCapture.
type Capturer interface {
	Capture(ctx context.Context, conn Connection, req CaptureRequest) (PaymentObservation, error)
}

// Voider is implemented by adapters whose capabilities declare Payment.Void.
type Voider interface {
	Void(ctx context.Context, conn Connection, req VoidRequest) (PaymentObservation, error)
}

// Canceller cancels/expires a pending provider order to reduce late successes.
// Implemented iff Payment.CancelPending is declared.
type Canceller interface {
	CancelPending(ctx context.Context, conn Connection, ref PaymentRef) (PaymentObservation, error)
}

// MandateProvider is implemented iff Capabilities.Mandates is non-nil.
type MandateProvider interface {
	CreateMandate(ctx context.Context, conn Connection, req CreateMandateRequest) (MandateObservation, error)
	GetMandate(ctx context.Context, conn Connection, ref MandateRef) (MandateObservation, error)
	ExecuteMandate(ctx context.Context, conn Connection, req ExecuteMandateRequest) (PaymentObservation, error)
	RevokeMandate(ctx context.Context, conn Connection, ref MandateRef) (MandateObservation, error)
}

// SettlementReporter is implemented iff Capabilities.Settlement.Settlements is declared.
type SettlementReporter interface {
	ListSettlements(ctx context.Context, conn Connection, q SettlementQuery) (SettlementPage, error)
	ListSettlementItems(ctx context.Context, conn Connection, settlementID string, cursor string) (SettlementItemPage, error)
}

// TransactionLister is implemented iff Capabilities.Settlement.Transactions is declared.
// Used for reconciliation pulls.
type TransactionLister interface {
	ListTransactions(ctx context.Context, conn Connection, q TxnQuery) (TxnPage, error)
}

// DisputeProvider is implemented iff Capabilities.Disputes is non-nil and Disputes.API is true.
type DisputeProvider interface {
	GetDispute(ctx context.Context, conn Connection, ref DisputeRef) (DisputeObservation, error)
	SubmitEvidence(ctx context.Context, conn Connection, req EvidenceRequest) (DisputeObservation, error)
}

// ReportFetcher downloads a report file the provider announced in a webhook (an ObsReport
// observation). The core imports it like an uploaded report. Implemented iff
// Capabilities.Settlement.Reports is declared. Contract 2.10.
type ReportFetcher interface {
	// FetchReport returns the file's bytes. name is ReportNotice.Name as the adapter's own
	// ParseWebhook returned it; the adapter builds the address itself and never follows a URL
	// from an unsigned field. A file larger than limit bytes is an error (ErrBadRequest).
	FetchReport(ctx context.Context, conn Connection, name string, limit int64) ([]byte, error)
}

// MethodRemover removes a saved method at the provider after the merchant detached it or the
// customer was erased. Optional, no capability flag; an adapter that declares Payment.SaveMethod
// should implement it whenever the provider has such a call. Contract 2.2.
type MethodRemover interface {
	// RemoveMethod is idempotent: a method (or customer record) the provider no longer knows is
	// a success.
	RemoveMethod(ctx context.Context, conn Connection, ref SavedMethodRef) error
}

// HealthProber is a cheap read-only probe for synthetic health checks. Optional; no
// capability flag is required.
type HealthProber interface {
	Probe(ctx context.Context, conn Connection) error
}
