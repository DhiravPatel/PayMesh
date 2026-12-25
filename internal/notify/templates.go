package notify

import (
	"context"
	"fmt"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
)

// The messages are plain text with fixed English wording. Values that come from users or
// tenants (names, descriptions, user agents) pass through cleanLine: no control characters,
// bounded length.

func stamp(t time.Time) string { return t.UTC().Format("2 Jan 2006 15:04 MST") }

// Invitation is an invitation to join a tenant.
type Invitation struct {
	To        string
	Tenant    string // tenant name
	Role      string
	InvitedBy string // the inviter's name or e-mail address; empty for an API key
	Link      string // accept link (token in the fragment)
	ExpiresAt time.Time
}

// Invitation queues an invitation e-mail.
func (m *Mailer) Invitation(ctx context.Context, tx db.Tx, in Invitation) error {
	who := "An administrator"
	if in.InvitedBy != "" {
		who = cleanLine(in.InvitedBy, 120)
	}
	tenant := cleanLine(in.Tenant, 100)
	text := fmt.Sprintf(`Hello,

%s invited you to join "%s" on PayMesh with the %s role.

Accept the invitation:
%s

The link works once and expires on %s. If you were not expecting this invitation, ignore this e-mail.
`, who, tenant, cleanLine(in.Role, 40), in.Link, stamp(in.ExpiresAt))
	return m.Enqueue(ctx, tx, Message{To: in.To, Kind: "invitation", Subject: fmt.Sprintf("You are invited to %s on PayMesh", tenant), Text: text})
}

// PasswordReset is a self-service password reset link.
type PasswordReset struct {
	To        string
	Link      string
	ExpiresAt time.Time
	IP        string // requesting client, when known
}

// PasswordReset queues the reset e-mail.
func (m *Mailer) PasswordReset(ctx context.Context, tx db.Tx, in PasswordReset) error {
	from := ""
	if in.IP != "" {
		from = " from IP address " + cleanLine(in.IP, 60)
	}
	text := fmt.Sprintf(`Hello,

Someone asked to reset the password of the PayMesh account %s%s.

Choose a new password:
%s

The link works once and expires on %s. If you did not ask for this, ignore this e-mail: your password stays the same.
`, in.To, from, in.Link, stamp(in.ExpiresAt))
	return m.Enqueue(ctx, tx, Message{To: in.To, Kind: "password_reset", Subject: "Reset your PayMesh password", Text: text})
}

// Security events reported to the account owner (ASVS V2.2.3, V2.5.5).
const (
	EventPasswordChanged        = "password_changed"
	EventPasswordReset          = "password_reset"
	EventTOTPEnabled            = "totp_enabled"
	EventTOTPDisabled           = "totp_disabled"
	EventSecurityKeyAdded       = "security_key_added"
	EventPasskeyAdded           = "passkey_added"
	EventSecurityKeyRemoved     = "security_key_removed"
	EventRecoveryCodesGenerated = "recovery_codes_generated"
	EventRecoveryCodeUsed       = "recovery_code_used"
	EventAccountLocked          = "account_locked"
	EventNewDevice              = "new_device_sign_in"
	EventMFAReset               = "mfa_reset"
	EventTOTPReused             = "totp_reused"
)

// SecurityNotice describes one security-relevant change of a user's account.
type SecurityNotice struct {
	To        string
	Event     string
	At        time.Time
	IP        string
	UserAgent string
	// Detail is event specific: the security key's name, or the recovery codes left.
	Detail string
}

