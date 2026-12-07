package webauthn_test

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/paymesh/paymesh/internal/webauthn"
	wt "github.com/paymesh/paymesh/internal/webauthn/webauthntest"
)

const (
	rpID   = "pay.example.com"
	origin = "https://pay.example.com"
)

var (
	rp         = webauthn.RelyingParty{ID: rpID, Name: "PayMesh", Origins: []string{origin, "http://localhost:8080"}}
	challenge  = bytes.Repeat([]byte{0xfb, 0x01}, 16)
	algorithms = map[string]int{"ES256": webauthn.AlgES256, "EdDSA": webauthn.AlgEdDSA, "RS256": webauthn.AlgRS256}
	credID     = bytes.Repeat([]byte{0xc1}, 32)
	aaguid     = []byte("paymesh-test-key")

	// Keys are shared by the tests: generating an RSA key takes a while under the race detector.
	keys = sync.OnceValue(func() map[int]crypto.Signer {
		out := map[int]crypto.Signer{}
		for _, alg := range algorithms {
			a, err := wt.New(alg)
			if err != nil {
				panic(err)
			}
			out[alg] = a.Key
		}
		return out
	})
)

// cmap builds a CBOR map from alternating keys and values.
func cmap(kv ...any) wt.Map {
	m := wt.Map{}
	for i := 0; i < len(kv); i += 2 {
		m = append(m, wt.Pair{Key: kv[i], Value: kv[i+1]})
	}
	return m
}

func coseKey(t testing.TB, alg int) []byte {
	t.Helper()
	b, err := wt.COSEKey(alg, keys()[alg].Public())
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sign(t testing.TB, alg int, authData, cdj []byte) []byte {
	t.Helper()
	sig, err := wt.Sign(alg, keys()[alg], authData, cdj)
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

// refused checks that err is a verification failure for the expected reason, so that a negative
// case cannot pass because of some other check.
func refused(t *testing.T, err error, reason string) {
	t.Helper()
	if !errors.Is(err, webauthn.ErrVerification) {
		t.Fatalf("error = %v, want ErrVerification", err)
	}
	if !strings.Contains(err.Error(), reason) {
		t.Fatalf("error = %q, want the reason %q", err, reason)
	}
}

// flip returns a copy of b with one bit changed.
func flip(b []byte, i int) []byte {
	c := bytes.Clone(b)
	c[i] ^= 1
	return c
}

// ------------------------------------------------------------------ happy paths

func TestRegisterAndAssert(t *testing.T) {
	for name, alg := range algorithms {
		for _, format := range []string{"none", "packed"} {
			t.Run(name+"/"+format, func(t *testing.T) {
				a := wt.NewWithKey(alg, keys()[alg], credID)
				a.UserHandle = []byte("handle")
				a.Transports = []string{"usb", "nfc", "usb", "teleport"}
				register := a.Register
				if format == "packed" {
					register = a.RegisterPacked
				}
				resp, err := register(rpID, origin, challenge)
				if err != nil {
					t.Fatal(err)
				}
				cred, err := rp.VerifyRegistration(resp, challenge)
				if err != nil {
					t.Fatal(err)
				}
				want := &webauthn.Credential{ID: credID, PublicKey: coseKey(t, alg), Algorithm: alg, SignCount: 1,
					AAGUID: aaguid, Transports: []string{"usb", "nfc"}, UserVerified: true}
				if !reflect.DeepEqual(cred, want) {
					t.Fatalf("credential = %+v\nwant %+v", cred, want)
				}
				stored := cred.SignCount
				for range 3 {
					ch := webauthn.NewChallenge()
					ar, err := a.Assert(rpID, "http://localhost:8080", ch)
					if err != nil {
						t.Fatal(err)
					}
					as, err := webauthn.ParseAssertion(ar)
					if err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(as.CredentialID, credID) || !bytes.Equal(as.Challenge, ch) || string(as.UserHandle) != "handle" {
						t.Fatalf("parsed assertion = %+v", as)
					}
					res, err := rp.VerifyAssertion(as, ch, cred.PublicKey, stored)
					if err != nil {
						t.Fatal(err)
					}
					if res.SignCount != stored+1 || !res.UserVerified || res.BackedUp || res.BackupEligible {
						t.Fatalf("result = %+v after counter %d", res, stored)
					}
					stored = res.SignCount
				}
			})
		}
	}
}

// Both packages produce and read the JSON form the API carries.
func TestJSONRoundTrip(t *testing.T) {
	a := wt.NewWithKey(webauthn.AlgES256, keys()[webauthn.AlgES256], credID)
	reg, err := a.Register(rpID, origin, challenge)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(reg)
	if err != nil {
		t.Fatal(err)
	}
	var back webauthn.RegistrationResponse
	if err := strictJSON(b, &back); err != nil {
		t.Fatal(err)
	}
	if _, err := rp.VerifyRegistration(&back, challenge); err != nil {
		t.Fatal(err)
	}
	// Members browsers may send as null.
	var as webauthn.AssertionResponse
	if err := strictJSON([]byte(`{"id":"AA","rawId":"AA","type":"public-key","authenticatorAttachment":null,"clientExtensionResults":{"appid":false},
		"response":{"clientDataJSON":"AA","authenticatorData":"AA","signature":"AA","userHandle":null,"attestationObject":null}}`), &as); err != nil {
		t.Fatal(err)
	}
}

func strictJSON(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// TestChromiumVectors verifies responses recorded from Chromium's own WebAuthn implementation
// (virtual authenticators driven over the DevTools protocol, toJSON() output unedited), so the
// package is checked against an encoder it does not share code with. The registration challenge
// is bytes 0 to 31 and the assertion challenge bytes 32 to 63.
func TestChromiumVectors(t *testing.T) {
	want := map[string]struct {
		alg          int
		format       string
		uv, be, bs   bool
		regCount     uint32
		hiddenAAGUID bool
	}{
		"es256-none":     {alg: webauthn.AlgES256, format: "none", uv: true, regCount: 1, hiddenAAGUID: true},
		"es256-direct":   {alg: webauthn.AlgES256, format: "packed", uv: true, regCount: 1},
		"u2f-none":       {alg: webauthn.AlgES256, format: "none", hiddenAAGUID: true},
		"u2f-direct":     {alg: webauthn.AlgES256, format: "fido-u2f", hiddenAAGUID: true},
		"eddsa-none":     {alg: webauthn.AlgEdDSA, format: "none", uv: true, regCount: 1, hiddenAAGUID: true},
		"rs256-none":     {alg: webauthn.AlgRS256, format: "none", uv: true, regCount: 1, hiddenAAGUID: true},
		"passkey-synced": {alg: webauthn.AlgES256, format: "none", uv: true, be: true, bs: true, regCount: 1},
	}
	vectors := chromiumVectors(t)
	if len(vectors) != len(want) {
		t.Fatalf("%d vectors, want %d", len(vectors), len(want))
	}
	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			w, ok := want[v.Name]
			if !ok {
				t.Fatal("unexpected vector")
			}
			attObj := mustB64(t, v.Registration.Response.AttestationObject)
			if !bytes.Contains(attObj, wt.CBOR(w.format)) {
				t.Fatalf("attestation format is not %s", w.format)
			}
			cred, err := rp.VerifyRegistration(&v.Registration, seq(0))
			if err != nil {
				t.Fatal(err)
			}
			if cred.Algorithm != w.alg || cred.Algorithm != v.Registration.Response.PublicKeyAlgorithm || cred.SignCount != w.regCount ||
				cred.UserVerified != w.uv || cred.BackupEligible != w.be || cred.BackedUp != w.bs ||
				bytes.Equal(cred.AAGUID, make([]byte, 16)) != w.hiddenAAGUID || len(cred.Transports) != 1 {
				t.Fatalf("credential = %+v", cred)
			}
			// Chromium also exports the key as SubjectPublicKeyInfo: the COSE key must be the same one.
			spki, err := x509.ParsePKIXPublicKey(mustB64(t, v.Registration.Response.PublicKey))
			if err != nil {
				t.Fatal(err)
			}
			if cose, err := wt.COSEKey(w.alg, spki); err != nil || !bytes.Equal(cose, cred.PublicKey) {
				t.Fatalf("COSE key %x differs from the exported key %x (%v)", cred.PublicKey, cose, err)
			}
			as, err := webauthn.ParseAssertion(&v.Assertion)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(as.Challenge, seq(32)) || !bytes.Equal(as.CredentialID, cred.ID) {
				t.Fatalf("parsed assertion = %+v", as)
			}
			res, err := rp.VerifyAssertion(as, seq(32), cred.PublicKey, cred.SignCount)
			if err != nil {
				t.Fatal(err)
			}
			if res.SignCount != 2 || res.UserVerified != w.uv || res.BackedUp != w.bs || res.BackupEligible != w.be {
				t.Fatalf("result = %+v", res)
			}
			_, err = rp.VerifyAssertion(as, seq(32), cred.PublicKey, res.SignCount)
			if !errors.Is(err, webauthn.ErrCloned) {
				t.Fatalf("replayed counter: %v, want ErrCloned", err)
			}
			_, err = rp.VerifyRegistration(&v.Registration, seq(32))
			refused(t, err, "challenge does not match")
		})
	}
}

