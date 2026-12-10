package webauthn

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"time"
)

// COSE algorithm identifiers (IANA COSE Algorithms registry) of the supported credential keys.
const (
	AlgES256 = -7   // ECDSA with SHA-256 on P-256
	AlgEdDSA = -8   // EdDSA (Ed25519)
	AlgRS256 = -257 // RSASSA-PKCS1-v1_5 with SHA-256
)

// Timeout is how long the browser waits for the user (the options' timeout member). Servers
// should keep a challenge valid for the same time.
const Timeout = 5 * time.Minute

// ErrVerification is wrapped by every refusal of this package. The text after it is a short
// reason for logs; it never contains key material or challenge values.
var ErrVerification = errors.New("webauthn: verification failed")

// ErrCloned means the signature counter did not increase (WebAuthn §7.2 step 22, step 21 in Level 2): the
// credential's private key may exist in more than one authenticator. It wraps ErrVerification.
var ErrCloned = fmt.Errorf("%w: signature counter did not increase", ErrVerification)

func fail(reason string) error { return fmt.Errorf("%w: %s", ErrVerification, reason) }

func failErr(reason string, err error) error {
	return fmt.Errorf("%w: %s: %w", ErrVerification, reason, err)
}

// RelyingParty is the server's WebAuthn identity.
type RelyingParty struct {
	ID      string   // RP id: a registrable domain suffix of the origins' hosts, never an IP address
	Name    string   // display name shown by some browsers ("PayMesh")
	Origins []string // allowed origins, exact match (e.g. "https://pay.example.com", "http://localhost:8080")
}

func (rp RelyingParty) check() error {
	if rp.ID == "" || len(rp.Origins) == 0 {
		return fail("relying party has no id or no origins")
	}
	return nil
}

// CredentialDescriptor is a PublicKeyCredentialDescriptorJSON (excludeCredentials,
// allowCredentials).
type CredentialDescriptor struct {
	Type       string   `json:"type"` // "public-key"
	ID         string   `json:"id"`   // base64url, no padding
	Transports []string `json:"transports,omitempty"`
}

// Descriptor returns the descriptor of a stored credential. Unknown transports are dropped.
func Descriptor(id []byte, transports []string) CredentialDescriptor {
	t := filterTransports(transports)
	if len(t) == 0 {
		t = nil
	}
	return CredentialDescriptor{Type: "public-key", ID: base64.RawURLEncoding.EncodeToString(id), Transports: t}
}

// User is the account a credential is created for. Handle is the WebAuthn user handle: random
// bytes (1 to 64) that identify the account without personal data; see NewUserHandle.
type User struct {
	Handle      []byte
	Name        string
	DisplayName string
}

// RPEntity is PublicKeyCredentialRpEntity.
type RPEntity struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// UserEntity is PublicKeyCredentialUserEntityJSON.
type UserEntity struct {
	ID          string `json:"id"` // base64url user handle
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
}

// CredentialParameter is PublicKeyCredentialParameters.
type CredentialParameter struct {
	Type string `json:"type"`
	Alg  int    `json:"alg"`
}

// AuthenticatorSelection is AuthenticatorSelectionCriteria.
type AuthenticatorSelection struct {
	ResidentKey        string `json:"residentKey"`
	RequireResidentKey bool   `json:"requireResidentKey"`
	UserVerification   string `json:"userVerification"`
}

// CreationOptions is PublicKeyCredentialCreationOptionsJSON (WebAuthn §5.1.8): the
// dashboard passes it to PublicKeyCredential.parseCreationOptionsFromJSON (or decodes the
// base64url members itself) and then to navigator.credentials.create.
type CreationOptions struct {
	RP                     RPEntity               `json:"rp"`
	User                   UserEntity             `json:"user"`
	Challenge              string                 `json:"challenge"`
	PubKeyCredParams       []CredentialParameter  `json:"pubKeyCredParams"`
	Timeout                int64                  `json:"timeout"`
	ExcludeCredentials     []CredentialDescriptor `json:"excludeCredentials"`
	AuthenticatorSelection AuthenticatorSelection `json:"authenticatorSelection"`
	Attestation            string                 `json:"attestation"`
}

