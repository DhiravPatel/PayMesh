// Package ids generates prefixed ULID identifiers (03 §3.2). IDs never encode tenant,
// amount or personal data (REQ-DOM-001).
package ids

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"strings"
	"sync"
	"time"
)

// Prefixes for every object type.
const (
	Payment = "pay_"
	Attempt = "att_"
	Refund  = "rfd_"
	Mandate = "mdt_"
	Plan    = "plan_"
	Coupon  = "cpn_"
	// MRRMovement is one change of a subscription's monthly recurring revenue.
	MRRMovement  = "mrrm_"
	Subscription = "sub_"
	// SubscriptionCharge is one billing period of a subscription.
	SubscriptionCharge = "sch_"
	Dispute            = "dsp_"
	Customer           = "cus_"
	PaymentMethod      = "pmt_"
	Connection         = "conn_"
	RoutingPolicy      = "rtp_"
	RoutingDecision    = "rtd_"
	Event              = "evt_"
	WebhookEndpoint    = "whe_"
	CheckoutSession    = "cs_"
	// CustomerPortalSession is a link to one customer's portal.
	CustomerPortalSession = "cps_"
	// MessageEndpoint receives customer messages for the merchant's SMS or WhatsApp provider.
	MessageEndpoint = "mep_"
	// CustomerMessage is one SMS or WhatsApp message to a customer.
	CustomerMessage = "msg_"
	Operation       = "op_"
	ReconRun        = "rcn_"
	ReconItem       = "rci_"
	Tenant          = "ten_"
	Organization    = "org_"
	User            = "usr_"
	Secret          = "sec_"
	File            = "file_"
	Export          = "exp_"
	PaymentLink     = "plink_"
	// PaymentPage is a public page with items to pay for; PaymentPageItem one of them, and
	// PaymentPageOrder what one customer chose on it.
	PaymentPage      = "ppg_"
	PaymentPageItem  = "ppi_"
	PaymentPageOrder = "ppo_"
	// Batch makes many payment links or refunds; BatchRow is one of them.
	Batch    = "bat_"
	BatchRow = "batr_"
	// ReportSchedule sends a report on a day, week or month; ReportRun is one report sent.
	ReportSchedule = "rps_"
	ReportRun      = "rpr_"
	// QRCode is a UPI QR code customers scan to pay.
	QRCode = "qrc_"
	// VirtualAccount is a bank account number (or UPI ID) customers pay into.
	VirtualAccount = "vacc_"
	// TransferRecipient is an account at the provider that payments are transferred to; Transfer is one
	// transfer, TransferReversal money taken back from one.
	TransferRecipient = "trcp_"
	Transfer          = "xfr_"
	TransferReversal  = "xfrv_"
	// TransferEntry is one movement of a recipient's money: a transfer that arrived, or part of one taken back.
	// The database makes these ids (migration 0054).
	TransferEntry  = "xfe_"
	Invoice        = "inv_"
	Alert          = "alr_"
	AlertChannel   = "alc_"
	Request        = "req_"
	BlocklistEntry = "ble_"
	Session        = "ses_"
	// SecurityKey is a registered WebAuthn credential (security key or passkey).
	SecurityKey = "wac_"
)

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

var (
	mu       sync.Mutex
	lastMS   uint64
	lastRand [10]byte
)

// New returns prefix + a 26-character ULID. Within the same millisecond the random part grows
// by a fresh random step (1 to 2^48), so IDs from one process are strictly increasing yet the
// next one cannot be guessed from the last: an id is never a capability, but it must not be
// enumerable either.
func New(prefix string) string { return prefix + ULIDAt(time.Now()) }