type vector struct {
	Name         string                        `json:"name"`
	Registration webauthn.RegistrationResponse `json:"registration"`
	Assertion    webauthn.AssertionResponse    `json:"assertion"`
}

func chromiumVectors(t testing.TB) []vector {
	t.Helper()
	b, err := os.ReadFile("testdata/chromium.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Browser string   `json:"browser"`
		Vectors []vector `json:"vectors"`
	}
	// Strict, like the API's request decoder: every member Chromium sends must be known.
	if err := strictJSON(b, &f); err != nil {
		t.Fatal(err)
	}
	return f.Vectors
}

// seq returns the 32 bytes from n up.
func seq(n byte) []byte {
	b := make([]byte, 32)
	for i := range b {
		b[i] = n + byte(i)
	}
	return b
}

func mustB64(t testing.TB, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// ------------------------------------------------------------------ registration

// reg describes a registration response; the zero changes give an honest one.
type reg struct {
	alg           int // the signing key
	rpID          string
	cdj           []byte
	flags         byte
	aaguid, id    []byte
	cose          []byte
	noAttested    bool
	ext           []byte
	format        string
	stmt          any                   // overrides the statement
	editStmt      func(m wt.Map) wt.Map // edits the honest packed statement
	editAuthData  func(b []byte) []byte // after signing
	editCDJ       func(b []byte) []byte // after signing
	editAttObj    func(b []byte) []byte // the encoded attestation object
	editAttestObj func(m wt.Map) wt.Map // the attestation object's members
	edit          func(r *webauthn.RegistrationResponse)
	expected      []byte // challenge the server expects
}

func newReg(t testing.TB, format string) *reg {
	return &reg{alg: webauthn.AlgES256, rpID: rpID, cdj: wt.ClientDataJSON("webauthn.create", challenge, origin),
		flags: wt.FlagUP | wt.FlagUV | wt.FlagAT, aaguid: aaguid, id: credID, cose: coseKey(t, webauthn.AlgES256),
		format: format, expected: challenge}
}

func (r *reg) response(t testing.TB) *webauthn.RegistrationResponse {
	t.Helper()
	var attested []byte
	if !r.noAttested {
		attested = wt.AttestedCredentialData(r.aaguid, r.id, r.cose)
	}
	authData, cdj := wt.AuthenticatorData(r.rpID, r.flags, 1, attested, r.ext), r.cdj
	stmt := r.stmt
	if stmt == nil {
		m := cmap()
		if r.format == "packed" {
			m = cmap("alg", r.alg, "sig", sign(t, r.alg, authData, cdj))
		}
		if r.editStmt != nil {
			m = r.editStmt(m)
		}
		stmt = m
	}
	if r.editAuthData != nil {
		authData = r.editAuthData(authData)
	}
	if r.editCDJ != nil {
		cdj = r.editCDJ(cdj)
	}
	obj := cmap("fmt", r.format, "attStmt", stmt, "authData", authData)
	if r.editAttestObj != nil {
		obj = r.editAttestObj(obj)
	}
	attObj := wt.CBOR(obj)
	if r.editAttObj != nil {
		attObj = r.editAttObj(attObj)
	}
	resp := wt.RegistrationResponse(credID, cdj, attObj, []string{"usb"})
	if r.edit != nil {
		r.edit(resp)
	}
	return resp
}

func rawClientData(s string) []byte {
	return []byte(strings.ReplaceAll(s, "CHALLENGE", wt.B64(challenge)))
}

// clientDataCases are client data both ceremonies refuse; TYPE stands for the ceremony's type.
var clientDataCases = []struct{ name, json, want string }{
	{"other origin", `{"type":"TYPE","challenge":"CHALLENGE","origin":"https://evil.example"}`, "origin is not allowed"},
	{"origin with our origin as prefix", `{"type":"TYPE","challenge":"CHALLENGE","origin":"https://pay.example.com.evil.example"}`, "origin is not allowed"},
	{"subdomain origin", `{"type":"TYPE","challenge":"CHALLENGE","origin":"https://a.pay.example.com"}`, "origin is not allowed"},
	{"http origin", `{"type":"TYPE","challenge":"CHALLENGE","origin":"http://pay.example.com"}`, "origin is not allowed"},
	{"origin with a port", `{"type":"TYPE","challenge":"CHALLENGE","origin":"https://pay.example.com:8443"}`, "origin is not allowed"},
	{"origin with a slash", `{"type":"TYPE","challenge":"CHALLENGE","origin":"https://pay.example.com/"}`, "origin is not allowed"},
	{"null origin string", `{"type":"TYPE","challenge":"CHALLENGE","origin":"null"}`, "origin is not allowed"},
	{"missing origin", `{"type":"TYPE","challenge":"CHALLENGE"}`, "origin is missing"},
	{"null origin", `{"type":"TYPE","challenge":"CHALLENGE","origin":null}`, "origin is missing"},
	{"origin in other letter case", `{"type":"TYPE","challenge":"CHALLENGE","ORIGIN":"https://pay.example.com"}`, "origin is missing"},
	{"missing type", `{"challenge":"CHALLENGE","origin":"https://pay.example.com"}`, "type is missing"},
	{"type is a number", `{"type":1,"challenge":"CHALLENGE","origin":"https://pay.example.com"}`, "type is missing"},
	{"payment type", `{"type":"payment.get","challenge":"CHALLENGE","origin":"https://pay.example.com"}`, "type is not"},
	{"missing challenge", `{"type":"TYPE","origin":"https://pay.example.com"}`, "challenge is missing"},
	{"empty challenge", `{"type":"TYPE","challenge":"","origin":"https://pay.example.com"}`, "challenge is missing"},
	{"other challenge", `{"type":"TYPE","challenge":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","origin":"https://pay.example.com"}`, "challenge does not match"},
	{"challenge prefix", `{"type":"TYPE","challenge":"-wH7AfsB-wH7AfsB-wH7AQ","origin":"https://pay.example.com"}`, "challenge does not match"},
	{"padded challenge", `{"type":"TYPE","challenge":"CHALLENGE=","origin":"https://pay.example.com"}`, "challenge is not base64url"},
	{"long challenge", `{"type":"TYPE","challenge":"` + strings.Repeat("A", 1400) + `","origin":"https://pay.example.com"}`, "challenge is too long"},
	{"crossOrigin", `{"type":"TYPE","challenge":"CHALLENGE","origin":"https://pay.example.com","crossOrigin":true}`, "cross-origin"},
	{"crossOrigin is a string", `{"type":"TYPE","challenge":"CHALLENGE","origin":"https://pay.example.com","crossOrigin":"false"}`, "crossOrigin is not a boolean"},
	{"topOrigin", `{"type":"TYPE","challenge":"CHALLENGE","origin":"https://pay.example.com","crossOrigin":false,"topOrigin":"https://pay.example.com"}`, "cross-origin"},
	{"token binding", `{"type":"TYPE","challenge":"CHALLENGE","origin":"https://pay.example.com","tokenBinding":{"status":"present","id":"AA"}}`, "token binding"},
	{"malformed token binding", `{"type":"TYPE","challenge":"CHALLENGE","origin":"https://pay.example.com","tokenBinding":7}`, "tokenBinding is malformed"},
	{"null", `null`, "not a JSON object"},
	{"array", `[]`, "not a JSON object"},
	{"not JSON", `{"type":`, "not a JSON object"},
	{"two documents", `{"type":"TYPE","challenge":"CHALLENGE","origin":"https://pay.example.com"}{}`, "not a JSON object"},
	{"invalid UTF-8", "{\"type\":\"TYPE\",\"challenge\":\"CHALLENGE\",\"origin\":\"https://pay.example.com\",\"x\":\"\xff\"}", "not valid UTF-8"},
	{"too long", `{"type":"TYPE","challenge":"CHALLENGE","origin":"https://pay.example.com","x":"` + strings.Repeat("a", 4096) + `"}`, "too long"},
}

func clientDataFor(typ, s string) []byte { return rawClientData(strings.ReplaceAll(s, "TYPE", typ)) }

func TestRegistrationRefused(t *testing.T) {
	ecPoint := func(x, y any) []byte { return wt.CBOR(cmap(1, 2, 3, -7, -1, 1, -2, x, -3, y)) }
	rsaCOSE := func(n, e any) []byte { return wt.CBOR(cmap(1, 3, 3, -257, -1, n, -2, e)) }
	pt, err := keys()[webauthn.AlgES256].Public().(*ecdsa.PublicKey).Bytes()
	if err != nil {
		t.Fatal(err)
	}
	x, y := pt[1:33], pt[33:]
	rsaPub := keys()[webauthn.AlgRS256].Public().(*rsa.PublicKey)
	n, e := rsaPub.N.Bytes(), []byte{1, 0, 1}
	small, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	es384, err := wt.COSEKey(-35, p384.Public())
	if err != nil {
		t.Fatal(err)
	}
	extMap := wt.CBOR(cmap("credProtect", 2))
	cose := func(b []byte) func(*reg) { return func(r *reg) { r.cose = b } }

	cases := []struct {
		name, format string
		change       func(*reg)
		want         string
	}{
		{"assertion type", "none", func(r *reg) { r.cdj = wt.ClientDataJSON("webauthn.get", challenge, origin) }, "type is not webauthn.create"},
		{"other expected challenge", "none", func(r *reg) { r.expected = seq(0) }, "challenge does not match"},
		{"empty expected challenge", "none", func(r *reg) { r.expected = nil }, "expected challenge is too short"},

		// Response envelope.
		{"id differs from rawId", "none", func(r *reg) { r.edit = func(x *webauthn.RegistrationResponse) { x.ID = wt.B64(flip(credID, 0)) } }, "id and rawId differ"},
		{"missing id", "none", func(r *reg) { r.edit = func(x *webauthn.RegistrationResponse) { x.ID = "" } }, "id is missing"},
		{"missing rawId", "none", func(r *reg) { r.edit = func(x *webauthn.RegistrationResponse) { x.RawID = "" } }, "rawId is missing"},
		{"wrong credential type", "none", func(r *reg) { r.edit = func(x *webauthn.RegistrationResponse) { x.Type = "password" } }, "type is not public-key"},
		{"credential id not in authData", "none", func(r *reg) {
			r.edit = func(x *webauthn.RegistrationResponse) { x.ID = wt.B64(flip(credID, 0)); x.RawID = x.ID }
		}, "differs from rawId"},
		{"short rawId", "none", func(r *reg) {
			r.edit = func(x *webauthn.RegistrationResponse) { x.ID = wt.B64(credID[:15]); x.RawID = x.ID }
		}, "credential id length out of range"},
		{"long rawId", "none", func(r *reg) {
			r.edit = func(x *webauthn.RegistrationResponse) { x.ID = wt.B64(make([]byte, 1024)); x.RawID = x.ID }
		}, "rawId is not valid base64url or is too long"},
		{"missing client data", "none", func(r *reg) { r.edit = func(x *webauthn.RegistrationResponse) { x.Response.ClientDataJSON = "" } }, "clientDataJSON is missing"},
		{"missing attestation object", "none", func(r *reg) {
			r.edit = func(x *webauthn.RegistrationResponse) { x.Response.AttestationObject = "" }
		}, "attestationObject is missing"},
		{"attestation object is not base64", "none", func(r *reg) {
			r.edit = func(x *webauthn.RegistrationResponse) { x.Response.AttestationObject += "\n" }
		}, "attestationObject is not valid base64url"},
		{"oversized attestation object", "none", func(r *reg) { r.editAttObj = func(b []byte) []byte { return append(b, make([]byte, 64<<10)...) } },
			"attestationObject is not valid base64url or is too long"},

		// Attestation object.
		{"trailing bytes", "none", func(r *reg) { r.editAttObj = func(b []byte) []byte { return append(b, 0) } }, "trailing bytes"},
		{"truncated", "none", func(r *reg) { r.editAttObj = func(b []byte) []byte { return b[:len(b)-1] } }, "truncated input"},
		{"indefinite-length map", "none", func(r *reg) {
			r.editAttObj = func(b []byte) []byte { return append(append([]byte{0xbf}, b[1:]...), 0xff) }
		}, "indefinite length"},
		{"not a map", "none", func(r *reg) { r.editAttObj = func([]byte) []byte { return []byte{0x80} } }, "attestation object is not a map"},
		{"duplicate member", "none", func(r *reg) {
			r.editAttestObj = func(m wt.Map) wt.Map { return append(m, wt.Pair{Key: "fmt", Value: "none"}) }
		}, "duplicate map key"},
		{"nesting bomb", "none", func(r *reg) {
			r.editAttestObj = func(m wt.Map) wt.Map {
				return append(m, wt.Pair{Key: "x", Value: wt.Raw(bytes.Repeat([]byte{0x81}, 60000))})
			}
		}, "nesting too deep"},
		{"no fmt", "none", func(r *reg) { r.editAttestObj = func(m wt.Map) wt.Map { return m[1:] } }, "lacks fmt, attStmt or authData"},
		{"no authData", "none", func(r *reg) { r.editAttestObj = func(m wt.Map) wt.Map { return m[:2] } }, "lacks fmt, attStmt or authData"},
		{"attStmt is not a map", "none", func(r *reg) { r.stmt = []any{} }, "lacks fmt, attStmt or authData"},
		{"empty fmt", "", func(*reg) {}, "attestation format is invalid"},
		{"long fmt", strings.Repeat("x", 33), func(*reg) {}, "attestation format is invalid"},

		// Authenticator data.
		{"other rp id", "none", func(r *reg) { r.rpID = "example.com" }, "rpIdHash"},
		{"no user presence", "none", func(r *reg) { r.flags &^= wt.FlagUP }, "user presence"},
		{"no attested credential data", "none", func(r *reg) { r.flags &^= wt.FlagAT; r.noAttested = true }, "attested credential data is missing"},
		{"AT cleared over attested data", "none", func(r *reg) { r.flags &^= wt.FlagAT }, "trailing bytes"},
		{"AT set without attested data", "none", func(r *reg) { r.noAttested = true }, "attested credential data is truncated"},
		{"backed up but not eligible", "none", func(r *reg) { r.flags |= wt.FlagBS }, "backup state"},
		{"ED set without extensions", "none", func(r *reg) { r.flags |= wt.FlagED }, "extension outputs"},
		{"extensions without ED", "none", func(r *reg) { r.ext = extMap }, "trailing bytes"},
		{"extensions are not a map", "none", func(r *reg) { r.flags |= wt.FlagED; r.ext = []byte{0x01} }, "extension outputs are not a map"},
		{"bytes after extensions", "none", func(r *reg) { r.flags |= wt.FlagED; r.ext = append(bytes.Clone(extMap), 0) }, "trailing bytes"},
		{"short authData", "none", func(r *reg) { r.editAuthData = func(b []byte) []byte { return b[:36] } }, "too short"},
		{"credential id cut short", "none", func(r *reg) { r.editAuthData = func(b []byte) []byte { return b[:37+18+10] } }, "attested credential data is truncated"},
		{"credential id of 15 bytes", "none", func(r *reg) { r.id = credID[:15] }, "credential id length out of range"},
		{"credential id of 1024 bytes", "none", func(r *reg) { r.id = make([]byte, 1024) }, "credential id length out of range"},

		// Credential public key.
		{"key is not a map", "none", cose([]byte{0x01}), "public key is not a map"},
		{"key is missing", "none", cose(nil), "credential public key"},
		{"key is too large", "none", cose(rsaCOSE(make([]byte, 2048), e)), "public key is too large"},
		{"duplicate label", "none", cose(wt.CBOR(cmap(1, 2, 3, -7, -1, 1, -2, x, -2, x))), "duplicate map key"},
		{"indefinite-length key", "none", cose([]byte{0xbf, 0x01, 0x02, 0xff}), "indefinite length"},
		{"no alg", "none", cose(wt.CBOR(cmap(1, 2, -1, 1, -2, x, -3, y))), "no integer kty or alg"},
		{"text kty", "none", cose(wt.CBOR(cmap(1, "EC2", 3, -7, -1, 1, -2, x, -3, y))), "no integer kty or alg"},
		{"ES384", "none", cose(es384), "unsupported"},
		{"ES256K", "none", cose(wt.CBOR(cmap(1, 2, 3, -47, -1, 8, -2, x, -3, y))), "unsupported"},
		{"PS256", "none", cose(wt.CBOR(cmap(1, 3, 3, -37, -1, n, -2, e))), "unsupported"},
		{"RS1", "none", cose(wt.CBOR(cmap(1, 3, 3, -65535, -1, n, -2, e))), "unsupported"},
		{"symmetric key", "none", cose(wt.CBOR(cmap(1, 4, 3, 5, -1, x))), "unsupported"},
		{"ES256 with an RSA key", "none", cose(wt.CBOR(cmap(1, 3, 3, -7, -1, n, -2, e))), "unsupported"},
		{"EdDSA with an EC2 key", "none", cose(wt.CBOR(cmap(1, 2, 3, -8, -1, 1, -2, x, -3, y))), "unsupported"},
		{"ES256 on P-384", "none", cose(wt.CBOR(cmap(1, 2, 3, -7, -1, 2, -2, x, -3, y))), "curve is not P-256"},
		{"EC point not on the curve", "none", cose(ecPoint(x, flip(y, 31))), "not a valid P-256 point"},
		{"EC point zero", "none", cose(ecPoint(make([]byte, 32), make([]byte, 32))), "not a valid P-256 point"},
		{"EC coordinate above the field", "none", cose(ecPoint(bytes.Repeat([]byte{0xff}, 32), y)), "not a valid P-256 point"},
		{"EC coordinate of 31 bytes", "none", cose(ecPoint(x[:31], y)), "not 32 bytes"},
		{"EC coordinate of 33 bytes", "none", cose(ecPoint(append([]byte{0}, x...), y)), "not 32 bytes"},
		{"compressed EC point", "none", cose(ecPoint(x, true)), "not 32 bytes"},
		{"EC private key", "none", cose(wt.CBOR(cmap(1, 2, 3, -7, -1, 1, -2, x, -3, y, -4, x))), "unexpected or missing parameters"},
		{"EC key without y", "none", cose(wt.CBOR(cmap(1, 2, 3, -7, -1, 1, -2, x))), "unexpected or missing parameters"},
		{"EC key with a text label", "none", cose(wt.CBOR(cmap(1, 2, 3, -7, -1, 1, -2, x, "y", y))), "unexpected or missing parameters"},
		{"EdDSA on X25519", "none", cose(wt.CBOR(cmap(1, 1, 3, -8, -1, 4, -2, x))), "curve is not Ed25519"},
		{"Ed25519 key of 31 bytes", "none", cose(wt.CBOR(cmap(1, 1, 3, -8, -1, 6, -2, x[:31]))), "not 32 bytes"},
		{"Ed25519 key without x", "none", cose(wt.CBOR(cmap(1, 1, 3, -8, -1, 6))), "unexpected or missing parameters"},
		{"RSA 1024 bits", "none", cose(rsaCOSE(small.N.Bytes(), e)), "modulus size"},
		{"RSA 2047 bits", "none", cose(rsaCOSE(append([]byte{0x7f}, n[1:]...), e)), "modulus size"},
		{"RSA 1024 bits with leading zeros", "none", cose(rsaCOSE(append(make([]byte, 128), small.N.Bytes()...), e)), "modulus size"},
		{"RSA 4104 bits", "none", cose(rsaCOSE(append([]byte{1}, append(make([]byte, 511), 1)...), e)), "modulus size"},
		{"RSA even modulus", "none", cose(rsaCOSE(append(bytes.Clone(n[:255]), n[255]&^1), e)), "modulus size"},
		{"RSA exponent 0", "none", cose(rsaCOSE(n, []byte{})), "exponent"},
		{"RSA exponent 1", "none", cose(rsaCOSE(n, []byte{1})), "exponent"},
		{"RSA even exponent", "none", cose(rsaCOSE(n, []byte{1, 0, 0})), "exponent"},
		{"RSA exponent of 2^31+1", "none", cose(rsaCOSE(n, []byte{0x80, 0, 0, 1})), "exponent"},
		{"RSA exponent of 2^64+1", "none", cose(rsaCOSE(n, []byte{1, 0, 0, 0, 0, 0, 0, 0, 1})), "exponent"},
		{"RSA n is an integer", "none", cose(rsaCOSE(5, e)), "not a byte string"},
		{"RSA private key", "none", cose(wt.CBOR(cmap(1, 3, 3, -257, -1, n, -2, e, -3, e))), "unexpected or missing parameters"},

		// Attestation statements.
		{"none with a statement", "none", func(r *reg) { r.stmt = cmap("alg", -7) }, "format none is not empty"},
		{"packed with another alg", "packed", func(r *reg) {
			r.editStmt = func(m wt.Map) wt.Map { m[0].Value = webauthn.AlgRS256; return m }
		}, "does not match the credential"},
		{"packed without sig", "packed", func(r *reg) { r.editStmt = func(m wt.Map) wt.Map { return m[:1] } }, "lacks alg or sig"},
		{"packed without alg", "packed", func(r *reg) { r.editStmt = func(m wt.Map) wt.Map { return m[1:] } }, "lacks alg or sig"},
		{"packed and empty", "packed", func(r *reg) { r.stmt = cmap() }, "lacks alg or sig"},
		{"packed with ecdaaKeyId", "packed", func(r *reg) {
			r.editStmt = func(m wt.Map) wt.Map { return append(m, wt.Pair{Key: "ecdaaKeyId", Value: []byte{1}}) }
		}, "unexpected member"},
		{"packed with an empty sig", "packed", func(r *reg) {
			r.editStmt = func(m wt.Map) wt.Map { m[1].Value = []byte{}; return m }
		}, "packed attestation signature is invalid"},
		{"packed with a bad sig", "packed", func(r *reg) {
			r.editStmt = func(m wt.Map) wt.Map {
				sig, _ := m[1].Value.([]byte)
				m[1].Value = flip(sig, len(sig)-1)
				return m
			}
		}, "packed attestation signature is invalid"},
		{"packed with tampered authData", "packed", func(r *reg) { r.editAuthData = func(b []byte) []byte { return flip(b, 36) } },
			"packed attestation signature is invalid"},
		{"packed with tampered client data", "packed", func(r *reg) { r.editCDJ = func(b []byte) []byte { return append(b, ' ') } },
			"packed attestation signature is invalid"},
		{"packed with empty x5c", "packed", func(r *reg) {
			r.editStmt = func(m wt.Map) wt.Map { return append(m, wt.Pair{Key: "x5c", Value: []any{}}) }
		}, "x5c is malformed"},
		{"packed with null x5c", "packed", func(r *reg) {
			r.editStmt = func(m wt.Map) wt.Map { return append(m, wt.Pair{Key: "x5c", Value: nil}) }
		}, "x5c is malformed"},
		{"packed with text in x5c", "packed", func(r *reg) {
			r.editStmt = func(m wt.Map) wt.Map { return append(m, wt.Pair{Key: "x5c", Value: []any{"cert"}}) }
		}, "x5c is malformed"},
		{"packed with nine certificates", "packed", func(r *reg) {
			r.editStmt = func(m wt.Map) wt.Map {
				return append(m, wt.Pair{Key: "x5c", Value: slices.Repeat([]any{[]byte{1}}, 9)})
			}
		}, "x5c is malformed"},
		{"packed with a garbage certificate", "packed", func(r *reg) {
			r.editStmt = func(m wt.Map) wt.Map { return append(m, wt.Pair{Key: "x5c", Value: []any{[]byte{0x30, 0}}}) }
		}, "certificate does not parse"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newReg(t, c.format)
			c.change(r)
			cred, err := rp.VerifyRegistration(r.response(t), r.expected)
			if cred != nil {
				t.Fatal("a refused registration returned a credential")
			}
			refused(t, err, c.want)
		})
	}
	for _, c := range clientDataCases {
		t.Run("client data/"+c.name, func(t *testing.T) {
			r := newReg(t, "none")
			r.cdj = clientDataFor("webauthn.create", c.json)
			_, err := rp.VerifyRegistration(r.response(t), challenge)
			refused(t, err, c.want)
		})
	}
	_, err = rp.VerifyRegistration(nil, challenge)
	refused(t, err, "missing")
	_, err = rp.VerifyRegistration(&webauthn.RegistrationResponse{}, challenge)
	refused(t, err, "type is not public-key")
	honest := newReg(t, "none").response(t)
	for _, bad := range []webauthn.RelyingParty{{}, {ID: rpID}, {Origins: []string{origin}}} {
		_, err = bad.VerifyRegistration(honest, challenge)
		refused(t, err, "relying party")
	}
}

