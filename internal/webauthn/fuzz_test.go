package webauthn_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/paymesh/paymesh/internal/webauthn"
	wt "github.com/paymesh/paymesh/internal/webauthn/webauthntest"
)

// FuzzParseAttestationObject: no attestation object makes registration panic; a refusal wraps
// ErrVerification, and an accepted credential is complete and has a key VerifyAssertion can use.
// The client data is honest and the credential id is compared last, so every parser is reached.
func FuzzParseAttestationObject(f *testing.F) {
	for _, alg := range algorithms {
		for _, format := range []string{"none", "packed", "tpm"} {
			r := newReg(f, format)
			r.alg, r.cose = alg, coseKey(f, alg)
			f.Add(mustB64(f, r.response(f).Response.AttestationObject))
			r.flags |= wt.FlagED
			r.ext = wt.CBOR(cmap("credProtect", 2))
			f.Add(mustB64(f, r.response(f).Response.AttestationObject))
		}
	}
	for _, v := range chromiumVectors(f) {
		f.Add(mustB64(f, v.Registration.Response.AttestationObject))
	}
	cdj := wt.ClientDataJSON("webauthn.create", challenge, origin)
	f.Fuzz(func(t *testing.T, attObj []byte) {
		cred, err := rp.VerifyRegistration(wt.RegistrationResponse(credID, cdj, attObj, nil), challenge)
		if err != nil {
			if !errors.Is(err, webauthn.ErrVerification) || cred != nil {
				t.Fatalf("refusal %v with credential %+v", err, cred)
			}
			return
		}
		if !bytes.Equal(cred.ID, credID) || len(cred.AAGUID) != 16 || (cred.BackedUp && !cred.BackupEligible) {
			t.Fatalf("credential = %+v", cred)
		}
		// The stored key parses again: the only thing wrong with this assertion is its signature.
		resp := wt.AssertionResponse(credID, wt.ClientDataJSON("webauthn.get", challenge, origin),
			wt.AuthenticatorData(rpID, wt.FlagUP, 1, nil, nil), []byte{0}, nil)
		a, err := webauthn.ParseAssertion(resp)
		if err != nil {
			t.Fatal(err)
		}
		_, err = rp.VerifyAssertion(a, challenge, cred.PublicKey, 0)
		refused(t, err, "signature is invalid")
	})
}

// FuzzParseAssertion: no assertion response or stored key makes parsing or verification panic,
// and a Chromium credential's key accepts nothing but the assertion Chromium signed. (Fuzz workers
// are separate processes, so only the recorded keys are the same in all of them.)
func FuzzParseAssertion(f *testing.F) {
	type signed struct{ clientData, authData string }
	genuine := map[string]signed{} // by stored key
	expected := seq(32)
	id := wt.B64(credID)
	for _, v := range chromiumVectors(f) {
		cred, err := rp.VerifyRegistration(&v.Registration, seq(0))
		if err != nil {
			f.Fatal(err)
		}
		r := v.Assertion.Response
		cdj, authData := mustB64(f, r.ClientDataJSON), mustB64(f, r.AuthenticatorData)
		genuine[string(cred.PublicKey)] = signed{string(cdj), string(authData)}
		f.Add(id, cdj, authData, mustB64(f, r.Signature), "", cred.PublicKey)
	}
	for _, alg := range algorithms {
		cdj := wt.ClientDataJSON("webauthn.get", expected, origin)
		authData := wt.AuthenticatorData(rpID, wt.FlagUP|wt.FlagED, 2, nil, wt.CBOR(cmap("uvm", []any{})))
		f.Add(id, cdj, authData, sign(f, alg, authData, cdj), "aGFuZGxl", coseKey(f, alg))
	}
	f.Fuzz(func(t *testing.T, id string, cdj, authData, sig []byte, userHandle string, key []byte) {
		resp := wt.AssertionResponse(credID, cdj, authData, sig, nil)
		resp.ID, resp.RawID, resp.Response.UserHandle = id, id, userHandle
		a, err := webauthn.ParseAssertion(resp)
		if err != nil {
			if !errors.Is(err, webauthn.ErrVerification) || a != nil {
				t.Fatalf("refusal %v with assertion %+v", err, a)
			}
			return
		}
		if len(a.CredentialID) < 16 || len(a.UserHandle) > 64 || len(a.Challenge) == 0 {
			t.Fatalf("assertion = %+v", a)
		}
		res, err := rp.VerifyAssertion(a, expected, key, 0)
		if err != nil {
			if !errors.Is(err, webauthn.ErrVerification) || res != nil {
				t.Fatalf("refusal %v with result %+v", err, res)
			}
			return
		}
		if want, ok := genuine[string(key)]; ok && want != (signed{string(cdj), string(authData)}) {
			t.Fatalf("accepted a forged assertion: client data %q, authenticator data %x", cdj, authData)
		}
	})
}
