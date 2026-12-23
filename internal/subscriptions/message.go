package subscriptions

import (
	"context"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/messages"
	"github.com/paymesh/paymesh/internal/notify"
)

// message sends the notice of in by SMS or WhatsApp to the customer's phone number, when the
// merchant's message endpoint asks for its kind. The texts are short and in plain characters, so an
// SMS stays in the 7-bit alphabet.
func (s *Service) message(ctx context.Context, tx db.Tx, x *sub, in notify.Subscription) error {
	if !s.Engine.Messages.Enabled() {
		return nil
	}
	cu, err := s.Engine.Customers.Get(ctx, tx, x.scope(), x.CustomerID)
	if err != nil || cu.Phone == "" {
		return err
	}
	t, err := s.Engine.Tenants.Get(ctx, x.TenantID)
	if err != nil {
		return err
	}
	money := func(v int64) string {
		d, err := sdk.FormatDecimal(v, x.Currency)
		if err != nil {
			return ""
		}
		return x.Currency + " " + d
	}
	loc, err := time.LoadLocation(x.Timezone)
	if err != nil {
		loc = time.UTC
	}
	date := func(at *time.Time) string {
		if at == nil {
			return ""
		}
		return at.In(loc).Format("2 Jan 2006")
	}
	amount := money(in.Amount)
	if in.Next != nil {
		amount = money(*in.Next)
	}
	vars := map[string]string{"merchant": t.Name, "plan": x.PlanName, "amount": amount}
	var kind, text, url string
	switch {
	case in.StartsAt != nil:
		kind, url = messages.KindSubscriptionStarted, in.ManageURL
		text = "Your subscription to " + x.PlanName + " from " + t.Name + " is active. First payment of " + amount + " on " + date(in.StartsAt) + "."
		vars["date"] = date(in.StartsAt)
	case in.EndsAt != nil:
		kind, url = messages.KindSubscriptionEnds, in.ManageURL
		text = "Your subscription to " + x.PlanName + " from " + t.Name + " was cancelled. It ends on " + date(in.EndsAt) + "."
		vars["date"] = date(in.EndsAt)
	case in.Continues != nil:
		kind, url = messages.KindSubscriptionContinues, in.ManageURL
		text = t.Name + " took back the cancellation of " + x.PlanName + ". Next payment of " + amount + " on " + date(in.Continues) + "."
		vars["date"] = date(in.Continues)
	case in.NewPrice != nil:
		kind, url = messages.KindSubscriptionPrice, in.ManageURL
		price := money(in.Amount)
		text = x.PlanName + " from " + t.Name + " costs " + price + " from " + date(in.NewPrice) + "."
		vars["date"], vars["price"] = date(in.NewPrice), price
	case in.Failed:
		kind, url = messages.KindSubscriptionFailed, in.URL
		text = "Your payment of " + amount + " to " + t.Name + " for " + x.PlanName + " did not go through."
		if in.RetryAt != nil {
			when := date(in.RetryAt)
			if x.Frequency == "daily" { // retried the same day
				when += " " + in.RetryAt.In(loc).Format("15:04")
			}
			text += " It will be tried again on " + when + "."
			vars["date"] = when
		}
		if url != "" {
			text += " Pay now:"
		}
	case in.URL != "":
		kind, url = messages.KindSubscriptionApproval, in.URL
		text = t.Name + " asks you to approve automatic payments of " + amount + " for " + x.PlanName + ". Approve securely:"
	default:
		return nil
	}
	if url != "" {
		text += " " + url
		vars["url"] = url
	}
	_, err = s.Engine.Messages.Send(ctx, tx, x.scope(), messages.Message{Kind: kind, To: cu.Phone, ObjectType: "subscription",
		ObjectID: x.ID, Text: text, Variables: vars})
	return err
}