func TestRegistrationAccepted(t *testing.T) {
	for _, c := range []struct {
		name, format string
		change       func(*reg)
		check        func(*webauthn.Credential) bool
	}{
		{"extensions", "packed", func(r *reg) { r.flags |= wt.FlagED; r.ext = wt.CBOR(cmap("credProtect", 2, "hmac-secret", true)) },
			func(c *webauthn.Credential) bool { return c.UserVerified }},
		{"no user verification", "none", func(r *reg) { r.flags &^= wt.FlagUV },
			func(c *webauthn.Credential) bool { return !c.UserVerified }},
		{"backup eligible", "none", func(r *reg) { r.flags |= wt.FlagBE },
			func(c *webauthn.Credential) bool { return c.BackupEligible && !c.BackedUp }},
		{"backed up", "none", func(r *reg) { r.flags |= wt.FlagBE | wt.FlagBS },
			func(c *webauthn.Credential) bool { return c.BackupEligible && c.BackedUp }},
		// Formats that are not verified are accepted like "none", whatever their statement says.
		{"tpm", "tpm", func(r *reg) { r.stmt = cmap("ver", "2.0", "sig", []byte("not checked")) }, nil},
		{"apple", "apple", func(r *reg) { r.stmt = cmap("x5c", []any{[]byte("not checked")}) }, nil},
		{"android-key", "android-key", func(r *reg) { r.stmt = cmap() }, nil},
		{"unknown format", "future-format", func(r *reg) { r.stmt = cmap("x", 1) }, nil},
		{"token binding supported but not used", "none", func(r *reg) {
			r.cdj = rawClientData(`{"type":"webauthn.create","challenge":"CHALLENGE","origin":"https://pay.example.com","tokenBinding":{"status":"supported"}}`)
		}, nil},
		{"unknown client data members", "none", func(r *reg) {
			r.cdj = rawClientData(`{"x":{"y":[1]},"origin":"https://pay.example.com","challenge":"CHALLENGE","type":"webauthn.create","crossOrigin":null}`)
		}, nil},
		{"standard base64 with padding", "packed", func(r *reg) {
			r.edit = func(x *webauthn.RegistrationResponse) {
				for _, s := range []*string{&x.ID, &x.RawID, &x.Response.ClientDataJSON, &x.Response.AttestationObject} {
					*s = base64.StdEncoding.EncodeToString(mustB64(t, *s))
				}
			}
		}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newReg(t, c.format)
			c.change(r)
			cred, err := rp.VerifyRegistration(r.response(t), challenge)
			if err != nil {
				t.Fatal(err)
			}
			if c.check != nil && !c.check(cred) {
				t.Fatalf("credential = %+v", cred)
			}
		})
	}
	for _, n := range []int{16, 1023} {
		a := wt.NewWithKey(webauthn.AlgES256, keys()[webauthn.AlgES256], bytes.Repeat([]byte{7}, n))
		resp, err := a.Register(rpID, origin, challenge)
		if err != nil {
			t.Fatal(err)
		}
		if cred, err := rp.VerifyRegistration(resp, challenge); err != nil || len(cred.ID) != n {
			t.Fatalf("credential id of %d bytes: %v", n, err)
		}
	}
}

