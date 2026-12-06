package disputes

import (
	"strings"
	"testing"
)

func TestNormalizeReason(t *testing.T) {
	for in, want := range map[string]string{"": "general", " Fraudulent ": "fraudulent", "duplicate": "duplicate", "made_up": "other"} {
		if got := normalizeReason(in); got != want {
			t.Errorf("normalizeReason(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCheckEvidence(t *testing.T) {
	str := func(s string) *string { return &s }
	files := func(f ...string) *[]string { return &f }
	ok := []evidenceRequest{
		{Evidence: map[string]*string{"product_description": str("shoes"), "removed": nil}},
		{FileIDs: files("file_a", "file_b")},
	}
	for i, r := range ok {
		if err := checkEvidence(r); err != nil {
			t.Errorf("ok[%d]: %v", i, err)
		}
	}
	bad := []evidenceRequest{
		{Evidence: map[string]*string{"Bad Name": str("x")}},
		{Evidence: map[string]*string{"note": str(strings.Repeat("a", maxEvidenceText+1))}},
		{Evidence: map[string]*string{"note": str("card 4242424242424242")}},
		{FileIDs: files("file_a", "file_a")},
		{FileIDs: files("pay_a")},
	}
	for i, r := range bad {
		if err := checkEvidence(r); err == nil {
			t.Errorf("bad[%d] accepted", i)
		}
	}
}
