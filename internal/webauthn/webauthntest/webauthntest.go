// Package webauthntest is a software WebAuthn authenticator for tests. Register, RegisterPacked
// and Assert build complete, correctly signed browser responses (ES256, EdDSA or RS256) that
// internal/webauthn accepts; the lower-level functions (ClientDataJSON, AuthenticatorData,
// AttestationObject, Sign, CBOR) let tests build malformed or tampered ones. Keys live in
// memory: it is not an authenticator for anything but tests.
package webauthntest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"

	"github.com/paymesh/paymesh/internal/webauthn"
)

// Authenticator data flags (WebAuthn §6.1).
const (
	FlagUP = 0x01
	FlagUV = 0x04
	FlagBE = 0x08
	FlagBS = 0x10
	FlagAT = 0x40
	FlagED = 0x80
)

// Authenticator is one credential on a software authenticator.
type Authenticator struct {
	Algorithm    int
	CredentialID []byte
	AAGUID       []byte // 16 bytes
	UserHandle   []byte // returned in assertions when not empty
	SignCount    uint32 // counter of the last response
	CounterStep  uint32 // added to SignCount before each response; 0 keeps the counter at zero, like most passkeys
	Flags        byte   // set in every response besides FlagUP (FlagUV, FlagBE, FlagBS)
	Transports   []string
	Key          crypto.Signer
}

// New returns an authenticator with a fresh key for alg (webauthn.AlgES256, AlgEdDSA or
// AlgRS256), a random 32-byte credential id, user verification and a counter that steps by one.
func New(alg int) (*Authenticator, error) {
	var key crypto.Signer
	var err error
	switch alg {
	case webauthn.AlgES256:
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case webauthn.AlgEdDSA:
		_, key, err = ed25519.GenerateKey(rand.Reader)
	case webauthn.AlgRS256:
		key, err = rsa.GenerateKey(rand.Reader, 2048)
	default:
		err = fmt.Errorf("webauthntest: unsupported algorithm %d", alg)
	}
	if err != nil {
		return nil, err
	}
	id := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	return NewWithKey(alg, key, id), nil
}

// NewWithKey returns an authenticator that uses the given key and credential id.
func NewWithKey(alg int, key crypto.Signer, credentialID []byte) *Authenticator {
	return &Authenticator{
		Algorithm:    alg,
		CredentialID: credentialID,
		AAGUID:       []byte("paymesh-test-key")[:16],
		CounterStep:  1,
		Flags:        FlagUV,
		Transports:   []string{"usb"},
		Key:          key,
	}
}

// Register answers a registration request with attestation format "none".
func (a *Authenticator) Register(rpID, origin string, challenge []byte) (*webauthn.RegistrationResponse, error) {
	return a.register("none", rpID, origin, challenge)
}

// RegisterPacked answers a registration request with packed self attestation.
func (a *Authenticator) RegisterPacked(rpID, origin string, challenge []byte) (*webauthn.RegistrationResponse, error) {
	return a.register("packed", rpID, origin, challenge)
}

func (a *Authenticator) register(format, rpID, origin string, challenge []byte) (*webauthn.RegistrationResponse, error) {
	cosekey, err := COSEKey(a.Algorithm, a.Key.Public())
	if err != nil {
		return nil, err
	}
	a.SignCount += a.CounterStep
	authData := AuthenticatorData(rpID, FlagUP|FlagAT|a.Flags, a.SignCount,
		AttestedCredentialData(a.AAGUID, a.CredentialID, cosekey), nil)
	cdj := ClientDataJSON("webauthn.create", challenge, origin)
	stmt := Map{}
	if format == "packed" {
		sig, err := Sign(a.Algorithm, a.Key, authData, cdj)
		if err != nil {
			return nil, err
		}
		stmt = Map{{"alg", a.Algorithm}, {"sig", sig}}
	}
	return RegistrationResponse(a.CredentialID, cdj, AttestationObject(format, stmt, authData), a.Transports), nil
}

// Assert answers an authentication request.
func (a *Authenticator) Assert(rpID, origin string, challenge []byte) (*webauthn.AssertionResponse, error) {
	a.SignCount += a.CounterStep
	authData := AuthenticatorData(rpID, FlagUP|a.Flags, a.SignCount, nil, nil)
	cdj := ClientDataJSON("webauthn.get", challenge, origin)
	sig, err := Sign(a.Algorithm, a.Key, authData, cdj)
	if err != nil {
		return nil, err
	}
	return AssertionResponse(a.CredentialID, cdj, authData, sig, a.UserHandle), nil
}