// Packed attestation with a certificate: the leaf key must verify the signature with the stated
// algorithm, and the certificate's AAGUID extension must match. The issuer is not checked.
func TestPackedCertificate(t *testing.T) {
	aaguidExt := func(id []byte, critical bool) []pkix.Extension {
		v, err := asn1.Marshal(id)
		if err != nil {
			t.Fatal(err)
		}
		return []pkix.Extension{{Id: asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 45724, 1, 1, 4}, Critical: critical, Value: v}}
	}
	cert := func(key crypto.Signer, ext []pkix.Extension) []byte {
		der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(1), ExtraExtensions: ext},
			&x509.Certificate{SerialNumber: big.NewInt(1)}, key.Public(), key)
		if err != nil {
			t.Fatal(err)
		}
		return der
	}
	newKey := func(alg int) crypto.Signer {
		if alg == webauthn.AlgRS256 {
			return keys()[alg] // the credentials of this test use the ES256 key
		}
		a, err := wt.New(alg)
		if err != nil {
			t.Fatal(err)
		}
		return a.Key
	}
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rsa1024, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	ec, other := newKey(webauthn.AlgES256), newKey(webauthn.AlgES256)
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name         string
		signer, leaf crypto.Signer
		alg          int
		ext          []pkix.Extension
		want         string // "" accepts
	}{
		{"ES256", ec, ec, webauthn.AlgES256, nil, ""},
		{"EdDSA", ed, ed, webauthn.AlgEdDSA, nil, ""},
		{"RS256", newKey(webauthn.AlgRS256), newKey(webauthn.AlgRS256), webauthn.AlgRS256, nil, ""},
		{"matching AAGUID", ec, ec, webauthn.AlgES256, aaguidExt(aaguid, false), ""},
		{"other AAGUID", ec, ec, webauthn.AlgES256, aaguidExt(make([]byte, 16), false), "AAGUID does not match"},
		{"critical AAGUID", ec, ec, webauthn.AlgES256, aaguidExt(aaguid, true), "AAGUID does not match"},
		{"signed by another key", other, ec, webauthn.AlgES256, nil, "packed attestation signature is invalid"},
		{"signed by the credential key", keys()[webauthn.AlgES256], ec, webauthn.AlgES256, nil, "packed attestation signature is invalid"},
		{"alg of another key type", ec, ec, webauthn.AlgEdDSA, nil, "does not match the certificate key"},
		{"unsupported alg", ec, ec, -35, nil, "does not match the certificate key"},
		{"P-384 certificate", p384, p384, webauthn.AlgES256, nil, "does not match the certificate key"},
		{"RSA 1024 certificate", rsa1024, rsa1024, webauthn.AlgRS256, nil, "modulus size"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newReg(t, "packed")
			authData := wt.AuthenticatorData(rpID, r.flags, 1, wt.AttestedCredentialData(r.aaguid, r.id, r.cose), nil)
			sig, err := wt.Sign(c.alg, c.signer, authData, r.cdj)
			if err != nil {
				t.Fatal(err)
			}
			r.stmt = cmap("alg", c.alg, "sig", sig, "x5c", []any{cert(c.leaf, c.ext), []byte("intermediate, not read")})
			_, err = rp.VerifyRegistration(r.response(t), challenge)
			if c.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			refused(t, err, c.want)
		})
	}
}

