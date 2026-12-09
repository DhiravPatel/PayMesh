package tax

import "testing"

func TestIncluded(t *testing.T) {
	for _, c := range []struct {
		amount int64
		rate   int
		halves bool
		want   int64
	}{{118000, 1800, false, 18000}, {118000, 1800, true, 18000}, {49900, 1800, false, 7612}, {49900, 1800, true, 7612}, {100, 1800, true, 16}, {100, 1800, false, 15},
		{10500, 500, true, 500}, {1, 1800, true, 0}, {0, 1800, true, 0}, {5000, 0, true, 0}, {1_000_000_000_000_000, MaxRate, false, 500_000_000_000_000}} {
		if got := Included(c.amount, c.rate, c.halves); got != c.want {
			t.Errorf("%+v: %d", c, got)
		}
	}
	if Percent(1800, 2) != "9" || Percent(500, 2) != "2.5" || Percent(25, 2) != "0.125" || Percent(1000, 1) != "10" || Percent(0, 1) != "0" {
		t.Error("percent")
	}
}

func TestIndia(t *testing.T) {
	for in, want := range map[string]string{"29": "29", "ka": "29", "IN-KA": "29", "Karnataka": "29", " tamil  nadu ": "33", "Jammu & Kashmir": "01",
		"Other Countries": "", "96": "", "California": "", "": ""} {
		if got := State(in); got != want {
			t.Errorf("State(%q) = %q, want %q", in, got, want)
		}
	}
	// The first two are published examples.
	for in, want := range map[string]bool{"27AAPFU0939F1ZV": true, "29AAGCB7383J1Z4": true, "27AAPFU0939F1ZW": false, "99AAPFU0939F1ZV": false,
		"27aapfu0939f1zv": false, "27AAPFU0939F1Z": false} {
		if ValidGSTIN(in) != want {
			t.Errorf("ValidGSTIN(%s) != %v", in, want)
		}
	}
	if n := len(States()); n != 36 {
		t.Errorf("%d states and territories", n)
	}
}
