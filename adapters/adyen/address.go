package adyen

import (
	"regexp"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// address is Adyen's billingAddress and deliveryAddress.
type address struct {
	Street            string `json:"street"`
	HouseNumberOrName string `json:"houseNumberOrName"`
	City              string `json:"city"`
	PostalCode        string `json:"postalCode"`
	StateOrProvince   string `json:"stateOrProvince,omitempty"`
	Country           string `json:"country"`
}

var (
	houseFirstRe = regexp.MustCompile(`^(\d+[A-Za-z]?),?\s+(\D.*)$`)  // 10 Downing Street
	houseLastRe  = regexp.MustCompile(`^(\D.*?),?\s+(\d+[A-Za-z]?)$`) // Hauptstrasse 12
	stateRe      = regexp.MustCompile(`^[A-Z]{2}$`)
	usZipRe      = regexp.MustCompile(`^(\d{5})(-?\d{4})?$`)
)

// toAddress converts an address, or returns nil when it is not complete: Adyen requires street,
// house number, city, postal code and country, and a two-letter state in the US and Canada, and
// refuses the payment otherwise
// (https://docs.adyen.com/risk-management/avs-checks, 2026-12-08). An optional address must
// never lose a sale.
func toAddress(in *sdk.Address) *address {
	if in == nil {
		return nil
	}
	out := address{City: strings.TrimSpace(in.City), PostalCode: strings.TrimSpace(in.PostalCode), Country: countryCode(in.Country)}
	line := strings.TrimSpace(in.Line1)
	if m := houseFirstRe.FindStringSubmatch(line); m != nil {
		out.HouseNumberOrName, out.Street = m[1], m[2]
	} else if m := houseLastRe.FindStringSubmatch(line); m != nil {
		out.Street, out.HouseNumberOrName = m[1], m[2]
	}
	if out.Street == "" || out.City == "" || out.PostalCode == "" || out.Country == "" || len(out.PostalCode) > 10 {
		return nil
	}
	if l2 := strings.TrimSpace(in.Line2); l2 != "" {
		out.Street += " " + l2 // "pass address lines, like apartment or unit number, as part of street"
	}
	if len(out.Street) > 3000 || len(out.City) > 3000 {
		return nil
	}
	if out.Country == "US" || out.Country == "CA" {
		out.StateOrProvince = strings.ToUpper(strings.TrimSpace(in.State))
		if !stateRe.MatchString(out.StateOrProvince) {
			return nil
		}
	}
	if out.Country == "US" {
		m := usZipRe.FindStringSubmatch(out.PostalCode)
		if m == nil {
			return nil
		}
		out.PostalCode = m[1] // at most five digits
	}
	return &out
}

// installmentOption is one entry of the session's installmentOptions.
type installmentOption struct {
	Values           []int `json:"values"`
	PreselectedValue int   `json:"preselectedValue"`
}

// installments offers the requested number of card installments next to paying at once, so a
// card that cannot do installments still pays. Adyen documents "1" only for Brazil. In Mexico
// and Japan only the installment plan could be offered, and other cards would be refused
// (https://docs.adyen.com/payment-methods/cards/credit-card-installments, 2026-12-08).
func installments(req sdk.CreatePaymentRequest) map[string]installmentOption {
	if req.Amount.Currency != "BRL" || req.Method.Card == nil || req.Method.Card.Installments == nil {
		return nil
	}
	n := *req.Method.Card.Installments
	if n < 2 || n > 99 {
		return nil
	}
	return map[string]installmentOption{"card": {Values: []int{1, n}, PreselectedValue: n}}
}