func (n SecurityNotice) sentence() (subject, text string) {
	d := cleanLine(n.Detail, 100)
	switch n.Event {
	case EventPasswordChanged:
		return "Your password was changed", "The password of your PayMesh account was changed. Your other sessions were signed out."
	case EventPasswordReset:
		return "Your password was reset", "The password of your PayMesh account was reset with an e-mailed link. Every session was signed out."
	case EventTOTPEnabled:
		return "An authenticator app was added", "An authenticator app was set up for two-step verification on your PayMesh account."
	case EventTOTPDisabled:
		return "Your authenticator app was turned off", "The authenticator app was removed from two-step verification on your PayMesh account."
	case EventSecurityKeyAdded:
		return "A security key was added", fmt.Sprintf("The security key %q was added to your PayMesh account.", d)
	case EventPasskeyAdded:
		return "A passkey was added", fmt.Sprintf("The passkey %q was added to your PayMesh account. It signs in without your password. If this was not you, remove it under Settings, Security, and change your password.", d)
	case EventSecurityKeyRemoved:
		return "A security key was removed", fmt.Sprintf("The security key %q was removed from your PayMesh account.", d)
	case EventRecoveryCodesGenerated:
		return "New recovery codes were created", "New recovery codes were created for your PayMesh account. The earlier codes no longer work."
	case EventRecoveryCodeUsed:
		return "A recovery code was used", fmt.Sprintf("A recovery code was used for two-step verification on your PayMesh account. Recovery codes left: %s. Create new codes in Settings → Security when few are left.", d)
	case EventAccountLocked:
		return "Your account was locked", "Your PayMesh account was locked for 15 minutes after 10 failed sign-in attempts (wrong passwords or codes)."
	case EventNewDevice:
		return "New sign-in to your account", "Your PayMesh account was signed in to from a browser PayMesh does not recognise."
	case EventMFAReset:
		return "Two-step verification was reset", "An operator of this PayMesh server removed every two-step verification method from your account and signed out every session. Set up two-step verification again in Settings → Security."
	case EventTOTPReused:
		return "An authentication code was used twice", "Someone entered your password or a password reset link, and then an authenticator app code that had already been used. The code was refused. " +
			"This also happens when you enter the same code twice: wait for the next one."
	}
	return "Security change", "A security setting of your PayMesh account changed."
}

// Security queues a security notice. The footer tells the user what to do if it was not them.
func (m *Mailer) Security(ctx context.Context, tx db.Tx, n SecurityNotice) error {
	if !m.Enabled() {
		return nil
	}
	subject, sentence := n.sentence()
	var b strings.Builder
	fmt.Fprintf(&b, "Hello,\n\n%s\n\nAccount: %s\nWhen: %s\n", sentence, n.To, stamp(n.At))
	if n.IP != "" {
		fmt.Fprintf(&b, "IP address: %s\n", cleanLine(n.IP, 60))
	}
	if n.UserAgent != "" {
		fmt.Fprintf(&b, "Browser: %s\n", cleanLine(n.UserAgent, 200))
	}
	fmt.Fprintf(&b, "\nIf this was you, there is nothing to do. If it was not, reset your password now (%s), "+
		"check two-step verification and your signed-in sessions in Settings → Security, and tell an administrator of your account.\n",
		m.Link("/dashboard/forgot-password"))
	return m.Enqueue(ctx, tx, Message{To: n.To, Kind: "security_notice", Subject: "PayMesh security notice: " + subject, Text: b.String()})
}

// WebhookEndpointDisabled tells a tenant owner that an endpoint was disabled automatically.
type WebhookEndpointDisabled struct {
	TenantID    string
	To          string
	Tenant      string
	Environment string
	EndpointID  string
	URL         string
	Reason      string
}

// WebhookEndpointDisabled queues the notice (spec 07 §7.2.3 "owner notified by email").
func (m *Mailer) WebhookEndpointDisabled(ctx context.Context, tx db.Tx, in WebhookEndpointDisabled) error {
	text := fmt.Sprintf(`Hello,

PayMesh disabled the %s webhook endpoint
%s
of "%s" because there was %s.

Events are no longer sent to it, and its pending deliveries were moved to the dead-letter queue.
Fix the endpoint, enable it again and redeliver the failed events:
%s
`, cleanLine(in.Environment, 10), cleanLine(in.URL, 500), cleanLine(in.Tenant, 100), cleanLine(in.Reason, 200),
		m.linkIn("/dashboard/webhooks/"+in.EndpointID, in.Environment, in.TenantID))
	return m.Enqueue(ctx, tx, Message{To: in.To, Kind: "webhook_endpoint_disabled",
		Subject: "Webhook endpoint disabled for " + cleanLine(in.Tenant, 100), Text: text})
}

// RefundBurst tells a tenant owner about an unusual number or value of live refunds
// (internal/anomaly).
type RefundBurst struct {
	TenantID        string
	To              string
	Tenant          string
	Since, Until    time.Time
	Refunds         int
	UsualBusyHour   int
	Amounts         []string // formatted, one per currency, e.g. "INR 1250.00"
	TopActor        string   // user or API key that created the most; may be empty
	TopActorRefunds int
}

