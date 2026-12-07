// Package webauthn is a WebAuthn (Level 2 and 3) relying party for PayMesh security keys and
// passkeys, written with the Go standard library only. It builds the options the dashboard
// passes to navigator.credentials.create and .get, and verifies the browser's results
// (registration, WebAuthn §7.1; authentication, §7.2). It keeps no state: the caller stores
// credentials and single-use challenges. Section and step numbers in comments are those of
// Level 3.
//
// Scope. A security key or passkey is a second factor only: the password is always the first
// factor, so an assertion is requested for a known account and always names its credentials in
// allowCredentials. Discoverable (resident-key, usernameless) sign-in is not supported:
// CreationOptions asks for residentKey "discouraged", and the user handle an authenticator may
// return is handed back for the caller to compare with the account's, never used to find an
// account.
//
// Attestation. CreationOptions asks for attestation "none" and attestation is never used to
// trust an authenticator; a new credential is trusted on first use because the person
// registering it has just proved the account password. Format "none" must carry an empty
// statement. Format "packed" is verified: self attestation with the credential key, and x5c
// attestation with the leaf certificate's key (and its AAGUID extension, when present), without
// chaining the certificate to a root, since there are no trust anchors. Every other format (tpm,
// android-key, android-safetynet, fido-u2f, apple, ...) is accepted like "none" without reading
// its statement: browsers replace such statements with "none" when "none" was requested, and
// they would not change the trust decision.
//
// Signature counter. VerifyAssertion refuses an assertion whose counter is not larger than the
// stored one, unless both are zero (many passkeys never count), with an error wrapping ErrCloned
// (§7.2 step 22; step 21 in Level 2). The caller stores AssertionResult.SignCount after every
// successful assertion.
//
// Algorithms: ES256 (ECDSA P-256, points checked to be on the curve), EdDSA (Ed25519) and RS256
// (RSA PKCS #1 v1.5, 2048 to 4096-bit modulus).
//
// Not supported: usernameless sign-in; extensions (none are requested; authenticator extension
// outputs are checked for well-formed CBOR and otherwise ignored, client extension results are
// ignored); token binding (client data that reports a token binding as present is refused,
// since the server cannot check it); cross-origin iframes (crossOrigin true or a topOrigin is
// refused); related origin requests; enterprise attestation; attestation trust anchors and
// metadata (FIDO MDS).
//
// Inputs are bounded before they are parsed: clientDataJSON 4 KiB, attestation object 64 KiB,
// assertion authenticator data 16 KiB, signature 512 bytes, credential id 16 to 1023 bytes,
// user handle 64 bytes, COSE key 2 KiB. CBOR is decoded by a strict decoder (definite lengths
// only, depth 16, 2048 items, no duplicate map keys). Every refusal returns an error wrapping
// ErrVerification with a short reason and no secret material; no input makes the package panic.
package webauthn
