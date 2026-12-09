package adaptersdk

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"mime/multipart"
	"net/textproto"
	"slices"
	"strings"
	"time"
)

// DisputeAccepter concedes a dispute at the provider. Implemented iff Capabilities.Disputes
// .Accept is declared. Contract 2.5.
type DisputeAccepter interface {
	// AcceptDispute cannot be undone. Accepting a dispute that is already lost or accepted is an
	// error or a success, whichever the provider answers.
	AcceptDispute(ctx context.Context, conn Connection, ref DisputeRef) (DisputeObservation, error)
}

// DisputeLister lists disputes, so that one whose webhook never arrived is still found.
// Implemented iff Capabilities.Disputes.List is declared. Contract 2.5.
type DisputeLister interface {
	ListDisputes(ctx context.Context, conn Connection, q DisputeQuery) (DisputePage, error)
}

// DefenseReasoner lists the defence reasons a dispute can be answered with, and the documents each
// needs. Implemented iff Capabilities.Disputes.Reasons is declared. Contract 2.10.
type DefenseReasoner interface {
	DefenseReasons(ctx context.Context, conn Connection, ref DisputeRef) ([]DefenseReason, error)
}

// DefenseReason is one way to defend a dispute.
type DefenseReason struct {
	Code string `json:"code"`
	// Satisfied: the provider already has what this reason needs.
	Satisfied bool              `json:"satisfied,omitempty"`
	Documents []DefenseDocument `json:"documents"`
}

// Document requirements of a defence reason.
const (
	DocumentRequired    = "required"    // exactly one file
	DocumentOneOrMore   = "one_or_more" // at least one file
	DocumentOptional    = "optional"    // at most one file
	DocumentAlternative = "alternative" // a generic document that may stand in for the required ones
)

// DefenseDocument is a document type a reason takes (EvidenceFile.ProviderType).
type DefenseDocument struct {
	Code        string `json:"code"`
	Requirement string `json:"requirement"`
	// Available: the provider already holds such a document for this dispute.
	Available bool `json:"available,omitempty"`
}

// DisputeQuery asks for the disputes created since From.
type DisputeQuery struct {
	From   time.Time
	Cursor string
}

// DisputePage is one page of disputes. An empty NextCursor ends the list.
type DisputePage struct {
	Disputes   []DisputeObservation
	NextCursor string
}

// Evidence file types: what a document proves. EvidenceFile.Type holds one of them.
const (
	EvidenceReceipt       = "receipt"                // invoice or receipt
	EvidenceShipping      = "shipping"               // proof of shipping or delivery
	EvidenceService       = "service"                // proof that a service was provided
	EvidenceActivityLog   = "activity_log"           // proof that the customer used the service
	EvidenceCommunication = "customer_communication" // messages with the customer
	EvidenceRefund        = "refund"                 // proof of a refund
	EvidenceRefundPolicy  = "refund_policy"          // refund policy shown to the customer
	EvidenceCancellation  = "cancellation"           // proof about a cancellation
	EvidenceTerms         = "terms"                  // terms and conditions
	EvidenceExplanation   = "explanation"            // explanation letter
	EvidenceWithdrawal    = "withdrawal"             // letter in which the customer withdraws the dispute
	EvidenceDuplicate     = "duplicate"              // proof that two charges are separate purchases
	EvidenceOther         = "other"
)

// EvidenceTypes lists every evidence file type.
var EvidenceTypes = []string{EvidenceReceipt, EvidenceShipping, EvidenceService, EvidenceActivityLog, EvidenceCommunication,
	EvidenceRefund, EvidenceRefundPolicy, EvidenceCancellation, EvidenceTerms, EvidenceExplanation, EvidenceWithdrawal,
	EvidenceDuplicate, EvidenceOther}

// EvidenceRules are the provider's limits for evidence. The core checks them before it calls
// SubmitEvidence, so the merchant learns what is missing. Contract 2.5.
type EvidenceRules struct {
	// FileTypes are the EvidenceFile types the provider has a place for (empty: all).
	FileTypes []string `json:"file_types,omitempty"`
	// OneFilePerType: a second file of the same type is refused.
	OneFilePerType bool `json:"one_file_per_type,omitempty"`
	// FileRequired: text alone is not enough.
	FileRequired bool `json:"file_required,omitempty"`
	// MaxText bounds EvidenceText in characters (0: no limit of its own).
	MaxText int `json:"max_text,omitempty"`
	// MaxBytes bounds all files together (0: no limit of its own).
	MaxBytes int64 `json:"max_bytes,omitempty"`
	// NoText: the provider takes documents only, so evidence text is refused (contract 2.10).
	NoText bool `json:"no_text,omitempty"`
	// ContentTypes are the file content types the provider accepts (empty: all; contract 2.10).
	ContentTypes []string `json:"content_types,omitempty"`
}

// EvidenceText joins evidence text into one: the explanation first, then the other fields as
// "Name: value" lines. skip leaves out fields the provider has its own place for.
func EvidenceText(text map[string]string, skip ...string) string {
	var parts []string
	if t := strings.TrimSpace(text["explanation"]); t != "" {
		parts = append(parts, t)
	}
	for _, k := range slices.Sorted(maps.Keys(text)) {
		v := strings.TrimSpace(text[k])
		if k == "" || k == "explanation" || v == "" || slices.Contains(skip, k) {
			continue
		}
		name := strings.ReplaceAll(k, "_", " ")
		parts = append(parts, strings.ToUpper(name[:1])+name[1:]+": "+v)
	}
	return strings.Join(parts, "\n")
}

// EvidenceForm encodes one evidence file and the given fields as multipart/form-data.
func EvidenceForm(fields map[string]string, f EvidenceFile) (body []byte, contentType string, err error) {
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		if err := w.WriteField(k, fields[k]); err != nil {
			return nil, "", err
		}
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, evidenceName(f)))
	h.Set("Content-Type", f.ContentType)
	p, err := w.CreatePart(h)
	if err != nil {
		return nil, "", err
	}
	if _, err := p.Write(f.Data); err != nil {
		return nil, "", err
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return b.Bytes(), w.FormDataContentType(), nil
}

// evidenceName is a plain file name whose extension fits the content: providers check both.
func evidenceName(f EvidenceFile) string {
	ext := map[string]string{"application/pdf": ".pdf", "image/png": ".png", "image/jpeg": ".jpg"}[f.ContentType]
	name := f.Name
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		name = name[:i]
	}
	name = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, name)
	if name == "" {
		name = "evidence"
	}
	return name[:min(len(name), 60)] + ext
}

// NotSubmitted marks an error from a step before the evidence was handed in: nothing was
// submitted, so the merchant may try again.
func NotSubmitted(err error) error {
	ae := *AsAdapterError(err)
	ae.NotProcessed = true
	return &ae
}
