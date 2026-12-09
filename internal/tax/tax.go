// Package tax computes the tax inside amounts that include it, and knows Indian GST numbers and
// states.
package tax

import (
	"math/big"
	"strconv"
	"strings"
)

// Address is a postal address.
type Address struct {
	Line1      string `json:"line1,omitempty"`
	Line2      string `json:"line2,omitempty"`
	City       string `json:"city,omitempty"`
	State      string `json:"state,omitempty"`
	PostalCode string `json:"postal_code,omitempty"`
	Country    string `json:"country,omitempty"`
}

// Problem returns what is wrong with the address, or "".
func (a *Address) Problem() string {
	if a == nil {
		return ""
	}
	for _, s := range []string{a.Line1, a.Line2, a.City, a.State} {
		if len(s) > 200 {
			return "address lines must be at most 200 characters"
		}
	}
	if len(a.PostalCode) > 16 {
		return "postal_code must be at most 16 characters"
	}
	if c := a.Country; c != "" && (len(c) != 2 || strings.ToUpper(c) != c) {
		return "country must be an ISO 3166 code such as IN"
	}
	return ""
}

// MaxRate is 100%, in basis points.
const MaxRate = 10000

// Abroad is the GST place of supply outside India.
const Abroad = "96"

// Part is one tax on a document.
type Part struct {
	Name   string `json:"name"`
	Rate   string `json:"rate"` // percent, e.g. "9" or "2.5"
	Amount int64  `json:"amount"`
}

// Included is the tax inside amount at rate basis points. halves splits it into two equal parts, as
// CGST and SGST must be.
func Included(amount int64, rate int, halves bool) int64 {
	n := int64(1)
	if halves {
		n = 2
	}
	// amount * rate / (n * (10000 + rate)), rounded half up.
	num := new(big.Int).Mul(big.NewInt(amount), big.NewInt(int64(rate)))
	den := big.NewInt(n * int64(MaxRate+rate))
	num.Mul(num, big.NewInt(2)).Add(num, den)
	return n * num.Div(num, den.Mul(den, big.NewInt(2))).Int64()
}

// Percent writes a rate of basis points, divided by parts, as a percentage.
func Percent(rate, parts int) string {
	s := strconv.FormatFloat(float64(rate)/float64(100*parts), 'f', 3, 64)
	return strings.TrimSuffix(strings.TrimRight(s, "0"), ".")
}

// states are the GST state codes.
var states = map[string]string{"01": "Jammu and Kashmir", "02": "Himachal Pradesh", "03": "Punjab", "04": "Chandigarh", "05": "Uttarakhand",
	"06": "Haryana", "07": "Delhi", "08": "Rajasthan", "09": "Uttar Pradesh", "10": "Bihar", "11": "Sikkim", "12": "Arunachal Pradesh",
	"13": "Nagaland", "14": "Manipur", "15": "Mizoram", "16": "Tripura", "17": "Meghalaya", "18": "Assam", "19": "West Bengal",
	"20": "Jharkhand", "21": "Odisha", "22": "Chhattisgarh", "23": "Madhya Pradesh", "24": "Gujarat",
	"26": "Dadra and Nagar Haveli and Daman and Diu", "27": "Maharashtra", "29": "Karnataka", "30": "Goa", "31": "Lakshadweep", "32": "Kerala",
	"33": "Tamil Nadu", "34": "Puducherry", "35": "Andaman and Nicobar Islands", "36": "Telangana", "37": "Andhra Pradesh", "38": "Ladakh",
	"97": "Other Territory", Abroad: "Other Countries"}

// iso are the ISO 3166-2 codes and common abbreviations.
var iso = map[string]string{"JK": "01", "HP": "02", "PB": "03", "CH": "04", "UK": "05", "UT": "05", "HR": "06", "DL": "07", "RJ": "08", "UP": "09",
	"BR": "10", "SK": "11", "AR": "12", "NL": "13", "MN": "14", "MZ": "15", "TR": "16", "ML": "17", "AS": "18", "WB": "19", "JH": "20", "OD": "21",
	"OR": "21", "CG": "22", "CT": "22", "MP": "23", "GJ": "24", "DH": "26", "DN": "26", "DD": "26", "MH": "27", "KA": "29", "GA": "30", "LD": "31", "KL": "32",
	"TN": "33", "PY": "34", "AN": "35", "TS": "36", "TG": "36", "AP": "37", "LA": "38",
	"NEW DELHI": "07", "ORISSA": "21", "PONDICHERRY": "34", "UTTARANCHAL": "05"}

// unionTerritories without a legislature levy UTGST instead of SGST.
var unionTerritories = map[string]bool{"04": true, "26": true, "31": true, "35": true, "38": true, "97": true}

// StateName is the name of a GST state code, or "".
func StateName(code string) string { return states[code] }

// StateTax is the name of the state's half of the tax.
func StateTax(code string) string {
	if unionTerritories[code] {
		return "UTGST"
	}
	return "SGST"
}

// States lists the Indian states by code.
func States() [][2]string {
	var out [][2]string
	for i := 1; i < 96; i++ {
		code := strconv.Itoa(100 + i)[1:]
		if n := states[code]; n != "" {
			out = append(out, [2]string{code, n})
		}
	}
	return out
}

// State finds the GST code of a state given as code, ISO code or name; "" when it is unknown.
func State(s string) string {
	s = strings.ToUpper(strings.Join(strings.Fields(strings.ReplaceAll(s, "&", " and ")), " "))
	s = strings.TrimPrefix(s, "IN-")
	if states[s] != "" && s != Abroad {
		return s
	}
	if c := iso[s]; c != "" {
		return c
	}
	for code, name := range states {
		if strings.ToUpper(name) == s && code != Abroad {
			return code
		}
	}
	return ""
}

const gstinChars = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"

// ValidGSTIN checks the form, state and check digit of a GST number.
func ValidGSTIN(s string) bool {
	if len(s) != 15 || states[s[:2]] == "" || s[:2] == Abroad {
		return false
	}
	sum := 0
	for i := range 15 {
		n := strings.IndexByte(gstinChars, s[i])
		if n < 0 {
			return false
		}
		if i == 14 {
			return n == (36-sum%36)%36
		}
		n *= 1 + i%2
		sum += n/36 + n%36
	}
	return false
}