// ClientDataJSON returns client data as Chrome serialises it for a same-origin ceremony.
func ClientDataJSON(typ string, challenge []byte, origin string) []byte {
	quote := func(s string) string {
		b, _ := json.Marshal(s) // a string always marshals
		return string(b)
	}
	return []byte(`{"type":` + quote(typ) + `,"challenge":` + quote(B64(challenge)) + `,"origin":` + quote(origin) + `,"crossOrigin":false}`)
}

// AuthenticatorData returns authenticator data. attested and extensions are appended as given:
// set the matching flags (or not, to build inconsistent data).
func AuthenticatorData(rpID string, flags byte, signCount uint32, attested, extensions []byte) []byte {
	h := sha256.Sum256([]byte(rpID))
	b := append([]byte{}, h[:]...)
	b = append(b, flags)
	b = binary.BigEndian.AppendUint32(b, signCount)
	b = append(b, attested...)
	return append(b, extensions...)
}

// AttestedCredentialData returns aaguid || credentialIdLength || credentialId || coseKey.
func AttestedCredentialData(aaguid, credentialID, coseKey []byte) []byte {
	b := append([]byte{}, aaguid...)
	b = binary.BigEndian.AppendUint16(b, uint16(len(credentialID)))
	b = append(b, credentialID...)
	return append(b, coseKey...)
}

// AttestationObject returns the CBOR attestation object. stmt is usually a Map.
func AttestationObject(format string, stmt any, authData []byte) []byte {
	return CBOR(Map{{"fmt", format}, {"attStmt", stmt}, {"authData", authData}})
}

// RegistrationResponse wraps the parts of a registration in the browser's JSON form.
func RegistrationResponse(credentialID, clientDataJSON, attestationObject []byte, transports []string) *webauthn.RegistrationResponse {
	r := &webauthn.RegistrationResponse{ID: B64(credentialID), RawID: B64(credentialID), Type: "public-key", AuthenticatorAttachment: "cross-platform"}
	r.Response.ClientDataJSON = B64(clientDataJSON)
	r.Response.AttestationObject = B64(attestationObject)
	r.Response.Transports = transports
	return r
}

// AssertionResponse wraps the parts of an assertion in the browser's JSON form.
func AssertionResponse(credentialID, clientDataJSON, authData, sig, userHandle []byte) *webauthn.AssertionResponse {
	r := &webauthn.AssertionResponse{ID: B64(credentialID), RawID: B64(credentialID), Type: "public-key", AuthenticatorAttachment: "cross-platform"}
	r.Response.ClientDataJSON = B64(clientDataJSON)
	r.Response.AuthenticatorData = B64(authData)
	r.Response.Signature = B64(sig)
	r.Response.UserHandle = B64(userHandle)
	return r
}

// Sign signs authData || SHA-256(clientDataJSON) with key, as authenticators do.
func Sign(alg int, key crypto.Signer, authData, clientDataJSON []byte) ([]byte, error) {
	h := sha256.Sum256(clientDataJSON)
	msg := append(append([]byte{}, authData...), h[:]...)
	digest := sha256.Sum256(msg)
	switch k := key.(type) {
	case *ecdsa.PrivateKey:
		return ecdsa.SignASN1(rand.Reader, k, digest[:])
	case ed25519.PrivateKey:
		return ed25519.Sign(k, msg), nil
	case *rsa.PrivateKey:
		return rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, digest[:])
	}
	return nil, errors.New("webauthntest: unsupported key")
}

// COSEKey returns the COSE_Key encoding of pub for alg.
func COSEKey(alg int, pub crypto.PublicKey) ([]byte, error) {
	switch p := pub.(type) {
	case *ecdsa.PublicKey:
		b, err := p.Bytes()
		if err != nil {
			return nil, err
		}
		size := (len(b) - 1) / 2
		return CBOR(Map{{1, 2}, {3, alg}, {-1, coseCurve(p.Curve)}, {-2, b[1 : 1+size]}, {-3, b[1+size:]}}), nil
	case ed25519.PublicKey:
		return CBOR(Map{{1, 1}, {3, alg}, {-1, 6}, {-2, []byte(p)}}), nil
	case *rsa.PublicKey:
		return CBOR(Map{{1, 3}, {3, alg}, {-1, p.N.Bytes()}, {-2, big.NewInt(int64(p.E)).Bytes()}}), nil
	}
	return nil, errors.New("webauthntest: unsupported public key")
}

func coseCurve(c elliptic.Curve) int {
	switch c {
	case elliptic.P256():
		return 1
	case elliptic.P384():
		return 2
	case elliptic.P521():
		return 3
	}
	return 0
}

// B64 is base64url without padding, the encoding of binary members in browser JSON.
func B64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
