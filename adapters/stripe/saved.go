package stripe

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Saved cards (contract 2.2). A card is saved by setup_future_usage on the PaymentIntent
// (https://docs.stripe.com/payments/advanced/save-during-payment), which attaches the
// PaymentMethod to a Stripe Customer:
//
//   - hosted: Checkout creates the Customer itself (customer_creation=always), and only when
//     the customer pays, so an abandoned page leaves nothing behind;
//   - sdk: the Customer must exist before the PaymentIntent. It carries only the PayMesh
//     customer id, so an abandoned payment leaves no personal data behind.

// metaCustomer is the Customer metadata key that holds the PayMesh customer id.
const metaCustomer = "paymesh_customer"

func savesMethod(req sdk.CreatePaymentRequest) bool {
	return req.Method.Type == sdk.MethodCard && req.SavedMethodToken == "" &&
		(req.SetupFutureUsage == "on_session" || req.SetupFutureUsage == "off_session")
}

// createCustomer creates the Customer an sdk-flow PaymentIntent saves its card to.
//
// Every failure is reported as not processed, a lost response included: this send has not asked
// Stripe for a payment yet, and a PaymentIntent left by an earlier send of the same operation is
// unconfirmed and its client_secret never left the server, so nobody can pay it.
func (a *Adapter) createCustomer(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest, step string) (string, error) {
	form := url.Values{}
	if req.Customer != nil && req.Customer.ID != "" {
		form.Set("metadata["+metaCustomer+"]", truncate(req.Customer.ID, metaValueMaxLen))
	}
	idem, err := idempotencyKey(req.OperationID + step)
	if err != nil {
		return "", err
	}
	_, body, err := a.call(ctx, conn, http.MethodPost, "/v1/customers", form, idem)
	var cu struct {
		ID string `json:"id"`
	}
	if err == nil && (json.Unmarshal(body, &cu) != nil || cu.ID == "") {
		err = sdk.ProtocolError(http.StatusOK, errors.New("stripe: unparseable customer"))
	}
	if err != nil {
		ae := sdk.AsAdapterError(err)
		ae.NotProcessed = true
		return "", ae
	}
	return cu.ID, nil
}

// customerGone reports that Stripe refused the request because the stored Customer does not
// exist any more (deleted in the Dashboard). Nothing was created.
func customerGone(body []byte) bool {
	var e apiError
	return json.Unmarshal(body, &e) == nil && e.Error.Code == "resource_missing" && e.Error.Param == "customer"
}

// savedToken returns the card this PaymentIntent saved, or nil. It needs the expanded
// latest_charge: webhooks carry only its id, and the core then asks with GetPayment. Only cards
// are returned, because token charges allow nothing else.
func savedToken(pi paymentIntent) *sdk.SavedToken {
	pm, customer := rawID(pi.PaymentMethod), rawID(pi.Customer)
	if pi.SetupFutureUsage == "" || pm == "" || customer == "" {
		return nil
	}
	c := chargeCard(pi.LatestCharge)
	if c == nil {
		return nil
	}
	return &sdk.SavedToken{Token: pm, Kind: "provider_token", ProviderCustomerID: customer,
		Display: sdk.TokenDisplay{Brand: c.Brand, Last4: c.Last4, ExpMonth: c.ExpMonth, ExpYear: c.ExpYear,
			IssuerCountry: c.Country, Type: c.Funding}}
}

// RemoveMethod implements sdk.MethodRemover: it detaches the PaymentMethod, which is permanent,
// and with EraseCustomer deletes the Customer. What is already gone counts as removed.
func (a *Adapter) RemoveMethod(ctx context.Context, conn sdk.Connection, ref sdk.SavedMethodRef) error {
	if ref.Token != "" {
		if err := a.detach(ctx, conn, "/v1/payment_methods/"+pathID(ref.Token)); err != nil {
			return err
		}
	}
	if !ref.EraseCustomer || ref.ProviderCustomerID == "" {
		return nil
	}
	status, _, err := a.call(ctx, conn, http.MethodDelete, "/v1/customers/"+pathID(ref.ProviderCustomerID), nil, "")
	if status == http.StatusNotFound {
		return nil
	}
	return err
}

func (a *Adapter) detach(ctx context.Context, conn sdk.Connection, path string) error {
	status, _, err := a.call(ctx, conn, http.MethodPost, path+"/detach", nil, "")
	switch {
	case err == nil || status == http.StatusNotFound:
		return nil
	case status != http.StatusBadRequest:
		return err
	}
	// Stripe documents no error code for "already detached", so look instead of guessing.
	getStatus, body, getErr := a.call(ctx, conn, http.MethodGet, path, nil, "")
	if getStatus == http.StatusNotFound {
		return nil
	}
	var pm struct {
		ID       string          `json:"id"`
		Customer json.RawMessage `json:"customer"`
	}
	if getErr == nil && json.Unmarshal(body, &pm) == nil && pm.ID != "" && rawID(pm.Customer) == "" {
		return nil
	}
	return err
}

// setShipping sends the shipping address (Radar uses it). Stripe refuses shipping without a
// name and line1, so an incomplete one is left out rather than losing the sale.
func setShipping(form url.Values, prefix string, req sdk.CreatePaymentRequest) {
	ad := req.ShippingAddress
	if ad == nil || req.Customer == nil {
		return
	}
	name, line1 := strings.TrimSpace(req.Customer.Name), strings.TrimSpace(ad.Line1)
	if name == "" || line1 == "" {
		return
	}
	for k, v := range map[string]string{"[name]": name, "[address][line1]": line1, "[address][line2]": ad.Line2,
		"[address][city]": ad.City, "[address][state]": ad.State, "[address][postal_code]": ad.PostalCode, "[address][country]": countryCode(ad.Country)} {
		if v = strings.TrimSpace(v); v != "" {
			form.Set(prefix+k, truncate(v, 5000))
		}
	}
}

// statementText returns the merchant's statement text when Stripe accepts it, else "": at most
// 22 ASCII characters with a letter and none of < > \ ' " *
// (https://docs.stripe.com/get-started/account/statement-descriptors). A longer card suffix is
// refused, not truncated, so it is dropped rather than losing the sale.
func statementText(s string, minLen int) string {
	s = strings.TrimSpace(s)
	if len(s) < minLen || len(s) > 22 || strings.ContainsAny(s, `<>\'"*`) {
		return ""
	}
	letter := false
	for _, r := range s {
		if r < ' ' || r > '~' {
			return ""
		}
		letter = letter || (r|0x20 >= 'a' && r|0x20 <= 'z')
	}
	if !letter {
		return ""
	}
	return s
}