// RequestOptions is PublicKeyCredentialRequestOptionsJSON (WebAuthn §5.1.9).
type RequestOptions struct {
	Challenge        string                 `json:"challenge"`
	Timeout          int64                  `json:"timeout"`
	RPID             string                 `json:"rpId"`
	AllowCredentials []CredentialDescriptor `json:"allowCredentials"`
	UserVerification string                 `json:"userVerification"`
}

// CreationOptions returns the options for registering a new credential for u. exclude lists the
// account's existing credentials so the same authenticator is not registered twice. Attestation
// is "none", a discoverable credential is discouraged (sign-in always names the account first)
// and user verification is preferred, not required: the password is the first factor.
func (rp RelyingParty) CreationOptions(challenge []byte, u User, exclude []CredentialDescriptor) CreationOptions {
	return CreationOptions{
		RP: RPEntity{ID: rp.ID, Name: rp.Name},
		User: UserEntity{
			ID:          base64.RawURLEncoding.EncodeToString(u.Handle),
			Name:        u.Name,
			DisplayName: u.DisplayName,
		},
		Challenge: base64.RawURLEncoding.EncodeToString(challenge),
		PubKeyCredParams: []CredentialParameter{
			{Type: "public-key", Alg: AlgES256},
			{Type: "public-key", Alg: AlgEdDSA},
			{Type: "public-key", Alg: AlgRS256},
		},
		Timeout:            Timeout.Milliseconds(),
		ExcludeCredentials: descriptors(exclude),
		AuthenticatorSelection: AuthenticatorSelection{
			ResidentKey:        "discouraged",
			RequireResidentKey: false,
			UserVerification:   "preferred",
		},
		Attestation: "none",
	}
}

// RequestOptions returns the options for an assertion with one of the allowed credentials.
func (rp RelyingParty) RequestOptions(challenge []byte, allow []CredentialDescriptor) RequestOptions {
	return RequestOptions{
		Challenge:        base64.RawURLEncoding.EncodeToString(challenge),
		Timeout:          Timeout.Milliseconds(),
		RPID:             rp.ID,
		AllowCredentials: descriptors(allow),
		UserVerification: "preferred",
	}
}

// PasskeyCreationOptions is CreationOptions for a passkey: a discoverable credential with user
// verification, which can sign in on its own (the authenticator keeps the account and checks a PIN
// or biometric).
func (rp RelyingParty) PasskeyCreationOptions(challenge []byte, u User, exclude []CredentialDescriptor) CreationOptions {
	o := rp.CreationOptions(challenge, u, exclude)
	o.AuthenticatorSelection = AuthenticatorSelection{ResidentKey: "required", RequireResidentKey: true, UserVerification: "required"}
	return o
}

// PasskeyRequestOptions returns the options of a passkey sign-in: no allowed credentials (the
// browser offers the passkeys it has for this site) and user verification required.
func (rp RelyingParty) PasskeyRequestOptions(challenge []byte) RequestOptions {
	o := rp.RequestOptions(challenge, nil)
	o.UserVerification = "required"
	return o
}

// Discoverable reads the credProps extension of a registration: false when the browser says the
// credential is not discoverable, true otherwise (the extension is optional and unsigned, so it can
// only rule a passkey out).
func (r *RegistrationResponse) Discoverable() bool {
	props, ok := r.ClientExtensionResults["credProps"].(map[string]any)
	if !ok {
		return true
	}
	rk, ok := props["rk"].(bool)
	return !ok || rk
}

// descriptors copies a descriptor list, filling in the type. It is never nil: the browser's
// JSON parsers expect an array, not null.
func descriptors(in []CredentialDescriptor) []CredentialDescriptor {
	out := make([]CredentialDescriptor, 0, len(in))
	for _, d := range in {
		if d.Type == "" {
			d.Type = "public-key"
		}
		if d.Transports != nil {
			d.Transports = append([]string(nil), d.Transports...)
		}
		out = append(out, d)
	}
	return out
}

