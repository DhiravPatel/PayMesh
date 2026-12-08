package adyen

import (
	"fmt"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Adyen amounts are integers in minor units using Adyen's own decimal table, which differs
// from ISO 4217 for four currencies (https://docs.adyen.com/development-resources/currency-codes)
// (read 2026-12-08): CLP 2 (ISO 0), CVE 0 (ISO 2), IDR 0 (ISO 2), ISK 2 (ISO 0). Conversion
// is exact; amounts Adyen cannot represent (e.g. fractional IDR) are refused, never rounded.
var adyenExponentOverride = map[string]int{"CLP": 2, "CVE": 0, "IDR": 0, "ISK": 2}

func adyenExponent(cur string) (int, error) {
	iso, err := sdk.CurrencyExponent(cur)
	if err != nil {
		return 0, err
	}
	if e, ok := adyenExponentOverride[cur]; ok {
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

type amount struct {
	Currency string `json:"currency"`
	Value    int64  `json:"value"`
}

// toAdyenAmount converts PayMesh ISO minor units to an Adyen amount.
func toAdyenAmount(m sdk.Money) (amount, error) {
	if err := sdk.ValidateAmount(m.Amount); err != nil {
		return amount{}, err
	}
	iso, err := sdk.CurrencyExponent(m.Currency)
	if err != nil {
		return amount{}, err
	}
	ae, _ := adyenExponent(m.Currency)
	switch {
	case ae == iso:
		return amount{m.Currency, m.Amount}, nil
	case ae > iso:
		f := pow10(ae - iso)
		if m.Amount > sdk.MaxAmount/f {
			return amount{}, fmt.Errorf("amount out of range for %s", m.Currency)
		}
		return amount{m.Currency, m.Amount * f}, nil
	default:
		f := pow10(iso - ae)
		if m.Amount%f != 0 {
			return amount{}, fmt.Errorf("adyen cannot represent fractional %s amounts", m.Currency)
		}
		return amount{m.Currency, m.Amount / f}, nil
	}
}

// fromAdyenAmount converts an Adyen minor-unit value to PayMesh ISO minor units.
func fromAdyenAmount(value int64, cur string) (sdk.Money, error) {
	cur = strings.ToUpper(cur)
	iso, err := sdk.CurrencyExponent(cur)
	if err != nil {
		return sdk.Money{}, err
	}
	ae, _ := adyenExponent(cur)
	switch {
	case ae == iso:
		return sdk.Money{Amount: value, Currency: cur}, nil
	case ae > iso:
		f := pow10(ae - iso)
		if value%f != 0 {
			return sdk.Money{}, fmt.Errorf("adyen %s value %d has non-zero sub-unit digits", cur, value)
		}
		return sdk.Money{Amount: value / f, Currency: cur}, nil
	default:
		f := pow10(iso - ae)
		if value > sdk.MaxAmount/f || value < -sdk.MaxAmount/f {
			return sdk.Money{}, fmt.Errorf("adyen %s value out of range", cur)
		}
		return sdk.Money{Amount: value * f, Currency: cur}, nil
	}
}

// currencies is the declared list: currencies on Adyen's page that are also in the PayMesh ISO
// table. Availability depends on the merchant account and the payment method.
var currencies = []string{
	"AED", "ALL", "AMD", "AOA", "ARS", "AUD", "AWG", "AZN", "BAM", "BBD", "BDT",
	"BHD", "BMD", "BND", "BOB", "BRL", "BSD", "BWP", "BYN", "BZD", "CAD", "CHF", "CLP", "CNY",
	"COP", "CRC", "CVE", "CZK", "DJF", "DKK", "DOP", "DZD", "EGP", "ETB", "EUR", "FJD", "FKP",
	"GBP", "GEL", "GHS", "GIP", "GMD", "GNF", "GTQ", "GYD", "HKD", "HNL", "HTG", "HUF", "IDR",
	"ILS", "INR", "IQD", "ISK", "JMD", "JOD", "JPY", "KES", "KGS", "KHR", "KMF", "KRW", "KWD",
	"KYD", "KZT", "LAK", "LKR", "LYD", "MAD", "MDL", "MKD", "MMK", "MNT", "MOP", "MRU",
	"MUR", "MVR", "MWK", "MXN", "MYR", "MZN", "NAD", "NGN", "NIO", "NOK", "NPR", "NZD", "OMR",
	"PAB", "PEN", "PGK", "PHP", "PKR", "PLN", "PYG", "QAR", "RON", "RSD", "RWF", "SAR", "SBD",
	"SCR", "SEK", "SGD", "SHP", "SLE", "SOS", "SRD", "STN", "SZL", "THB", "TND", "TOP", "TRY",
	"TTD", "TWD", "TZS", "UAH", "UGX", "USD", "UYU", "UZS", "VND", "VUV", "WST", "XAF", "XCD",
	"XOF", "XPF", "YER", "ZAR", "ZMW",
}
