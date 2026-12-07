package webauthn

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"
)

// Input limits. Every decoded member is bounded before it is parsed; values are generous next to
// what browsers and authenticators send.
const (
	// maxClientDataJSON bounds clientDataJSON. Browsers send about 150 to 300 bytes.
	maxClientDataJSON = 4 << 10
	// maxAttestationObject bounds the attestation object (maxCBORSize); a few KB with a
	// certificate chain.
	maxAttestationObject = maxCBORSize
	// maxAuthenticatorData bounds assertion authenticator data: 37 bytes plus extension outputs.
	maxAuthenticatorData = 16 << 10
	// maxSignature bounds a signature: an RS256 signature with the largest accepted modulus
	// (maxRSABits) is 512 bytes; ES256 DER signatures are at most 72 and EdDSA 64.
	maxSignature = maxRSABits / 8
	// minCredentialID and maxCredentialID bound credential ids (WebAuthn §7.1 step 25
	// allows at most 1023 bytes; authenticators use at least 16).
	minCredentialID = 16
	maxCredentialID = 1023
	// maxUserHandle is the largest user handle (WebAuthn §5.4.3).
	maxUserHandle = 64
	// minChallenge is the shortest expected challenge VerifyRegistration and VerifyAssertion
	// accept (WebAuthn §13.4.3), so an empty or missing challenge can never match.
	minChallenge = 16
	// maxChallenge bounds the challenge in clientDataJSON.
	maxChallenge = 1024
	// maxTransports bounds the transports kept from a registration response.
	maxTransports = 8
)

// decodeBase64 decodes a binary member sent by the browser: base64url or standard base64, with
// or without padding, and nothing else (no whitespace or line breaks, which encoding/base64
// would skip, and no mix of the two alphabets). Bits past the last byte must be zero, so every
// byte string has exactly one accepted unpadded spelling per alphabet. The decoded value must
// not exceed maxLen bytes.
func decodeBase64(s string, maxLen int) ([]byte, bool) {
	if len(s) > base64.StdEncoding.EncodedLen(maxLen) {
		return nil, false
	}
	trimmed := strings.TrimRight(s, "=")
	if pad := len(s) - len(trimmed); pad > 0 && (pad > 2 || len(s)%4 != 0) {
		return nil, false
	}
	urlAlphabet, stdAlphabet := false, false
	for i := 0; i < len(trimmed); i++ {
		switch c := trimmed[i]; {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9':
		case c == '-' || c == '_':
			urlAlphabet = true
		case c == '+' || c == '/':
			stdAlphabet = true
		default:
			return nil, false
		}
	}
	if urlAlphabet && stdAlphabet {
		return nil, false
	}
	enc := base64.RawURLEncoding
	if stdAlphabet {
		enc = base64.RawStdEncoding
	}
	b, err := enc.Strict().DecodeString(trimmed)
	if err != nil || len(b) > maxLen {
		return nil, false
	}
	return b, true
}

// decodeMember decodes a required (or, with optional, possibly empty) binary member.
func decodeMember(name, s string, maxLen int, optional bool) ([]byte, error) {
	if s == "" {
		if optional {
			return nil, nil
		}
		return nil, fail(name + " is missing")
	}
	b, ok := decodeBase64(s, maxLen)
	if !ok {
		return nil, fail(name + " is not valid base64url or is too long")
	}
	return b, nil
}

// decodeCredentialID decodes id and rawId and checks that they name the same credential.
func decodeCredentialID(id, rawID, typ string) ([]byte, error) {
	if typ != "public-key" {
		return nil, fail("credential type is not public-key")
	}
	raw, err := decodeMember("rawId", rawID, maxCredentialID, false)
	if err != nil {
		return nil, err
	}
	idBytes, err := decodeMember("id", id, maxCredentialID, false)
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare(raw, idBytes) != 1 {
		return nil, fail("id and rawId differ")
	}
	if len(raw) < minCredentialID {
		return nil, fail("credential id length out of range")
	}
	return raw, nil
}

