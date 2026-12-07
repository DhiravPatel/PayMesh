package config

import (
	"strings"
	"testing"
	"time"
)

// Dashboard session lifetimes (ASVS V3.3.2): 30 minutes idle and 12 hours absolute by default,
// configurable within bounds, and the idle timeout never longer than the maximum age.
func TestSessionTimeouts(t *testing.T) {
	c, err := Load(Options{Getenv: envOf(valid())})
	if err != nil {
		t.Fatal(err)
	}
	if c.SessionIdleTimeout != 30*time.Minute || c.SessionMaxAge != 12*time.Hour {
		t.Fatalf("defaults: idle %s, max age %s", c.SessionIdleTimeout, c.SessionMaxAge)
	}
	if r := c.Redacted(); r["SESSION_IDLE_TIMEOUT"] != "30m0s" || r["SESSION_MAX_AGE"] != "12h0m0s" {
		t.Fatalf("doctor view: %v %v", r["SESSION_IDLE_TIMEOUT"], r["SESSION_MAX_AGE"])
	}

	e := valid()
	e["PAYMESH_SESSION_IDLE_TIMEOUT"], e["PAYMESH_SESSION_MAX_AGE"] = "15m", "8h"
	if c, err = Load(Options{Getenv: envOf(e)}); err != nil || c.SessionIdleTimeout != 15*time.Minute || c.SessionMaxAge != 8*time.Hour {
		t.Fatalf("custom values: %v %+v", err, c)
	}

	for _, tc := range []struct{ idle, maxAge, want string }{
		{"1m", "12h", "PAYMESH_SESSION_IDLE_TIMEOUT: minimum is 5m"},
		{"30m", "10m", "PAYMESH_SESSION_MAX_AGE: must be between 15m and 720h"},
		{"30m", "1000h", "PAYMESH_SESSION_MAX_AGE: must be between 15m and 720h"},
		{"2h", "1h", "PAYMESH_SESSION_IDLE_TIMEOUT: must not exceed PAYMESH_SESSION_MAX_AGE"},
		{"soon", "12h", "PAYMESH_SESSION_IDLE_TIMEOUT: invalid duration"},
	} {
		e := valid()
		e["PAYMESH_SESSION_IDLE_TIMEOUT"], e["PAYMESH_SESSION_MAX_AGE"] = tc.idle, tc.maxAge
		_, err := Load(Options{Getenv: envOf(e)})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("idle %s, max age %s: got %v, want %q", tc.idle, tc.maxAge, err, tc.want)
		}
	}
}

// ASVS V2.1.7: the breach-corpus lookup for new passwords is off unless set to hibp.
func TestPasswordBreachCheck(t *testing.T) {
	c, err := Load(Options{Getenv: envOf(valid())})
	if err != nil || c.PasswordBreachCheck != "off" || c.Redacted()["PASSWORD_BREACH_CHECK"] != "off" {
		t.Fatalf("default: %v %q", err, c.PasswordBreachCheck)
	}
	e := valid()
	e["PAYMESH_PASSWORD_BREACH_CHECK"] = "HIBP"
	if c, err = Load(Options{Getenv: envOf(e)}); err != nil || c.PasswordBreachCheck != "hibp" {
		t.Fatalf("hibp: %v %+v", err, c)
	}
	e["PAYMESH_PASSWORD_BREACH_CHECK"] = "pwned"
	if _, err := Load(Options{Getenv: envOf(e)}); err == nil || !strings.Contains(err.Error(), "PAYMESH_PASSWORD_BREACH_CHECK: must be off or hibp") {
		t.Fatalf("invalid value: %v", err)
	}
}