// RefundBurst queues the notice (ASVS V11.1.8).
func (m *Mailer) RefundBurst(ctx context.Context, tx db.Tx, in RefundBurst) error {
	tenant := cleanLine(in.Tenant, 100)
	var b strings.Builder
	fmt.Fprintf(&b, "Hello,\n\nPayMesh noticed unusual refund activity in the live environment of \"%s\".\n\n", tenant)
	fmt.Fprintf(&b, "Refunds: %d", in.Refunds)
	if len(in.Amounts) > 0 {
		fmt.Fprintf(&b, " (%s)", cleanLine(strings.Join(in.Amounts, ", "), 300))
	}
	fmt.Fprintf(&b, "\nBetween: %s and %s\nA usual busy hour: %d\n", stamp(in.Since), stamp(in.Until), in.UsualBusyHour)
	if in.TopActor != "" {
		fmt.Fprintf(&b, "Most created by: %s (%d)\n", cleanLine(in.TopActor, 80), in.TopActorRefunds)
	}
	fmt.Fprintf(&b, `
Nothing was blocked. If you expected these refunds, there is nothing to do. If not, check them now:
%s

Revoke the API key or remove the user that created them, and cancel the refunds that are still pending.
`, m.linkIn("/dashboard/refunds", "live", in.TenantID))
	return m.Enqueue(ctx, tx, Message{To: in.To, Kind: "refund_burst", Subject: "Unusual refund activity for " + tenant, Text: b.String()})
}

// Alert tells someone on the merchant's team about a problem (internal/alerts).
type Alert struct {
	TenantID    string
	To          string
	Tenant      string
	Environment string
	Title       string
	Lines       []string
}

// Alert queues the message.
func (m *Mailer) Alert(ctx context.Context, tx db.Tx, in Alert) error {
	tenant := cleanLine(in.Tenant, 100)
	text := fmt.Sprintf("Hello,\n\n%s\n\nAccount: %s (%s)\nAll alerts, and who receives them:\n%s\n", strings.Join(in.Lines, "\n\n"), tenant,
		cleanLine(in.Environment, 10), m.linkIn("/dashboard/alerts", in.Environment, in.TenantID))
	return m.Enqueue(ctx, tx, Message{To: in.To, Kind: "alert", Subject: fmt.Sprintf("PayMesh %s: %s (%s)", cleanLine(in.Environment, 10),
		cleanLine(in.Title, 100), tenant), Text: text})
}

// PaymentLink asks a customer to pay through a payment link (customer_notify.email).
type PaymentLink struct {
	To          string
	Tenant      string
	Amount      string // formatted, e.g. "INR 1,250.00"
	Description string
	URL         string
	ExpiresAt   *time.Time
	Reminder    bool   // an automatic reminder of an unpaid link
	Partial     bool   // the customer may pay in parts; Amount is what is still due
	Total       string // formatted amount of the whole link, when Partial
	Choice      bool   // the customer chooses the amount; Amount is the suggestion
}

// PaymentLink queues the payment request.
func (m *Mailer) PaymentLink(ctx context.Context, tx db.Tx, in PaymentLink) error {
	msg := in.message()
	return m.Enqueue(ctx, tx, msg)
}

// message writes the e-mail of in.
func (in PaymentLink) message() Message {
	tenant := cleanLine(in.Tenant, 100)
	var b strings.Builder
	subject := tenant + " sent you a payment request"
	if in.Reminder {
		subject = "Reminder: " + tenant + " is waiting for your payment"
		b.WriteString("Hello,\n\nthis is a reminder: ")
	} else {
		b.WriteString("Hello,\n\n")
	}
	switch {
	case in.Choice:
		fmt.Fprintf(&b, "%s invites you to pay an amount of your choice (suggested: %s)", tenant, cleanLine(in.Amount, 60))
	case in.Partial && cleanLine(in.Total, 60) != cleanLine(in.Amount, 60):
		fmt.Fprintf(&b, "%s asks you to pay %s, which is what is still due of %s", tenant, cleanLine(in.Amount, 60), cleanLine(in.Total, 60))
	default:
		fmt.Fprintf(&b, "%s asks you to pay %s", tenant, cleanLine(in.Amount, 60))
	}
	if d := cleanLine(in.Description, 300); d != "" {
		fmt.Fprintf(&b, " for: %s", d)
	}
	b.WriteString(".")
	if in.Partial {
		b.WriteString(" You can pay it in parts.")
	}
	fmt.Fprintf(&b, "\n\nPay securely:\n%s\n\n", in.URL)
	if in.ExpiresAt != nil {
		fmt.Fprintf(&b, "The link expires on %s.\n", stamp(*in.ExpiresAt))
	}
	b.WriteString("If you do not recognise this request, do not pay it and contact the sender.\n")
	return Message{To: in.To, Kind: "payment_link", Subject: subject, Text: b.String()}
}