// clientData is the parsed CollectedClientData (WebAuthn §5.8.1).
type clientData struct {
	raw          []byte
	typ          string
	challenge    []byte
	origin       string
	crossOrigin  bool
	topOrigin    bool // topOrigin member present
	tokenBinding bool // tokenBinding.status is "present"
}

// parseClientData parses clientDataJSON. Member names match exactly (encoding/json alone would
// match them case-insensitively); other members are ignored, because browsers may add
// some (WebAuthn §5.8.1.3).
func parseClientData(raw []byte) (*clientData, error) {
	if len(raw) == 0 || len(raw) > maxClientDataJSON {
		return nil, fail("clientDataJSON is missing or too long")
	}
	if !utf8.Valid(raw) {
		return nil, fail("clientDataJSON is not valid UTF-8")
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return nil, fail("clientDataJSON is not a JSON object")
	}
	cd := &clientData{raw: raw}
	var challenge string
	for _, f := range []struct {
		name string
		dst  *string
	}{{"type", &cd.typ}, {"challenge", &challenge}, {"origin", &cd.origin}} {
		v, ok := m[f.name]
		if !ok || json.Unmarshal(v, f.dst) != nil || *f.dst == "" {
			return nil, fail("clientDataJSON member " + f.name + " is missing or not a string")
		}
	}
	if len(challenge) > base64.RawURLEncoding.EncodedLen(maxChallenge) {
		return nil, fail("clientDataJSON challenge is too long")
	}
	// Browsers write the challenge as base64url without padding (WebAuthn §5.8.1).
	c, err := base64.RawURLEncoding.Strict().DecodeString(challenge)
	if err != nil || len(c) == 0 {
		return nil, fail("clientDataJSON challenge is not base64url")
	}
	cd.challenge = c
	if v, ok := m["crossOrigin"]; ok {
		var b *bool
		if json.Unmarshal(v, &b) != nil {
			return nil, fail("clientDataJSON crossOrigin is not a boolean")
		}
		cd.crossOrigin = b != nil && *b
	}
	_, cd.topOrigin = m["topOrigin"]
	if v, ok := m["tokenBinding"]; ok {
		var tb struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(v, &tb) != nil {
			return nil, fail("clientDataJSON tokenBinding is malformed")
		}
		cd.tokenBinding = tb.Status == "present"
	}
	return cd, nil
}

// checkClientData runs the client data steps shared by registration (§7.1 steps 7 to 11) and
// authentication (§7.2 steps 10 to 14).
func (rp RelyingParty) checkClientData(cd *clientData, wantType string, challenge []byte) error {
	if cd.typ != wantType {
		return fail("clientDataJSON type is not " + wantType)
	}
	if len(challenge) < minChallenge {
		return fail("expected challenge is too short")
	}
	if subtle.ConstantTimeCompare(cd.challenge, challenge) != 1 {
		return fail("challenge does not match")
	}
	if !slices.Contains(rp.Origins, cd.origin) {
		return fail("origin is not allowed")
	}
	// PayMesh never runs a ceremony inside a cross-origin iframe; topOrigin is only sent for one.
	if cd.crossOrigin || cd.topOrigin {
		return fail("cross-origin ceremonies are not allowed")
	}
	// Token binding cannot be checked (the server does not see a TLS token binding id), so a
	// client that says it used one is refused rather than trusted.
	if cd.tokenBinding {
		return fail("token binding is not supported")
	}
	return nil
}

var knownTransports = map[string]bool{
	"usb": true, "nfc": true, "ble": true, "smart-card": true, "hybrid": true, "internal": true,
}

// filterTransports keeps the known AuthenticatorTransport values, once each, at most
// maxTransports. The result is never nil.
func filterTransports(in []string) []string {
	out := []string{}
	for _, t := range in {
		if len(out) == maxTransports {
			break
		}
		if knownTransports[t] && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}
