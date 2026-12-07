package config

import (
	"strings"
	"testing"
)

func TestEmailAndWebAuthnSettings(t *testing.T) {
	smtp := map[string]string{"PAYMESH_EMAIL_TRANSPORT": "smtp", "PAYMESH_EMAIL_FROM": "PayMesh <pay@example.com>",
		"PAYMESH_SMTP_ADDR": "smtp.example.com:587", "PAYMESH_SMTP_USERNAME": "u", "PAYMESH_SMTP_PASSWORD": "hunter-smtp-secret"}
	with := func(over map[string]string) map[string]string {
		e := production(smtp)
		for k, v := range over {
			e[k] = v
		}
		return e
	}
	if c, err := Load(Options{Getenv: envOf(production(nil))}); err != nil || c.EmailEnabled() {
		t.Fatalf("production default: %v", err)
	}
	c, err := Load(Options{Getenv: envOf(with(nil))})
	if err != nil || !c.EmailEnabled() || c.SMTPTLS != "starttls" {
		t.Fatalf("smtp: %v %+v", err, c)
	}
	dev, err := Load(Options{Getenv: envOf(production(map[string]string{"PAYMESH_ENVIRONMENT_MODE": "development"}))})
	if err != nil || dev.EmailTransport != "file" || dev.EmailFileDir == "" {
		t.Fatalf("development default: %v", err)
	}
	for name, over := range map[string]map[string]string{
		"file in production":  {"PAYMESH_EMAIL_TRANSPORT": "file"},
		"unknown transport":   {"PAYMESH_EMAIL_TRANSPORT": "pigeon"},
		"no sender":           {"PAYMESH_EMAIL_FROM": ""},
		"no relay":            {"PAYMESH_SMTP_ADDR": ""},
		"user, no password":   {"PAYMESH_SMTP_PASSWORD": ""},
		"remote without TLS":  {"PAYMESH_SMTP_TLS": "none"},
		"unknown TLS mode":    {"PAYMESH_SMTP_TLS": "maybe"},
		"RP id is an address": {"PAYMESH_WEBAUTHN_RP_ID": "127.0.0.1"},
		"foreign RP id":       {"PAYMESH_WEBAUTHN_RP_ID": "attacker.example"},
	} {
		if _, err := Load(Options{Getenv: envOf(with(over))}); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "hunter-smtp-secret") {
			t.Errorf("%s: the error shows the SMTP password", name)
		}
	}
	ip := with(map[string]string{"PAYMESH_ENVIRONMENT_MODE": "development", "PAYMESH_PUBLIC_BASE_URL": "http://127.0.0.1:8080"})
	if c, err := Load(Options{Getenv: envOf(ip)}); err != nil || c.WebAuthnRPID != "" {
		t.Fatalf("an IP base URL has no RP id: %v", err)
	}
}
