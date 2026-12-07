package webauthn

import (
	"bytes"
	"crypto/sha256"
	"fmt"
)

// VerifyRegistration verifies a registration ceremony (WebAuthn §7.1) against the challenge the
// server issued for it, and returns the credential to store. The caller must also make sure the
// credential id is not registered yet (step 26; a unique index does it) and must consume the
// challenge whatever the outcome.
func (rp RelyingParty) VerifyRegistration(r *RegistrationResponse, challenge []byte) (*Credential, error) {
	if err := rp.check(); err != nil {
		return nil, err
	}
	if r == nil {
		return nil, fail("registration response is missing")
	}
	rawID, err := decodeCredentialID(r.ID, r.RawID, r.Type)
	if err != nil {
		return nil, err
	}

	// Steps 5 to 11: client data.
	cdj, err := decodeMember("clientDataJSON", r.Response.ClientDataJSON, maxClientDataJSON, false)
	if err != nil {
		return nil, err
	}
	cd, err := parseClientData(cdj)
	if err != nil {
		return nil, err
	}
	if err := rp.checkClientData(cd, "webauthn.create", challenge); err != nil {
		return nil, err
	}
	clientDataHash := sha256.Sum256(cdj) // step 12

	// Steps 13 to 17: attestation object and authenticator data.
	attObj, err := decodeMember("attestationObject", r.Response.AttestationObject, maxAttestationObject, false)
	if err != nil {
		return nil, err
	}
	att, err := parseAttestationObject(attObj)
	if err != nil {
		return nil, err
	}
	ad, err := parseAuthData(att.authData)
	if err != nil {
		return nil, err
	}
	if err := rp.checkRP(ad); err != nil {
		return nil, err
	}
	if ad.flags&flagAT == 0 {
		return nil, fail("attested credential data is missing")
	}

	// Step 20: the credential key uses one of the offered algorithms (parseCOSEKey accepts only
	// those).
	key, err := parseCOSEKey(ad.publicKey)
	if err != nil {
		return nil, err
	}

	// Steps 21 to 24: attestation statement.
	if err := verifyAttestation(att, ad, key, clientDataHash[:]); err != nil {
		return nil, err
	}

	// The authenticator created the credential the browser reports.
	if !bytes.Equal(ad.credentialID, rawID) {
		return nil, fail("credential id in authenticator data differs from rawId")
	}

	return &Credential{
		ID:             rawID,
		PublicKey:      bytes.Clone(ad.publicKey),
		Algorithm:      key.alg,
		SignCount:      ad.signCount,
		AAGUID:         bytes.Clone(ad.aaguid),
		Transports:     filterTransports(r.Response.Transports),
		BackupEligible: ad.flags&flagBE != 0,
		BackedUp:       ad.flags&flagBS != 0,
		UserVerified:   ad.flags&flagUV != 0,
	}, nil
}

// ParseAssertion decodes an assertion response without verifying it, so the caller can look up
// the credential (CredentialID) and the pending challenge (Challenge) before VerifyAssertion.
func ParseAssertion(r *AssertionResponse) (*Assertion, error) {
	if r == nil {
		return nil, fail("assertion response is missing")
	}
	id, err := decodeCredentialID(r.ID, r.RawID, r.Type)
	if err != nil {
		return nil, err
	}
	cdj, err := decodeMember("clientDataJSON", r.Response.ClientDataJSON, maxClientDataJSON, false)
	if err != nil {
		return nil, err
	}
	cd, err := parseClientData(cdj)
	if err != nil {
		return nil, err
	}
	authData, err := decodeMember("authenticatorData", r.Response.AuthenticatorData, maxAuthenticatorData, false)
	if err != nil {
		return nil, err
	}
	if len(authData) < minAuthData {
		return nil, fail("authenticator data is too short")
	}
	sig, err := decodeMember("signature", r.Response.Signature, maxSignature, false)
	if err != nil {
		return nil, err
	}
	userHandle, err := decodeMember("userHandle", r.Response.UserHandle, maxUserHandle, true)
	if err != nil {
		return nil, err
	}
	return &Assertion{
		CredentialID: id,
		Challenge:    bytes.Clone(cd.challenge),
		UserHandle:   userHandle,
		clientData:   cd,
		authData:     authData,
		signature:    sig,
	}, nil
}

// VerifyAssertion verifies an authentication ceremony (WebAuthn §7.2) with the challenge the
// server issued, the stored COSE public key (Credential.PublicKey) and the stored signature
// counter. The caller must have checked that a.CredentialID belongs to the account (it was in
// allowCredentials), must compare a.UserHandle with the account's handle when it is not empty,
// must consume the challenge whatever the outcome, and must store AssertionResult.SignCount.
//
// Counter (step 22): when the new or the stored counter is non-zero, the new one must be larger,
// or the error wraps ErrCloned. Two zero counters (most passkeys never count) are accepted.
func (rp RelyingParty) VerifyAssertion(a *Assertion, challenge, publicKey []byte, storedCount uint32) (*AssertionResult, error) {
	if err := rp.check(); err != nil {
		return nil, err
	}
	if a == nil || a.clientData == nil {
		return nil, fail("assertion was not parsed")
	}
	// Steps 8 to 14: client data.
	if err := rp.checkClientData(a.clientData, "webauthn.get", challenge); err != nil {
		return nil, err
	}
	// Steps 15 to 18: authenticator data. An assertion never carries attested credential data.
	if len(a.authData) >= minAuthData && a.authData[32]&flagAT != 0 {
		return nil, fail("attested credential data in an assertion")
	}
	ad, err := parseAuthData(a.authData)
	if err != nil {
		return nil, err
	}
	if err := rp.checkRP(ad); err != nil {
		return nil, err
	}

	// Steps 20 and 21: signature over authenticatorData || SHA-256(clientDataJSON).
	key, err := parseCOSEKey(publicKey)
	if err != nil {
		return nil, err
	}
	clientDataHash := sha256.Sum256(a.clientData.raw)
	signed := make([]byte, 0, len(a.authData)+len(clientDataHash))
	signed = append(signed, a.authData...)
	signed = append(signed, clientDataHash[:]...)
	if err := key.verify(signed, a.signature); err != nil {
		return nil, err
	}

	// Step 22: signature counter, checked only once the signature is known to be genuine.
	if (ad.signCount != 0 || storedCount != 0) && ad.signCount <= storedCount {
		return nil, fmt.Errorf("%w (stored %d, received %d)", ErrCloned, storedCount, ad.signCount)
	}
	return &AssertionResult{
		SignCount:      ad.signCount,
		UserVerified:   ad.flags&flagUV != 0,
		BackedUp:       ad.flags&flagBS != 0,
		BackupEligible: ad.flags&flagBE != 0,
	}, nil
}