// ------------------------------------------------------------------ assertions

func TestAssertionRefused(t *testing.T) {
	type assertion struct {
		rpID         string
		cdj          []byte
		flags        byte
		tail         []byte                // after the fixed part
		editAuthData func(b []byte) []byte // after signing
		editCDJ      func(b []byte) []byte // after signing
		editSig      func(b []byte) []byte
		edit         func(r *webauthn.AssertionResponse)
		expected     []byte
		key          []byte
	}
	edit := func(f func(r *webauthn.AssertionResponse)) func(*assertion) {
		return func(a *assertion) { a.edit = f }
	}
	run := func(t *testing.T, alg int, change func(*assertion)) error {
		a := &assertion{rpID: rpID, cdj: wt.ClientDataJSON("webauthn.get", challenge, origin), flags: wt.FlagUP, expected: challenge, key: coseKey(t, alg)}
		change(a)
		authData, cdj := wt.AuthenticatorData(a.rpID, a.flags, 5, a.tail, nil), a.cdj
		sig := sign(t, alg, authData, cdj)
		if a.editAuthData != nil {
			authData = a.editAuthData(authData)
		}
		if a.editCDJ != nil {
			cdj = a.editCDJ(cdj)
		}
		if a.editSig != nil {
			sig = a.editSig(sig)
		}
		resp := wt.AssertionResponse(credID, cdj, authData, sig, nil)
		if a.edit != nil {
			a.edit(resp)
		}
		parsed, err := webauthn.ParseAssertion(resp)
		if err != nil {
			if parsed != nil {
				t.Fatal("a refused response returned an assertion")
			}
			return err
		}
		res, err := rp.VerifyAssertion(parsed, a.expected, a.key, 4)
		if err != nil && res != nil {
			t.Fatal("a refused assertion returned a result")
		}
		return err
	}
	attested := wt.AttestedCredentialData(aaguid, credID, coseKey(t, webauthn.AlgES256))
	extMap := wt.CBOR(cmap("uvm", []any{}))

	for name, alg := range algorithms {
		t.Run(name, func(t *testing.T) {
			if err := run(t, alg, func(*assertion) {}); err != nil {
				t.Fatal(err)
			}
			for _, c := range []struct {
				name   string
				change func(*assertion)
			}{
				{"bad signature", func(a *assertion) { a.editSig = func(b []byte) []byte { return flip(b, len(b)-1) } }},
				{"truncated signature", func(a *assertion) { a.editSig = func(b []byte) []byte { return b[:len(b)-1] } }},
				{"extended signature", func(a *assertion) { a.editSig = func(b []byte) []byte { return append(b[:len(b):len(b)], 0) } }},
				{"one-byte signature", func(a *assertion) { a.editSig = func([]byte) []byte { return []byte{0} } }},
				{"tampered counter", func(a *assertion) { a.editAuthData = func(b []byte) []byte { return flip(b, 36) } }},
				{"tampered UV flag", func(a *assertion) {
					a.editAuthData = func(b []byte) []byte { b = bytes.Clone(b); b[32] |= wt.FlagUV; return b }
				}},
				{"tampered client data", func(a *assertion) { a.editCDJ = func(b []byte) []byte { return append(b, ' ') } }},
			} {
				t.Run(c.name, func(t *testing.T) { refused(t, run(t, alg, c.change), "signature is") })
			}
		})
	}

	for _, c := range []struct {
		name   string
		change func(*assertion)
		want   string
	}{
		{"registration type", func(a *assertion) { a.cdj = wt.ClientDataJSON("webauthn.create", challenge, origin) }, "type is not webauthn.get"},
		{"other expected challenge", func(a *assertion) { a.expected = seq(0) }, "challenge does not match"},
		{"empty expected challenge", func(a *assertion) { a.expected = nil }, "expected challenge is too short"},
		{"id differs from rawId", edit(func(r *webauthn.AssertionResponse) { r.ID = wt.B64(flip(credID, 0)) }), "id and rawId differ"},
		{"wrong credential type", edit(func(r *webauthn.AssertionResponse) { r.Type = "" }), "type is not public-key"},
		{"missing client data", edit(func(r *webauthn.AssertionResponse) { r.Response.ClientDataJSON = "" }), "clientDataJSON is missing"},
		{"missing authenticator data", edit(func(r *webauthn.AssertionResponse) { r.Response.AuthenticatorData = "" }), "authenticatorData is missing"},
		{"missing signature", edit(func(r *webauthn.AssertionResponse) { r.Response.Signature = "" }), "signature is missing"},
		{"oversized authenticator data", func(a *assertion) { a.tail = make([]byte, 16<<10) }, "authenticatorData is not valid base64url or is too long"},
		{"oversized signature", func(a *assertion) { a.editSig = func([]byte) []byte { return make([]byte, 513) } }, "signature is not valid base64url or is too long"},
		{"oversized user handle", edit(func(r *webauthn.AssertionResponse) { r.Response.UserHandle = wt.B64(make([]byte, 65)) }), "userHandle is not valid base64url or is too long"},
		{"short authenticator data", func(a *assertion) { a.editAuthData = func(b []byte) []byte { return b[:36] } }, "too short"},
		{"other rp id", func(a *assertion) { a.rpID = "evil.example" }, "rpIdHash"},
		{"no user presence", func(a *assertion) { a.flags = wt.FlagUV }, "user presence"},
		{"attested credential data", func(a *assertion) { a.flags |= wt.FlagAT; a.tail = attested }, "attested credential data in an assertion"},
		{"AT flag alone", func(a *assertion) { a.flags |= wt.FlagAT }, "attested credential data in an assertion"},
		{"trailing bytes", func(a *assertion) { a.tail = []byte{0} }, "trailing bytes"},
		{"extensions without ED", func(a *assertion) { a.tail = extMap }, "trailing bytes"},
		{"ED without extensions", func(a *assertion) { a.flags |= wt.FlagED }, "extension outputs"},
		{"backed up but not eligible", func(a *assertion) { a.flags |= wt.FlagBS }, "backup state"},
		{"another credential's key", func(a *assertion) { a.key = coseKey(t, webauthn.AlgEdDSA) }, "signature is invalid"},
		{"no stored key", func(a *assertion) { a.key = nil }, "public key is missing"},
		{"stored key with trailing bytes", func(a *assertion) { a.key = append(bytes.Clone(a.key), 0) }, "trailing bytes"},
	} {
		t.Run(c.name, func(t *testing.T) { refused(t, run(t, webauthn.AlgES256, c.change), c.want) })
	}
	for _, c := range clientDataCases {
		t.Run("client data/"+c.name, func(t *testing.T) {
			refused(t, run(t, webauthn.AlgES256, func(a *assertion) { a.cdj = clientDataFor("webauthn.get", c.json) }), c.want)
		})
	}
	if err := run(t, webauthn.AlgES256, func(a *assertion) { a.flags |= wt.FlagED; a.tail = extMap }); err != nil {
		t.Fatalf("assertion with extension outputs: %v", err)
	}

	_, err := webauthn.ParseAssertion(nil)
	refused(t, err, "missing")
	_, err = rp.VerifyAssertion(nil, challenge, coseKey(t, webauthn.AlgES256), 0)
	refused(t, err, "not parsed")
	_, err = rp.VerifyAssertion(&webauthn.Assertion{Challenge: challenge}, challenge, coseKey(t, webauthn.AlgES256), 0)
	refused(t, err, "not parsed")
	_, err = webauthn.RelyingParty{}.VerifyAssertion(&webauthn.Assertion{}, challenge, nil, 0)
	refused(t, err, "relying party")
}

