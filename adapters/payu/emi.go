package payu

import (
	"slices"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

const emiCategory = "emi"

// emiPlan is one EMI plan of PayU: its bank code and the order amounts it is offered for, in
// rupees (max 0 = no limit).
type emiPlan struct {
	months   int
	code     string
	min, max int64
}

// The plans are PayU's own tables [Verified 2026-12-08, docs/emi-codes]. The keys are PayMesh
// bank codes (IFSC bank prefix, or the lender's name where there is none).
var cardEMIPlans = map[string][]emiPlan{
	"AMEX": {
		{3, "EMIAMEX3", 5000, 0},
		{6, "EMIAMEX6", 5000, 0},
		{9, "EMIAMEX9", 5000, 0},
		{12, "EMAMEX12", 5000, 0},
	},
	"AUBL": {
		{3, "AUSF03", 2000, 100000000},
		{6, "AUSF06", 2000, 100000000},
		{9, "AUSF09", 2000, 100000000},
		{12, "AUSF12", 2000, 100000000},
		{18, "AUSF18", 2000, 100000000},
		{24, "AUSF24", 2000, 100000000},
	},
	"BAJAJ": {
		{3, "BAJFIN03", 5020, 30000},
		{4, "BAJFIN04", 3500, 30000},
		{6, "BAJFIN06", 4980, 60000},
		{8, "BAJFIN08", 11999, 60000},
		{9, "BAJFIN09", 7470, 90000},
		{12, "BAJFIN12", 9960, 120000},
		{15, "BAJFIN15", 22500, 150000},
		{18, "BAJFIN18", 14940, 180000},
	},
	"BARB": {
		{2, "BOBCC02", 2500, 0},
		{3, "BOBCC03", 2500, 0},
		{4, "BOBCC04", 2500, 0},
		{5, "BOBCC05", 2500, 0},
		{6, "BOBCC06", 2500, 0},
		{7, "BOBCC07", 2500, 0},
		{8, "BOBCC08", 2500, 0},
		{9, "BOBCC09", 2500, 0},
		{12, "BOBCC12", 2500, 0},
		{18, "BOBCC18", 2500, 0},
		{24, "BOBCC24", 2500, 0},
		{36, "BOBCC36", 2500, 0},
	},
	"CNRB": {
		{3, "CANARA03", 5000, 2500000},
		{6, "CANARA06", 5000, 2500000},
		{9, "CANARA09", 5000, 2500000},
		{12, "CANARA12", 5000, 2500000},
		{18, "CANARA18", 5000, 2500000},
		{24, "CANARA24", 5000, 2500000},
	},
	"DBSS": {
		{3, "DBS03", 2500, 2500000},
		{6, "DBS06", 2500, 2500000},
		{9, "DBS09", 2500, 2500000},
		{12, "DBS12", 2500, 2500000},
		{18, "DBS18", 2500, 2500000},
		{24, "DBS24", 2500, 2500000},
	},
	"ESFB": {
		{3, "EQUIT03", 2000, 1000000},
		{6, "EQUIT06", 2000, 1000000},
		{9, "EQUIT09", 2000, 1000000},
		{12, "EQUIT12", 2000, 1000000},
		{18, "EQUIT18", 2000, 1000000},
		{24, "EQUIT24", 2000, 1000000},
		{36, "EQUIT36", 2000, 1000000},
	},
	"FDRL": {
		{3, "FDRL03", 1500, 2000000},
		{6, "FDRL06", 1500, 2000000},
		{9, "FDRL09", 1500, 2000000},
		{12, "FDRL12", 1500, 2000000},
		{18, "FDRL18", 1500, 2000000},
		{24, "FDRL24", 1500, 2000000},
	},
	"HDFC": {
		{3, "EMI", 1000, 0},
		{3, "HDFCD03", 3000, 500000},
		{6, "EMI6", 1000, 0},
		{6, "HDFCD06", 5000, 500000},
		{9, "EMI9", 1000, 0},
		{9, "HDFCD09", 5000, 500000},
		{12, "EMI12", 1000, 0},
		{12, "HDFCD12", 5000, 500000},
		{18, "EMI18", 3000, 0},
		{18, "HDFCD18", 5000, 500000},
		{24, "EMI24", 3000, 0},
		{24, "HDFCD24", 5000, 500000},
		{30, "EMI30", 0, 0},
		{36, "EMI36", 30000, 0},
		{36, "HDFCD36", 30000, 500000},
		{48, "EMI48", 40000, 0},
		{48, "HDFCD48", 40000, 500000},
	},
	"HSBC": {
		{3, "EMIHS03", 2000, 0},
		{6, "EMIHS06", 2000, 0},
		{9, "EMIHS09", 2000, 0},
		{12, "EMIHS12", 2000, 0},
		{18, "EMIHS18", 2000, 0},
		{24, "EMIHS24", 2000, 0},
	},
	"IBKL": {
		{3, "IDBI03", 3000, 0},
		{6, "IDBI06", 3000, 0},
		{9, "IDBI09", 3000, 0},
		{12, "IDBI12", 3000, 0},
		{18, "IDBI18", 3000, 0},
		{24, "IDBI24", 3000, 0},
		{30, "IDBI30", 3000, 0},
		{36, "IDBI36", 3000, 0},
	},
	"ICIC": {
		{3, "EMIIC3", 1500, 0},
		{3, "ICICID03", 5000, 500000},
		{6, "EMIIC6", 1500, 0},
		{6, "ICICID06", 5000, 500000},
		{9, "EMIIC9", 1500, 0},
		{9, "ICICID09", 5000, 500000},
		{12, "EMIIC12", 1500, 0},
		{12, "ICICID12", 5000, 500000},
		{18, "EMIIC18", 1500, 0},
		{24, "EMIIC24", 1500, 0},
	},
	"IDFB": {
		{3, "IDFC03", 2500, 100000000},
		{6, "IDFC06", 2500, 100000000},
		{9, "IDFC09", 2500, 100000000},
		{12, "IDFC12", 2500, 100000000},
		{15, "IDFC15", 2500, 100000000},
		{18, "IDFC18", 2500, 100000000},
		{24, "IDFC24", 2500, 100000000},
		{36, "IDFC36", 2500, 100000000},
	},
	"INDB": {
		{3, "EMIIND3", 2000, 0},
		{6, "EMIIND6", 2000, 0},
		{9, "EMIIND9", 2000, 0},
		{12, "EMIIND12", 2000, 0},
		{18, "EMIIND18", 2000, 0},
		{24, "EMIIND24", 2000, 0},
		{36, "EMIIND36", 2000, 0},
	},
	"KKBK": {
		{3, "EMIK3", 1000, 0},
		{6, "EMIK6", 2500, 0},
		{9, "EMIK9", 2500, 0},
		{12, "EMIK12", 2500, 0},
		{18, "EMIK18", 2500, 0},
		{24, "EMIK24", 2500, 0},
		{36, "EMIK36", 2500, 0},
	},
	"ONECARD": {
		{3, "ONEC03", 2500, 0},
		{6, "ONEC06", 2500, 0},
		{9, "ONEC09", 2500, 0},
		{12, "ONEC12", 2500, 0},
		{18, "ONEC18", 2500, 0},
		{24, "ONEC24", 2500, 0},
	},
	"RATN": {
		{3, "EMIRBL3", 2500, 0},
		{6, "EMIRBL6", 2500, 0},
		{9, "EMIRBL9", 2500, 0},
		{12, "EMIRBL12", 2500, 0},
		{18, "EMIRBL18", 2500, 0},
		{24, "EMIRBL24", 2500, 0},
	},
	"SBIN": {
		{3, "SBI03", 2500, 0},
		{6, "SBI06", 2500, 0},
		{9, "SBI09", 2500, 0},
		{12, "SBI12", 2500, 0},
		{18, "SBI18", 10000, 0},
		{24, "SBI24", 10000, 0},
	},
	"SCBL": {
		{3, "EMISCB3", 2500, 0},
		{6, "EMISCB6", 2500, 0},
		{9, "EMISCB9", 2500, 0},
		{12, "EMISCB12", 2500, 0},
		{18, "EMISCB18", 2500, 0},
		{24, "EMISCB24", 2500, 0},
	},
	"UTIB": {
		{3, "EMIA3", 2500, 1000000},
		{6, "EMIA6", 2500, 1000000},
		{9, "EMIA9", 2500, 1000000},
		{12, "EMIA12", 2500, 1000000},
		{18, "EMIA18", 2500, 1000000},
		{24, "EMIA24", 2500, 1000000},
	},
	"YESB": {
		{3, "EMIY03", 1500, 0},
		{6, "EMIY06", 1500, 0},
		{9, "EMIY09", 1500, 0},
		{12, "EMIY12", 1500, 0},
		{18, "EMIY18", 1500, 0},
		{24, "EMIY24", 1500, 0},
	},
}

var cardlessEMIPlans = map[string][]emiPlan{
	"AXIO": {
		{3, "AXIO03", 60000, 0},
		{6, "AXIO06", 60000, 0},
		{9, "AXIO09", 60000, 0},
		{12, "AXIO12", 60000, 0},
		{18, "AXIO18", 60000, 0},
		{24, "AXIO24", 60000, 0},
	},
	"HDFC": {
		{3, "HDFCCL03", 5000, 500000},
		{6, "HDFCCL06", 5000, 500000},
		{9, "HDFCCL09", 5000, 500000},
		{12, "HDFCCL12", 5000, 500000},
		{18, "HDFCCL18", 5000, 500000},
	},
	"HOMECREDIT": {
		{3, "HMECDT03", 2000, 99999999},
		{6, "HMECDT06", 2000, 99999999},
		{9, "HMECDT09", 2000, 99999999},
		{12, "HMECDT12", 2000, 99999999},
	},
	"LAZYPAY": {
		{3, "LPEMI03", 3000, 60000},
		{6, "LPEMI06", 6000, 100000},
		{9, "LPEMI09", 15000, 100000},
		{12, "LPEMI12", 20000, 100000},
	},
}

// emiEnforce returns enforce_paymethod for an EMI payment: the plans of the requested bank and
// tenure that PayU offers for the amount. Without a request, or when no plan matches, the
// customer chooses from all EMI options.
func emiEnforce(m *sdk.EMIMethod, amount int64) string {
	if m == nil || (m.BankCode == "" && m.TenureMonths == 0) {
		return emiCategory
	}
	plans := cardEMIPlans
	if m.Kind == "cardless" {
		plans = cardlessEMIPlans
	}
	var codes []string
	for bank, list := range plans {
		if m.BankCode != "" && m.BankCode != bank {
			continue
		}
		for _, p := range list {
			if (m.TenureMonths == 0 || m.TenureMonths == p.months) && amount >= p.min*100 && (p.max == 0 || amount <= p.max*100) {
				codes = append(codes, p.code)
			}
		}
	}
	if len(codes) == 0 {
		return emiCategory
	}
	slices.Sort(codes) // map order must not change the request
	return strings.Join(codes, "|")
}
