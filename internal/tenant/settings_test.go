package tenant

import "testing"

func TestReturnURLDomains(t *testing.T) {
	s, err := ParseSettings([]byte(`{"return_url_domains":["shop.example.com","*.pay.example.org"]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		url, env string
		want     bool
	}{
		{"https://shop.example.com/done?x=1", "live", true},
		{"https://SHOP.example.com.:8443/", "live", true},
		{"https://example.com/", "live", false},
		{"https://shop.example.com.evil.test/", "live", false},
		{"https://shop.example.com@evil.test/", "live", false},
		{"https://a.b.pay.example.org/", "live", true},
		{"https://pay.example.org/", "live", false},
		{"https://evilpay.example.org/", "live", false},
		{"http://localhost:3000/", "test", true},
		{"http://127.0.0.1:3000/", "test", true},
		{"https://localhost/", "live", false},
	} {
		if got := s.AllowsReturnURL(c.url, c.env); got != c.want {
			t.Errorf("%s (%s): %v, want %v", c.url, c.env, got, c.want)
		}
	}
	if !(Settings{}).AllowsReturnURL("https://anything.test/", "live") {
		t.Error("no list must allow every host")
	}
	for _, bad := range []string{`{"return_url_domains":["https://x.example"]}`, `{"return_url_domains":["*"]}`, `{"return_url_domains":["*.com:80"]}`,
		`{"return_url_domains":["Shop.example.com"]}`, `{"return_url_domains":["10.0.0.1"]}`, `{"customer_retention_days":7}`, `{"customer_retention_days":-1}`} {
		if _, err := ParseSettings([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
