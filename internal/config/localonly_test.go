package config

import (
	"net/url"
	"testing"
)

// The development pepper is only allowed on a server nobody else can reach: a localhost base URL is
// not enough when the server listens on every interface.
func TestLocalOnlyNeedsLoopbackListener(t *testing.T) {
	for _, c := range []struct {
		base, addr string
		want       bool
	}{
		{"http://localhost:8090", "127.0.0.1:8090", true},
		{"http://localhost:8090", "[::1]:8090", true},
		{"http://127.0.0.1:8090", "localhost:8090", true},
		{"http://localhost:8080", ":8080", false},
		{"http://localhost:8080", "0.0.0.0:8080", false},
		{"http://localhost:8080", "[::]:8080", false},
		{"http://localhost:8080", "192.168.1.5:8080", false},
		{"http://localhost:8080", "garbage", false},
		{"https://pay.example.com", "127.0.0.1:8080", false},
	} {
		u, _ := url.Parse(c.base)
		cfg := &Config{PublicBaseURL: u, HTTPAddr: c.addr}
		if got := cfg.LocalOnly(); got != c.want {
			t.Errorf("base %s, listen %s: LocalOnly = %v", c.base, c.addr, got)
		}
	}
	if (&Config{HTTPAddr: "127.0.0.1:8080"}).LocalOnly() {
		t.Error("no base URL")
	}
}

// A local sandbox listens on loopback unless PAYMESH_HTTP_ADDR says otherwise.
func TestLocalSandboxListensOnLoopback(t *testing.T) {
	e := map[string]string{"HOME": "/home/dev", "PAYMESH_DATABASE_URL": "postgres://u:p@localhost/paymesh"}
	o := Options{Getenv: envOf(e), Local: true, Defaults: map[string]string{"ENVIRONMENT_MODE": "development"}}
	c, err := Load(o)
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != "127.0.0.1:8080" || c.BaseURL() != "http://localhost:8080" || !c.LocalOnly() {
		t.Fatalf("listen %s, base %s", c.HTTPAddr, c.BaseURL())
	}
	e["PAYMESH_HTTP_ADDR"] = ":9000"
	if c, err = Load(o); err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != ":9000" || c.BaseURL() != "http://localhost:9000" || c.LocalOnly() {
		t.Fatalf("explicit listen %s, base %s", c.HTTPAddr, c.BaseURL())
	}
}