// NewChallenge returns 32 random bytes (WebAuthn §13.4.3 asks for at least 16).
func NewChallenge() []byte {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // crypto/rand.Read never fails (it crashes the program instead) since Go 1.24
	return b
}

// NewUserHandle returns a random 64-byte user handle, the size WebAuthn §14.6.1 recommends.
func NewUserHandle() []byte {
	b := make([]byte, 64)
	_, _ = rand.Read(b)
	return b
}

// RegistrationResponse is RegistrationResponseJSON: the result of
// navigator.credentials.create(...).toJSON(). Binary members are base64url; standard base64
// and padding are accepted too. The response members authenticatorData, publicKey and
// publicKeyAlgorithm are conveniences browsers add: they are accepted (so strict JSON decoding
// does not refuse them) and ignored, everything is read from attestationObject.
type RegistrationResponse struct {
	ID       string `json:"id"`
	RawID    string `json:"rawId"`
	Type     string `json:"type"`
	Response struct {
		ClientDataJSON     string   `json:"clientDataJSON"`
		AttestationObject  string   `json:"attestationObject"`
		Transports         []string `json:"transports,omitempty"`
		AuthenticatorData  string   `json:"authenticatorData,omitempty"`
		PublicKey          string   `json:"publicKey,omitempty"`
		PublicKeyAlgorithm int      `json:"publicKeyAlgorithm,omitempty"`
	} `json:"response"`
	AuthenticatorAttachment string         `json:"authenticatorAttachment,omitempty"`
	ClientExtensionResults  map[string]any `json:"clientExtensionResults,omitempty"`
}

// AssertionResponse is AuthenticationResponseJSON: the result of
// navigator.credentials.get(...).toJSON(). The optional response member attestationObject is
// accepted and ignored.
type AssertionResponse struct {
	ID       string `json:"id"`
	RawID    string `json:"rawId"`
	Type     string `json:"type"`
	Response struct {
		ClientDataJSON    string `json:"clientDataJSON"`
		AuthenticatorData string `json:"authenticatorData"`
		Signature         string `json:"signature"`
		UserHandle        string `json:"userHandle,omitempty"`
		AttestationObject string `json:"attestationObject,omitempty"`
	} `json:"response"`
	AuthenticatorAttachment string         `json:"authenticatorAttachment,omitempty"`
	ClientExtensionResults  map[string]any `json:"clientExtensionResults,omitempty"`
}

// Credential is a verified new credential, to be stored with the account.
type Credential struct {
	ID             []byte   // credential id (rawId)
	PublicKey      []byte   // COSE_Key exactly as the authenticator sent it; pass it to VerifyAssertion
	Algorithm      int      // AlgES256, AlgEdDSA or AlgRS256
	SignCount      uint32   // initial signature counter; store it
	AAGUID         []byte   // 16 bytes; all zero when the authenticator or browser hides its model
	Transports     []string // known transports reported by the browser (may be empty, never nil)
	BackupEligible bool     // BE: a multi-device credential (passkey) that may be synced
	BackedUp       bool     // BS: currently backed up
	UserVerified   bool     // UV: the user was verified (PIN, biometric) during registration
}

// Assertion is a decoded AssertionResponse. ParseAssertion fills it; VerifyAssertion checks it.
// CredentialID selects the stored credential, Challenge (decoded from clientDataJSON) selects the
// pending challenge, and UserHandle, when the authenticator returned one, must be compared by the
// caller with the account's handle.
type Assertion struct {
	CredentialID []byte
	Challenge    []byte
	UserHandle   []byte

	clientData *clientData
	authData   []byte
	signature  []byte
}

// AssertionResult is a verified assertion. The caller stores SignCount as the credential's new
// counter.
type AssertionResult struct {
	SignCount      uint32
	UserVerified   bool
	BackedUp       bool
	BackupEligible bool
}