// WebAuthn §7.2 step 22.
func TestSignatureCounter(t *testing.T) {
	a := wt.NewWithKey(webauthn.AlgEdDSA, keys()[webauthn.AlgEdDSA], credID)
	a.CounterStep = 0
	verify := func(sent, stored uint32, pub []byte) (*webauthn.AssertionResult, error) {
		a.SignCount = sent
		resp, err := a.Assert(rpID, origin, challenge)
		if err != nil {
			t.Fatal(err)
		}
		as, err := webauthn.ParseAssertion(resp)
		if err != nil {
			t.Fatal(err)
		}
		return rp.VerifyAssertion(as, challenge, pub, stored)
	}
	pub := coseKey(t, webauthn.AlgEdDSA)
	const top = 1<<32 - 1
	for _, c := range []struct {
		sent, stored uint32
		ok           bool
	}{
		{0, 0, true}, {0, 0, true}, {1, 0, true}, {6, 5, true}, {500, 5, true}, {top, top - 1, true},
		{5, 5, false}, {4, 5, false}, {0, 5, false}, {0, 1, false}, {top, top, false}, {0, top, false},
	} {
		res, err := verify(c.sent, c.stored, pub)
		if c.ok {
			if err != nil || res.SignCount != c.sent {
				t.Errorf("counter %d after %d: %+v, %v", c.sent, c.stored, res, err)
			}
			continue
		}
		if res != nil || !errors.Is(err, webauthn.ErrCloned) || !errors.Is(err, webauthn.ErrVerification) {
			t.Errorf("counter %d after %d: %+v, %v; want ErrCloned", c.sent, c.stored, res, err)
		}
	}
	// A forged assertion is a bad signature, not a cloned key: it must not flag the credential.
	other, err := wt.New(webauthn.AlgEdDSA)
	if err != nil {
		t.Fatal(err)
	}
	otherKey, err := wt.COSEKey(webauthn.AlgEdDSA, other.Key.Public())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verify(1, 5, otherKey); !errors.Is(err, webauthn.ErrVerification) || errors.Is(err, webauthn.ErrCloned) {
		t.Errorf("forged assertion with an old counter: %v", err)
	}
}