// Subscription asks a customer to approve a subscription, or tells them that it started (StartsAt),
// that a payment failed (Failed) or that it ends (EndsAt).
type Subscription struct {
	To        string
	Tenant    string
	Plan      string
	Amount    int64
	Currency  string
	Frequency string
	Timezone  string
	URL       string     // approval page, or where a failed payment can be paid
	Failed    bool       // a payment failed
	RetryAt   *time.Time // when it is tried again; nil: it is not
	StartsAt  *time.Time // approved: the date of the first payment
	EndsAt    *time.Time // cancelled by the customer: the last day
	Continues *time.Time // the merchant took the customer's cancellation back: the next payment
	NewPrice  *time.Time // Amount is a new price, from this date
	// NewFrequency, with NewPrice: the subscription is paid every Frequency from that date on.
	NewFrequency bool
	Limit        int64  // approval: the most that one payment can take
	ManageURL    string // the customer's subscription page
	// Next is the amount of the next payment when a discount or a credit makes it differ from Amount.
	Next *int64
	// Owed, with EndsAt: what a plan change still owes, taken on the last day.
	Owed int64
}

// everyWord is the period of a frequency, after "every".
func everyWord(frequency string) string {
	return map[string]string{"daily": "day", "weekly": "week", "monthly": "month", "quarterly": "3 months", "half_yearly": "6 months", "yearly": "year"}[frequency]
}

// Subscription queues the message.
func (m *Mailer) Subscription(ctx context.Context, tx db.Tx, in Subscription) error {
	msg, err := in.message()
	if err != nil {
		return err
	}
	return m.Enqueue(ctx, tx, msg)
}

// message writes the e-mail of in.
func (in Subscription) message() (Message, error) {
	tenant, plan := cleanLine(in.Tenant, 100), cleanLine(in.Plan, 100)
	amount, err := sdk.FormatDecimal(in.Amount, in.Currency)
	if err != nil {
		return Message{}, err
	}
	amount = in.Currency + " " + amount
	msg := Message{To: in.To, Kind: "subscription", Subject: tenant + " asks you to approve your subscription"}
	loc, err := time.LoadLocation(in.Timezone)
	if err != nil {
		loc = time.UTC
	}
	date := func(t *time.Time) string { return t.In(loc).Format("2 January 2006") }
	nextPay, nextNote := amount, ""
	if in.Next != nil && *in.Next != in.Amount {
		n, err := sdk.FormatDecimal(*in.Next, in.Currency)
		if err != nil {
			return Message{}, err
		}
		nextPay = in.Currency + " " + n
		nextNote = " With your discount or credit, the next payment is " + nextPay + "."
	}
	manage := ""
	if in.ManageURL != "" {
		manage = "\nSee your payments or change your subscription:\n" + in.ManageURL + "\n"
	}
	switch {
	case in.StartsAt != nil:
		msg.Subject = "Your subscription to " + tenant + " is active"
		msg.Text = fmt.Sprintf("Hello,\n\nyour subscription is active: %s from %s, for %s.\n\nThe first payment, of %s, is due on %s. Your bank may take a day or more to send it.\n%s",
			plan, tenant, amount, nextPay, date(in.StartsAt), manage)
		return msg, nil
	case in.Continues != nil:
		msg.Subject = "Your subscription to " + tenant + " continues"
		msg.Text = fmt.Sprintf("Hello,\n\n%s took back the cancellation of your subscription: %s. The next payment of %s is due on %s.\n\n"+
			"If you did not ask for this, cancel it again or contact %s.\n%s", tenant, plan, nextPay, date(in.Continues), tenant, manage)
		return msg, nil
	case in.NewPrice != nil:
		msg.Subject = "The price of your subscription to " + tenant + " changes"
		if in.NewFrequency {
			msg.Text = fmt.Sprintf("Hello,\n\nyour subscription changes: %s from %s costs %s every %s from %s.%s\n%s", plan, tenant, amount, everyWord(in.Frequency),
				date(in.NewPrice), nextNote, manage)
			return msg, nil
		}
		msg.Text = fmt.Sprintf("Hello,\n\nthe price of your subscription changes: %s from %s costs %s from %s.%s\n%s", plan, tenant, amount, date(in.NewPrice), nextNote, manage)
		return msg, nil
	case in.EndsAt != nil:
		msg.Subject = "Your subscription to " + tenant + " was cancelled"
		owed := ""
		if in.Owed > 0 {
			v, err := sdk.FormatDecimal(in.Owed, in.Currency)
			if err != nil {
				return Message{}, err
			}
			owed = fmt.Sprintf(" On that day %s %s is taken: the price difference of your plan change, which was to be paid with the next payment.", in.Currency, v)
		}
		msg.Text = fmt.Sprintf("Hello,\n\nyour subscription was cancelled: %s from %s. It ends on %s, and no new payment is taken after that.%s\n%s",
			plan, tenant, date(in.EndsAt), owed, manage)
		return msg, nil
	}
	if !in.Failed {
		every := everyWord(in.Frequency)
		limit := ""
		if in.Limit > in.Amount {
			most, err := sdk.FormatDecimal(in.Limit, in.Currency)
			if err != nil {
				return Message{}, err
			}
			limit = "You allow up to " + in.Currency + " " + most + " for each payment, in case the price changes.\n\n"
		}
		msg.Text = fmt.Sprintf("Hello,\n\n%s asks you to approve automatic payments of %s every %s for: %s.\n\n%sApprove securely:\n%s\n\n"+
			"If you do not recognise this request, do not approve it and contact the sender.\n", tenant, amount, every, plan, limit, in.URL)
		return msg, nil
	}
	msg.Subject = "Your payment to " + tenant + " did not go through"
	next := "It will not be tried again automatically. Please contact " + tenant + " to pay."
	if in.RetryAt != nil {
		when := date(in.RetryAt)
		if in.Frequency == "daily" { // retried the same day
			when += " at " + in.RetryAt.In(loc).Format("15:04")
		}
		next = "It will be tried again on " + when + ". Please make sure your account or card has enough money."
	}
	if in.URL != "" {
		if in.RetryAt == nil {
			next = "It will not be tried again automatically."
		}
		next += "\n\nYou can also pay now, with any payment method:\n" + in.URL
	}
	msg.Text = fmt.Sprintf("Hello,\n\nthe automatic payment of %s to %s for %s did not go through.\n\n%s\n%s", amount, tenant, plan, next, manage)
	return msg, nil
}

