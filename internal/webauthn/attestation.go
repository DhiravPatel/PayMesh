package webauthn

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/x509"
	"encoding/asn1"
	"math/big"
)

// maxX5C bounds the certificates in a packed attestation statement (leaf and intermediates).
const maxX5C = 8

// oidFIDOGenCEAAGUID is id-fido-gen-ce-aaguid (WebAuthn §8.2.1).
var oidFIDOGenCEAAGUID = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 45724, 1, 1, 4}

// attestationObject is a decoded attestation object (WebAuthn §6.5.4).
type attestationObject struct {
	format   string
	attStmt  cborMap
	authData []byte
}

// parseAttestationObject decodes the attestation object map. Members other than fmt, attStmt and
// authData are ignored.
func parseAttestationObject(b []byte) (*attestationObject, error) {
	v, err := cborDecode(b)
	if err != nil {
		return nil, failErr("attestation object", err)
	}
	m, ok := v.(cborMap)
	if !ok {
		return nil, fail("attestation object is not a map")
	}
	att := &attestationObject{}
	var okF, okS, okA bool
	att.format, okF = m.text("fmt")
	att.attStmt, okS = m.cmap("attStmt")
	att.authData, okA = m.bytes("authData")
	if !okF || !okS || !okA {
		return nil, fail("attestation object lacks fmt, attStmt or authData")
	}
	if att.format == "" || len(att.format) > 32 {
		return nil, fail("attestation format is invalid")
	}
	return att, nil
}

// verifyAttestation verifies the attestation statement (§7.1 steps 21 to 24).
//
// PayMesh requests attestation "none" and never uses attestation to decide whether to trust an
// authenticator: the credential is trusted on first use, because the person registering it has
// just proved the account password. So:
//   - "none" must carry an empty statement;
//   - "packed" is verified, because browsers may pass self attestation (which identifies
//     nothing) through unchanged even when "none" was requested, and a signature that does not
//     verify means the response was altered. Self attestation is verified with the credential
//     key; with x5c the leaf
//     certificate's key verifies the signature, but the certificate is not chained to any
//     root, because there are no trust anchors to chain to;
//   - every other format (tpm, android-key, android-safetynet, fido-u2f, apple, and formats
//     defined later) is accepted like "none" without reading its statement. Browsers replace
//     them with "none" when "none" was requested, and verifying them would add a large amount
//     of parsing (TPM structures, Android key descriptions) for no trust decision.
func verifyAttestation(att *attestationObject, ad *authData, cred *publicKey, clientDataHash []byte) error {
	switch att.format {
	case "none":
		if len(att.attStmt) != 0 {
			return fail("attestation statement of format none is not empty")
		}
		return nil
	case "packed":
		return verifyPacked(att.attStmt, ad, cred, clientDataHash)
	default:
		return nil
	}
}

// verifyPacked verifies a packed attestation statement (WebAuthn §8.2).
func verifyPacked(stmt cborMap, ad *authData, cred *publicKey, clientDataHash []byte) error {
	for k := range stmt {
		if k != "alg" && k != "sig" && k != "x5c" {
			return fail("packed attestation statement has an unexpected member")
		}
	}
	alg, okA := stmt.int("alg")
	sig, okS := stmt.bytes("sig")
	if !okA || !okS {
		return fail("packed attestation statement lacks alg or sig")
	}
	signed := make([]byte, 0, len(ad.raw)+len(clientDataHash))
	signed = append(signed, ad.raw...)
	signed = append(signed, clientDataHash...)

	x5c, hasX5C := stmt["x5c"]
	if !hasX5C {
		// Self attestation: the credential key signs, with the credential's own algorithm.
		if alg != int64(cred.alg) {
			return fail("packed attestation algorithm does not match the credential")
		}
		if err := cred.verify(signed, sig); err != nil {
			return fail("packed attestation signature is invalid")
		}
		return nil
	}
	chain, ok := x5c.([]any)
	if !ok || len(chain) == 0 || len(chain) > maxX5C {
		return fail("packed attestation x5c is malformed")
	}
	// Only the leaf is read: without trust anchors the rest of the chain proves nothing.
	der, ok := chain[0].([]byte)
	if !ok {
		return fail("packed attestation x5c is malformed")
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return fail("packed attestation certificate does not parse")
	}
	key, err := certKey(leaf, alg)
	if err != nil {
		return err
	}
	if err := key.verify(signed, sig); err != nil {
		return fail("packed attestation signature is invalid")
	}
	// When the certificate names the authenticator model, it must be the one in authData.
	for _, ext := range leaf.Extensions {
		if !ext.Id.Equal(oidFIDOGenCEAAGUID) {
			continue
		}
		var aaguid []byte
		rest, err := asn1.Unmarshal(ext.Value, &aaguid)
		if err != nil || len(rest) != 0 || ext.Critical || !bytes.Equal(aaguid, ad.aaguid) {
			return fail("packed attestation certificate AAGUID does not match")
		}
	}
	return nil
}

// certKey returns the attestation certificate's public key if it suits alg.
func certKey(cert *x509.Certificate, alg int64) (*publicKey, error) {
	switch pub := cert.PublicKey.(type) {
	case *ecdsa.PublicKey:
		if alg == AlgES256 && pub.Curve == elliptic.P256() {
			return &publicKey{alg: AlgES256, ec: pub}, nil
		}
	case ed25519.PublicKey:
		if alg == AlgEdDSA {
			return &publicKey{alg: AlgEdDSA, ed: pub}, nil
		}
	case *rsa.PublicKey:
		if alg == AlgRS256 {
			if _, err := rsaKey(pub.N, big.NewInt(int64(pub.E))); err != nil {
				return nil, err
			}
			return &publicKey{alg: AlgRS256, rsa: pub}, nil
		}
	}
	return nil, fail("packed attestation algorithm does not match the certificate key")
}
