package stripe

import (
	"fmt"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Stripe amounts are integers in the currency's "minor unit" as Stripe defines it, which
// follows ISO 4217 except for documented special cases (https://docs.stripe.com/currencies):
//
//   - ISK and UGX: ISO exponent 0, but Stripe requires a two-decimal representation whose
//     decimals are always 00 (5 ISK → 500).
//   - MGA: ISO exponent 2, but Stripe lists it as zero-decimal, so PayMesh minor units must be
//     whole ariary (divisible by 100).
//   - HUF and TWD: charged with two decimals (ISO); the zero-decimal rule applies to payouts
//     only, which this adapter does not create.
//   - BHD, JOD, KWD, OMR, TND: the page does not list them and documents no three-decimal
//     format (read 2026-12-08), so new payments are not offered. The conversion (ISO exponent 3,
//     last digit 0) stays for refunds of older payments.
//
// PayMesh amounts are always ISO minor units (REQ-MNY-001); these functions convert exactly,
// with integer arithmetic only, and refuse amounts Stripe cannot represent.
var stripeExponentOverride = map[string]int{"ISK": 2, "UGX": 2, "MGA": 0}

var threeDecimalLastDigitZero = map[string]bool{"BHD": true, "JOD": true, "KWD": true, "OMR": true, "TND": true}

func stripeExponent(cur string) (int, error) {
	iso, err := sdk.CurrencyExponent(cur)
	if err != nil {
		return 0, err
	}
	if e, ok := stripeExponentOverride[cur]; ok {
		return e, nil
	}
	return iso, nil
}

func pow10(n int) int64 {
	p := int64(1)
	for range n {
		p *= 10
	}
	return p
}

// toStripeAmount converts PayMesh minor units to Stripe's integer amount.
func toStripeAmount(m sdk.Money) (int64, error) {
	if err := sdk.ValidateAmount(m.Amount); err != nil {
		return 0, err
	}
	iso, err := sdk.CurrencyExponent(m.Currency)
	if err != nil {
		return 0, err
	}
	se, _ := stripeExponent(m.Currency)
	if threeDecimalLastDigitZero[m.Currency] && m.Amount%10 != 0 {
		return 0, fmt.Errorf("stripe requires the last digit of %s amounts to be 0", m.Currency)
	}
	switch {
	case se == iso:
		return m.Amount, nil
	case se > iso:
		f := pow10(se - iso)
		if m.Amount > sdk.MaxAmount/f {
			return 0, fmt.Errorf("amount out of range for %s", m.Currency)
		}
		return m.Amount * f, nil
	default:
		f := pow10(iso - se)
		if m.Amount%f != 0 {
			return 0, fmt.Errorf("stripe cannot represent fractional %s amounts", m.Currency)
		}
		return m.Amount / f, nil
	}
}

// fromStripeAmount converts a Stripe integer amount (and lowercase or uppercase currency) to
// PayMesh minor units. Inexact conversions are errors, never rounded.
func fromStripeAmount(amount int64, cur string) (sdk.Money, error) {
	cur = strings.ToUpper(cur)
	iso, err := sdk.CurrencyExponent(cur)
	if err != nil {
		return sdk.Money{}, err
	}
	se, _ := stripeExponent(cur)
	switch {
	case se == iso:
		return sdk.Money{Amount: amount, Currency: cur}, nil
	case se > iso:
		f := pow10(se - iso)
		if amount%f != 0 {
			return sdk.Money{}, fmt.Errorf("stripe %s amount %d has non-zero sub-unit digits", cur, amount)
		}
		return sdk.Money{Amount: amount / f, Currency: cur}, nil
	default:
		f := pow10(iso - se)
		return sdk.Money{Amount: amount * f, Currency: cur}, nil
	}
}

// minorOrZero converts and returns 0 on failure (used for informational fields only).
func minorOrZero(amount int64, cur string) int64 {
	m, err := fromStripeAmount(amount, cur)
	if err != nil {
		return 0
	}
	return m.Amount
}

// currencies is the declared presentment list: currencies https://docs.stripe.com/currencies
// lists (read 2026-12-08) that are also in the PayMesh ISO table. Availability depends on the
// Stripe account's country.
var currencies = []string{
	"USD", "AED", "AFN", "ALL", "AMD", "ANG", "AOA", "ARS", "AUD", "AWG", "AZN", "BAM", "BBD",
	"BDT", "BIF", "BMD", "BND", "BOB", "BRL", "BSD", "BWP", "BYN", "BZD", "CAD",
	"CDF", "CHF", "CLP", "CNY", "COP", "CRC", "CVE", "CZK", "DJF", "DKK", "DOP", "DZD", "EGP",
	"ETB", "EUR", "FJD", "FKP", "GBP", "GEL", "GIP", "GMD", "GNF", "GTQ", "GYD", "HKD", "HNL",
	"HTG", "HUF", "IDR", "ILS", "INR", "ISK", "JMD", "JPY", "KES", "KGS", "KHR", "KMF",
	"KRW", "KYD", "KZT", "LAK", "LBP", "LKR", "LRD", "LSL", "MAD", "MDL", "MGA", "MKD",
	"MMK", "MNT", "MOP", "MUR", "MVR", "MWK", "MXN", "MYR", "MZN", "NAD", "NGN", "NIO", "NOK",
	"NPR", "NZD", "PAB", "PEN", "PGK", "PHP", "PKR", "PLN", "PYG", "QAR", "RON", "RSD",
	"RWF", "SAR", "SBD", "SCR", "SEK", "SGD", "SHP", "SLE", "SOS", "SRD", "SZL", "THB",
	"TJS", "TOP", "TRY", "TTD", "TWD", "TZS", "UAH", "UGX", "UYU", "UZS", "VND", "VUV",
	"WST", "XAF", "XCD", "XOF", "XPF", "YER", "ZAR", "ZMW",
}