// Receipt tells a customer that their payment was received.
type Receipt struct {
	To, Tenant           string
	Amount               int64
	Currency             string
	OrderID, Description string
	URL                  string
}

// Receipt queues the message.
func (m *Mailer) Receipt(ctx context.Context, tx db.Tx, in Receipt) error {
	tenant := cleanLine(in.Tenant, 100)
	amount, err := sdk.FormatDecimal(in.Amount, in.Currency)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("Hello,\n\n%s received your payment of %s %s.\n\n", tenant, in.Currency, amount)
	if d := cleanLine(in.Description, 200); d != "" {
		text += "For: " + d + "\n"
	}
	text += "Order: " + cleanLine(in.OrderID, 100) + "\n\nYour receipt:\n" + in.URL + "\n"
	return m.Enqueue(ctx, tx, Message{To: in.To, Kind: "receipt", Subject: "Your payment to " + tenant, Text: text})
}

// Invoice sends a customer their invoice or credit note, or asks for what a draft needs.
type Invoice struct {
	To, Tenant, Title, Number string
	Amount                    int64
	Currency                  string
	Draft                     bool
	URL                       string
}

// Invoice queues the message.
func (m *Mailer) Invoice(ctx context.Context, tx db.Tx, in Invoice) error {
	tenant := cleanLine(in.Tenant, 100)
	amount, err := sdk.FormatDecimal(in.Amount, in.Currency)
	if err != nil {
		return err
	}
	msg := Message{To: in.To, Kind: "invoice", Subject: fmt.Sprintf("%s %s from %s", cleanLine(in.Title, 40), cleanLine(in.Number, 20), tenant),
		Text: fmt.Sprintf("Hello,\n\nhere is your %s %s from %s for %s %s:\n%s\n", strings.ToLower(cleanLine(in.Title, 40)), cleanLine(in.Number, 20),
			tenant, in.Currency, amount, in.URL)}
	if in.Draft {
		msg.Subject = "Your invoice from " + tenant
		msg.Text = fmt.Sprintf("Hello,\n\n%s needs a few details for the invoice of your payment of %s %s, such as your state. Add them here:\n%s\n",
			tenant, in.Currency, amount, in.URL)
	}
	return m.Enqueue(ctx, tx, msg)
}
