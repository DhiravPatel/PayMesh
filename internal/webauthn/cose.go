package webauthn

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"math/big"
)

// COSE_Key labels and values (RFC 9052 §7, RFC 9053 §7, RFC 8230 §4).
const (
	coseKty = 1
	coseAlg = 3
	// Key type parameters: crv/n is -1, x/e is -2, y is -3.
	coseCrvOrN = -1
	coseXOrE   = -2
	coseY      = -3

	ktyOKP = 1
	ktyEC2 = 2
	ktyRSA = 3

	crvP256    = 1
	crvEd25519 = 6
)

// RSA modulus bounds. 2048 bits is the floor of current guidance (NIST SP 800-131A); the upper
// bound keeps signatures and stored keys small. Authenticators with RS256 keys (TPMs, Windows
// Hello) use 2048 bits.
const (
	minRSABits = 2048
	maxRSABits = 4096
)

// publicKey is a parsed credential (or attestation) public key with its algorithm.
type publicKey struct {
	alg int
	ec  *ecdsa.PublicKey
	ed  ed25519.PublicKey
	rsa *rsa.PublicKey
}

// parseCOSEKey parses a COSE_Key and accepts exactly three shapes: EC2 on P-256 with ES256, OKP
// on Ed25519 with EdDSA, and RSA with RS256. Labels outside the shape (private key parameters,
// key ids, key_ops, text labels) are refused, so a stored key always means one thing.
func parseCOSEKey(b []byte) (*publicKey, error) {
	if len(b) == 0 || len(b) > maxPublicKey {
		return nil, fail("credential public key is missing or too large")
	}
	v, err := cborDecode(b)
	if err != nil {
		return nil, failErr("credential public key", err)
	}
	m, ok := v.(cborMap)
	if !ok {
		return nil, fail("credential public key is not a map")
	}
	kty, ok1 := m.int(int64(coseKty))
	alg, ok2 := m.int(int64(coseAlg))
	if !ok1 || !ok2 {
		return nil, fail("credential public key has no integer kty or alg")
	}
	only := func(labels ...int64) bool {
		if len(m) != len(labels) {
			return false
		}
		for _, l := range labels {
			if _, ok := m[l]; !ok {
				return false
			}
		}
		return true
	}
	switch {
	case kty == ktyEC2 && alg == AlgES256:
		if !only(coseKty, coseAlg, coseCrvOrN, coseXOrE, coseY) {
			return nil, fail("EC2 key has unexpected or missing parameters")
		}
		crv, _ := m.int(int64(coseCrvOrN))
		x, okX := m.bytes(int64(coseXOrE))
		y, okY := m.bytes(int64(coseY))
		if crv != crvP256 {
			return nil, fail("EC2 key curve is not P-256")
		}
		if !okX || !okY || len(x) != 32 || len(y) != 32 {
			return nil, fail("EC2 key coordinates are not 32 bytes")
		}
		point := make([]byte, 0, 65)
		point = append(point, 4) // uncompressed point (SEC 1 §2.3.3)
		point = append(point, x...)
		point = append(point, y...)
		// ParseUncompressedPublicKey refuses points that are not on the curve and the point at
		// infinity, which would otherwise allow invalid-curve attacks on verification.
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
		if err != nil {
			return nil, fail("EC2 key is not a valid P-256 point")
		}
		return &publicKey{alg: AlgES256, ec: pub}, nil
	case kty == ktyOKP && alg == AlgEdDSA:
		if !only(coseKty, coseAlg, coseCrvOrN, coseXOrE) {
			return nil, fail("OKP key has unexpected or missing parameters")
		}
		crv, _ := m.int(int64(coseCrvOrN))
		x, okX := m.bytes(int64(coseXOrE))
		if crv != crvEd25519 {
			return nil, fail("OKP key curve is not Ed25519")
		}
		if !okX || len(x) != ed25519.PublicKeySize {
			return nil, fail("Ed25519 key is not 32 bytes")
		}
		return &publicKey{alg: AlgEdDSA, ed: ed25519.PublicKey(append([]byte(nil), x...))}, nil
	case kty == ktyRSA && alg == AlgRS256:
		if !only(coseKty, coseAlg, coseCrvOrN, coseXOrE) {
			return nil, fail("RSA key has unexpected or missing parameters")
		}
		n, okN := m.bytes(int64(coseCrvOrN))
		e, okE := m.bytes(int64(coseXOrE))
		if !okN || !okE {
			return nil, fail("RSA key n or e is not a byte string")
		}
		pub, err := rsaKey(new(big.Int).SetBytes(n), new(big.Int).SetBytes(e))
		if err != nil {
			return nil, err
		}
		return &publicKey{alg: AlgRS256, rsa: pub}, nil
	default:
		return nil, fail("unsupported credential key type or algorithm")
	}
}

// rsaKey checks an RSA public key: an odd modulus of minRSABits to maxRSABits bits and an odd
// public exponent above 1 that fits crypto/rsa's int exponent (below 2^31).
func rsaKey(n, e *big.Int) (*rsa.PublicKey, error) {
	if bits := n.BitLen(); bits < minRSABits || bits > maxRSABits || n.Bit(0) == 0 {
		return nil, fail("RSA modulus size is out of range")
	}
	if e.BitLen() > 31 || e.Cmp(big.NewInt(1)) <= 0 || e.Bit(0) == 0 {
		return nil, fail("RSA exponent is invalid")
	}
	return &rsa.PublicKey{N: n, E: int(e.Int64())}, nil
}

// verify checks sig over data with the key's algorithm.
func (k *publicKey) verify(data, sig []byte) error {
	if len(sig) == 0 || len(sig) > maxSignature {
		return fail("signature is missing or too long")
	}
	ok := false
	switch k.alg {
	case AlgES256:
		h := sha256.Sum256(data)
		// WebAuthn ES256 signatures are ASN.1 DER Ecdsa-Sig-Value (§6.5.5).
		ok = k.ec != nil && ecdsa.VerifyASN1(k.ec, h[:], sig)
	case AlgEdDSA:
		ok = len(k.ed) == ed25519.PublicKeySize && len(sig) == ed25519.SignatureSize && ed25519.Verify(k.ed, data, sig)
	case AlgRS256:
		h := sha256.Sum256(data)
		ok = k.rsa != nil && rsa.VerifyPKCS1v15(k.rsa, crypto.SHA256, h[:], sig) == nil
	}
	if !ok {
		return fail("signature is invalid")
	}
	return nil
}