// ------------------------------------------------------------------ options

func TestOptionsJSON(t *testing.T) {
	check := func(v any, want string) {
		t.Helper()
		got, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
	list := []webauthn.CredentialDescriptor{webauthn.Descriptor([]byte{0xfb, 0xff}, []string{"usb", "x", "nfc"}), {ID: "AA"}}
	const creds = `[{"type":"public-key","id":"-_8","transports":["usb","nfc"]},{"type":"public-key","id":"AA"}]`
	u := webauthn.User{Handle: []byte{0xfb, 0xff}, Name: "owner@example.com", DisplayName: "Owner"}
	creation := func(exclude string) string {
		return `{"rp":{"id":"pay.example.com","name":"PayMesh"},"user":{"id":"-_8","name":"owner@example.com","displayName":"Owner"},` +
			`"challenge":"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8",` +
			`"pubKeyCredParams":[{"type":"public-key","alg":-7},{"type":"public-key","alg":-8},{"type":"public-key","alg":-257}],` +
			`"timeout":300000,"excludeCredentials":` + exclude + `,` +
			`"authenticatorSelection":{"residentKey":"discouraged","requireResidentKey":false,"userVerification":"preferred"},"attestation":"none"}`
	}
	request := func(allow string) string {
		return `{"challenge":"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8","timeout":300000,"rpId":"pay.example.com","allowCredentials":` + allow + `,"userVerification":"preferred"}`
	}
	check(rp.CreationOptions(seq(0), u, list), creation(creds))
	check(rp.CreationOptions(seq(0), u, nil), creation(`[]`)) // never null
	check(rp.RequestOptions(seq(0), list), request(creds))
	check(rp.RequestOptions(seq(0), nil), request(`[]`))
	if list[1].Type != "" {
		t.Error("the caller's descriptors were changed")
	}
}

func TestRandomValues(t *testing.T) {
	if a, b := webauthn.NewChallenge(), webauthn.NewChallenge(); len(a) != 32 || len(b) != 32 || bytes.Equal(a, b) {
		t.Errorf("challenges %x %x", a, b)
	}
	if a, b := webauthn.NewUserHandle(), webauthn.NewUserHandle(); len(a) != 64 || len(b) != 64 || bytes.Equal(a, b) {
		t.Errorf("user handles %x %x", a, b)
	}
}