// ULIDAt returns a ULID string for time t.
func ULIDAt(t time.Time) string {
	ms := uint64(t.UnixMilli())
	var fresh [16]byte // 10 bytes for a new random part, 6 for the step
	if _, err := rand.Read(fresh[:]); err != nil {
		panic("ids: crypto/rand failed: " + err.Error())
	}
	mu.Lock()
	var r [10]byte
	if ms != lastMS || addStep(&r, lastRand, fresh[10:]) {
		copy(r[:], fresh[:10])
		lastMS = ms
	}
	lastRand = r
	mu.Unlock()

	var b [16]byte
	b[0] = byte(ms >> 40)
	b[1] = byte(ms >> 32)
	b[2] = byte(ms >> 24)
	b[3] = byte(ms >> 16)
	b[4] = byte(ms >> 8)
	b[5] = byte(ms)
	copy(b[6:], r[:])
	return encode(b)
}

// addStep sets r to last + step + 1 (step is 48 random bits, big-endian) and reports whether the
// 80-bit sum overflowed. On overflow (about one in 2^32 ids in one millisecond) the caller
// starts again from a fresh random part, giving up the order for that one id.
func addStep(r *[10]byte, last [10]byte, step []byte) (overflow bool) {
	var add [10]byte
	copy(add[4:], step)
	carry := uint16(1)
	for i := 9; i >= 0; i-- {
		sum := uint16(last[i]) + uint16(add[i]) + carry
		r[i] = byte(sum)
		carry = sum >> 8
	}
	return carry != 0
}

func encode(b [16]byte) string {
	hi := binary.BigEndian.Uint64(b[:8])
	lo := binary.BigEndian.Uint64(b[8:])
	var out [26]byte
	// 128 bits → 26 base32 chars; first char holds the top 3 bits.
	for i := 25; i >= 0; i-- {
		out[i] = crockford[lo&31]
		lo = (lo >> 5) | (hi << 59)
		hi >>= 5
	}
	return string(out[:])
}

// ErrInvalid is returned for malformed IDs.
var ErrInvalid = errors.New("invalid id")

// Time extracts the timestamp from a prefixed ULID.
func Time(id string) (time.Time, error) {
	i := strings.LastIndexByte(id, '_')
	u := id[i+1:]
	if len(u) != 26 {
		return time.Time{}, ErrInvalid
	}
	var ms uint64
	for k := 0; k < 10; k++ {
		idx := strings.IndexByte(crockford, u[k])
		if idx < 0 {
			return time.Time{}, ErrInvalid
		}
		ms = ms<<5 | uint64(idx)
	}
	return time.UnixMilli(int64(ms)).UTC(), nil
}

// CreatedAround returns the bounds of the created_at of the object with this id, a day around
// the time in it. payments is partitioned by created_at: a lookup by id alone plans, locks and
// reads every month the installation has ever run.
func CreatedAround(id string) (from, to time.Time) {
	t, err := Time(id)
	if err != nil || t.Year() > 9998 {
		return time.Unix(0, 0).UTC(), time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	return t.AddDate(0, 0, -1), t.AddDate(0, 0, 1)
}

// Valid reports whether id has the prefix and a well-formed ULID.
func Valid(id, prefix string) bool {
	if !strings.HasPrefix(id, prefix) || len(id) != len(prefix)+26 {
		return false
	}
	for _, c := range id[len(prefix):] {
		if !strings.ContainsRune(crockford, c) {
			return false
		}
	}
	return true
}

// Random returns n characters drawn uniformly from [0-9a-zA-Z] using crypto/rand (rejection
// sampling, no modulo bias). Used for API key secrets and client secrets.
func Random(n int) string {
	const alphabet = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	out := make([]byte, 0, n)
	buf := make([]byte, n*2)
	for len(out) < n {
		if _, err := rand.Read(buf); err != nil {
			panic("ids: crypto/rand failed: " + err.Error())
		}
		for _, v := range buf {
			if v < 248 { // 248 = 4*62; reject the biased tail
				out = append(out, alphabet[int(v)%62])
				if len(out) == n {
					break
				}
			}
		}
	}
	return string(out)
}
