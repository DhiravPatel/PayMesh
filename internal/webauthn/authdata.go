package webauthn

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
)

// Authenticator data flags (WebAuthn §6.1).
const (
	flagUP = 0x01 // user present
	flagUV = 0x04 // user verified
	flagBE = 0x08 // backup eligible
	flagBS = 0x10 // backup state
	flagAT = 0x40 // attested credential data included
	flagED = 0x80 // extension data included
)

// minAuthData is the fixed part of authenticator data: rpIdHash (32), flags (1), signCount (4).
const minAuthData = 37

// maxPublicKey bounds a COSE_Key: an RSA key with the largest accepted modulus is about 530 bytes.
const maxPublicKey = 2048

// authData is parsed authenticator data (WebAuthn §6.1).
type authData struct {
	raw       []byte
	rpIDHash  []byte
	flags     byte
	signCount uint32
	// Attested credential data (§6.5.1), present when flagAT is set.
	aaguid       []byte
	credentialID []byte
	publicKey    []byte // the COSE_Key bytes
}

// parseAuthData parses authenticator data. The flags must describe the bytes exactly: attested
// credential data when AT is set, then one CBOR map of extension outputs when ED is set, and
// nothing else. Extension outputs are checked for well-formedness only: PayMesh requests none.
func parseAuthData(b []byte) (*authData, error) {
	if len(b) < minAuthData {
		return nil, fail("authenticator data is too short")
	}
	ad := &authData{
		raw:       b,
		rpIDHash:  b[:32],
		flags:     b[32],
		signCount: binary.BigEndian.Uint32(b[33:37]),
	}
	rest := b[minAuthData:]
	if ad.flags&flagAT != 0 {
		if len(rest) < 18 {
			return nil, fail("attested credential data is truncated")
		}
		ad.aaguid = rest[:16]
		n := int(binary.BigEndian.Uint16(rest[16:18]))
		rest = rest[18:]
		if n < minCredentialID || n > maxCredentialID {
			return nil, fail("credential id length out of range")
		}
		if len(rest) < n {
			return nil, fail("attested credential data is truncated")
		}
		ad.credentialID, rest = rest[:n], rest[n:]
		_, used, err := cborDecodeFirst(rest)
		if err != nil {
			return nil, failErr("credential public key", err)
		}
		if used > maxPublicKey {
			return nil, fail("credential public key is too large")
		}
		ad.publicKey, rest = rest[:used], rest[used:]
	}
	if ad.flags&flagED != 0 {
		v, err := cborDecode(rest)
		if err != nil {
			return nil, failErr("extension outputs", err)
		}
		if _, ok := v.(cborMap); !ok {
			return nil, fail("extension outputs are not a map")
		}
	} else if len(rest) != 0 {
		return nil, fail("authenticator data has trailing bytes")
	}
	// BS may be set only for a backup-eligible credential (§6.1.3).
	if ad.flags&flagBS != 0 && ad.flags&flagBE == 0 {
		return nil, fail("backup state set without backup eligibility")
	}
	return ad, nil
}

// checkRP checks the RP id hash and user presence, shared by registration (§7.1 steps 14 and 15)
// and authentication (§7.2 steps 15 and 16).
func (rp RelyingParty) checkRP(ad *authData) error {
	want := sha256.Sum256([]byte(rp.ID))
	if !bytes.Equal(ad.rpIDHash, want[:]) {
		return fail("rpIdHash does not match the relying party")
	}
	if ad.flags&flagUP == 0 {
		return fail("user presence flag is not set")
	}
	return nil
}
