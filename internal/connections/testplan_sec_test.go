package connections

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/files"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/vault"
)

// raw performs a request and returns the status and the raw body (no secret check: the caller
// scans the bytes itself).
func (h *harness) raw(method, path string, body any) (int, string) {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	req = req.WithContext(httpx.WithPrincipal(req.Context(), keyPrincipal(h.s.TenantID, h.s.Environment)))
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// secretForms returns the value and the encodings a careless serializer could emit.
func secretForms(v string) []string {
	return []string{v, base64.StdEncoding.EncodeToString([]byte(v)), base64.RawURLEncoding.EncodeToString([]byte(v)),
		hex.EncodeToString([]byte(v)), v[len(v)-12:]}
}

// TST-SEC-001: connection GET (and every other connection response) never includes credential
// values: the raw JSON is scanned for each value and its common encodings.
func TestConnectionResponsesNeverIncludeCredentials(t *testing.T) {
	h := newHarness(t)
	const sbxSecret = "whsec_sec001_Sandbox_0123456789abcdef"
	code, body := h.raw("POST", "/v1/admin/connections", map[string]any{"provider": "sandbox", "display_name": "S",
		"credentials": map[string]any{"webhook_secret": sbxSecret}})
	if code != 201 {
		t.Fatalf("create: %d %s", code, body)
	}
	var created map[string]any
	_ = json.Unmarshal([]byte(body), &created)
	sbx := created["id"].(string)

	// A provider connection with real-looking API credentials, stored directly (creating it over
	// the API would call the provider to validate them).
	rzp := ids.New(ids.Connection)
	creds := map[string]string{"key_id": "rzp_test_SEC001KeyId42", "key_secret": "SEC001-key-secret-Zq81mN0pLx",
		"webhook_secret": "SEC001-webhook-secret-Hy72bV"}
	if err := h.d.Tenant(context.Background(), h.s, func(tx db.Tx) error {
		if _, err := tx.Exec(context.Background(), `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name,
			status, enabled_methods, currencies) VALUES ($1,$2,$3,'razorpay','R','active','{"upi":["intent"]}','{INR}')`,
			rzp, h.s.TenantID, h.s.Environment); err != nil {
			return err
		}
		m := map[string][]byte{}
		for k, v := range creds {
			m[k] = []byte(v)
		}
		return h.v.PutSecrets(context.Background(), tx, vault.SecretRef{Scope: h.s, OwnerType: "connection", OwnerID: rzp}, m, 0)
	}); err != nil {
		t.Fatal(err)
	}

	values := []string{sbxSecret}
	for _, v := range creds {
		values = append(values, v)
	}
	check := func(what string, code int, body string) {
		t.Helper()
		if code >= 500 {
			t.Fatalf("%s: %d %s", what, code, body)
		}
		for _, v := range values {
			for _, f := range secretForms(v) {
				if strings.Contains(body, f) {
					t.Fatalf("%s leaks a credential value (%q): %s", what, f, body)
				}
			}
		}
	}
	check("create", code, body)
	for _, id := range []string{sbx, rzp} {
		code, body := h.raw("GET", "/v1/admin/connections/"+id, nil)
		if code != 200 {
			t.Fatalf("get %s: %d %s", id, code, body)
		}
		check("GET "+id, code, body)
		var obj map[string]any
		_ = json.Unmarshal([]byte(body), &obj)
		if f, _ := obj["credential_fields"].([]any); len(f) == 0 {
			t.Fatalf("credential field names (not values) expected: %s", body)
		}
		for _, p := range []string{"/health", "/capabilities"} {
			c, b := h.raw("GET", "/v1/admin/connections/"+id+p, nil)
			check("GET "+id+p, c, b)
		}
		c, b := h.raw("PATCH", "/v1/admin/connections/"+id, map[string]any{"display_name": "Renamed"})
		check("PATCH "+id, c, b)
		c, b = h.raw("POST", "/v1/admin/connections/"+id+"/validate", map[string]any{})
		check("validate "+id, c, b)
	}
	c, b := h.raw("GET", "/v1/admin/connections?limit=100", nil)
	if c != 200 || !strings.Contains(b, rzp) {
		t.Fatalf("list: %d %s", c, b)
	}
	check("list", c, b)
	c, b = h.raw("POST", "/v1/admin/connections/"+sbx+"/rotate_credentials",
		map[string]any{"credentials": map[string]any{"webhook_secret": "whsec_sec001_Rotated_fedcba9876543210"}, "overlap_hours": 1})
	values = append(values, "whsec_sec001_Rotated_fedcba9876543210")
	check("rotate", c, b)
	c, b = h.raw("GET", "/v1/admin/connections/"+sbx, nil)
	check("GET after rotation", c, b)
}

// TST-SEC-004: DEK rotation re-encrypts every secret (and encrypted field, file chunk and
// payment-link contact) under the new key, destroys every old DEK — v1 included: lookup hashes
// use the separate lookup key — and every connection still validates (the sandbox's validation
// decrypts its webhook secret). Customer search by email and phone and saved payment methods
// keep working after each rotation and destruction.
func TestDEKRotationReencryptsAndDestroysOldKey(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	var conns []string
	for i := 0; i < 3; i++ {
		code, out := h.do(keyPrincipal(h.s.TenantID, "test"), "POST", "/v1/admin/connections", map[string]any{"provider": "sandbox"})
		if code != 201 {
			t.Fatalf("create: %d %v", code, out)
		}
		conns = append(conns, out["id"].(string))
	}
	// A rotated credential leaves a 'previous' version inside its overlap: it must move too.
	if err := h.d.Tenant(ctx, h.s, func(tx db.Tx) error {
		return h.v.PutSecrets(ctx, tx, vault.SecretRef{Scope: h.s, OwnerType: "connection", OwnerID: conns[0]},
			map[string][]byte{"webhook_secret": []byte("whsec_sec004_rotated_0123456789abcdef")}, 24*time.Hour)
	}); err != nil {
		t.Fatal(err)
	}
	// An encrypted field (customer email) and a second environment of the same tenant.
	live := db.Scope{TenantID: h.s.TenantID, Environment: "live"}
	if err := h.d.Tenant(ctx, live, func(tx db.Tx) error {
		b, err := h.v.EncryptField(ctx, tx, live, "customers", "cus_sec004", "email_enc", []byte("sec004@example.com"))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO customers (id, tenant_id, environment, email_enc) VALUES ('cus_sec004',$1,'live',$2)`, live.TenantID, b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Searchable customers (lookup hashes) in both environments, a saved payment method, a
	// two-chunk file and a payment link's encrypted notification contact.
	store := &customers.Store{Vault: h.v}
	str := func(s string) *string { return &s }
	cust := map[string]string{} // environment -> customer id
	var tokenID string
	for _, s := range []db.Scope{h.s, live} {
		if err := h.d.Tenant(ctx, s, func(tx db.Tx) error {
			c, err := store.Create(ctx, tx, s, customers.Params{Name: str("Sec Four"), Email: str("Sec004.Buyer@Example.com"), Phone: str("+91 98000 00004")})
			if err != nil {
				return err
			}
			cust[s.Environment] = c.ID
			if s.Environment == "test" {
				tokenID, err = store.SaveToken(ctx, tx, s, c.ID, conns[0], sdk.MethodCard,
					&sdk.SavedToken{Token: "tok_sec004_provider_secret", Kind: "provider_token", Display: sdk.TokenDisplay{Brand: "visa", Last4: "4242"}})
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	fileData := bytes.Repeat([]byte("sec004,file,row\n"), files.ChunkSize/16+100)
	fsvc := files.New(h.d, h.v)
	file, _, err := fsvc.Put(ctx, h.s, files.PutParams{Purpose: files.PurposeReconciliation, Filename: "sec004.csv"}, fileData)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.d.Tenant(ctx, h.s, func(tx db.Tx) error {
		b, err := h.v.EncryptField(ctx, tx, h.s, "payment_links", "plink_sec004", "customer_notify_enc", []byte(`{"email":"sec004.notify@example.com"}`))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO payment_links (id, tenant_id, environment, token, status, amount, currency, customer_notify_enc)
			VALUES ('plink_sec004',$1,'test','tok_plink_sec004','active',100,'INR',$2)`, h.s.TenantID, b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	hashes := func() string {
		var out string
		if err := h.d.System(ctx, func(tx db.Tx) error {
			return tx.QueryRow(ctx, `SELECT string_agg(encode(email_hash, 'hex') || ':' || encode(phone_hash, 'hex'), ',' ORDER BY id)
				FROM customers WHERE tenant_id = $1 AND email_hash IS NOT NULL`, h.s.TenantID).Scan(&out)
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	hashesBefore := hashes()
	// checkData searches by email and phone (normalised differently from how they were
	// written), resolves the saved method, reads the file and decrypts the link contact.
	checkData := func(stage string) {
		t.Helper()
		for _, s := range []db.Scope{h.s, live} {
			for _, f := range []customers.ListFilter{{Email: " sec004.BUYER@example.com "}, {Phone: "+919800000004"}, {Email: "sec004.buyer@example.com", Phone: "+91-98000-00004"}} {
				if err := h.d.TenantRead(ctx, s, func(tx db.Tx) error {
					list, _, err := store.List(ctx, tx, s, f)
					if err != nil {
						return err
					}
					if len(list) != 1 || list[0].ID != cust[s.Environment] || list[0].Email != "sec004.buyer@example.com" {
						t.Fatalf("%s: %s search %+v found %d customers", stage, s.Environment, f, len(list))
					}
					return nil
				}); err != nil {
					t.Fatalf("%s: %s search %+v: %v", stage, s.Environment, f, err)
				}
			}
			if err := h.d.TenantRead(ctx, s, func(tx db.Tx) error {
				list, _, err := store.List(ctx, tx, s, customers.ListFilter{Email: "someone.else@example.com"})
				if err == nil && len(list) != 0 {
					t.Fatalf("%s: search for an unknown email found %d", stage, len(list))
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		if err := h.d.TenantRead(ctx, h.s, func(tx db.Tx) error {
			r, err := store.ResolveToken(ctx, tx, h.s, tokenID)
			if err != nil {
				return err
			}
			if r.Token != "tok_sec004_provider_secret" || r.CustomerID != cust["test"] {
				t.Fatalf("%s: saved method resolved to %+v", stage, r)
			}
			var b []byte
			if err := tx.QueryRow(ctx, `SELECT customer_notify_enc FROM payment_links WHERE id = 'plink_sec004' AND tenant_id = $1`, h.s.TenantID).Scan(&b); err != nil {
				return err
			}
			pt, err := h.v.DecryptField(ctx, tx, h.s, "payment_links", "plink_sec004", "customer_notify_enc", b)
			if err != nil || !strings.Contains(string(pt), "sec004.notify@example.com") {
				t.Fatalf("%s: payment link contact: %q %v", stage, pt, err)
			}
			return nil
		}); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
		got, _, err := fsvc.ReadAll(ctx, h.s, file.ID, int64(len(fileData))+1)
		if err != nil || !bytes.Equal(got, fileData) {
			t.Fatalf("%s: file contents (%d bytes): %v", stage, len(got), err)
		}
	}
	checkData("before rotation")
	// Another tenant's keys are untouched by this tenant's rotation.
	other := db.Scope{TenantID: "ten_other", Environment: "test"}
	if err := h.d.Tenant(ctx, other, func(tx db.Tx) error {
		return h.v.PutSecrets(ctx, tx, vault.SecretRef{Scope: other, OwnerType: "connection", OwnerID: "conn_other"},
			map[string][]byte{"webhook_secret": []byte("whsec_other")}, 0)
	}); err != nil {
		t.Fatal(err)
	}

	type dek struct {
		version int
		status  string
		wrapped int
	}
	keys := func(tenant string) map[int]dek {
		out := map[int]dek{}
		if err := h.d.System(ctx, func(tx db.Tx) error {
			rows, err := tx.Query(ctx, `SELECT version, status, length(wrapped_dek) FROM data_keys WHERE tenant_id = $1`, tenant)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var d dek
				if err := rows.Scan(&d.version, &d.status, &d.wrapped); err != nil {
					return err
				}
				out[d.version] = d
			}
			return rows.Err()
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	secretVersions := func() map[int]int {
		out := map[int]int{}
		if err := h.d.System(ctx, func(tx db.Tx) error {
			rows, err := tx.Query(ctx, `SELECT dek_version, count(*) FROM secrets WHERE tenant_id = $1 AND status <> 'destroyed' GROUP BY 1`, h.s.TenantID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var v, n int
				if err := rows.Scan(&v, &n); err != nil {
					return err
				}
				out[v] = n
			}
			return rows.Err()
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	liveSecrets := 0
	for _, n := range secretVersions() {
		liveSecrets += n
	}
	if liveSecrets != 4 {
		t.Fatalf("live secrets before rotation: %d", liveSecrets)
	}
	otherBefore := keys("ten_other")

	// The procedure of `paymesh keys rotate-dek` (cmd/paymesh/ops.go), twice: v1 → v2 → v3.
	for want := 2; want <= 3; want++ {
		ver, err := h.v.RotateDEK(ctx, h.s.TenantID)
		if err != nil || ver != want {
			t.Fatalf("rotate: %d %v", ver, err)
		}
		if _, err := h.v.ReencryptFields(ctx, h.s.TenantID); err != nil {
			t.Fatal(err)
		}
		destroyed, err := h.v.DestroyRetired(ctx, h.s.TenantID)
		if err != nil {
			t.Fatal(err)
		}
		// The previous DEK — v1 too — is destroyed as soon as nothing needs it.
		if len(destroyed) != 1 || destroyed[0] != want-1 {
			t.Fatalf("rotation to v%d destroyed %v, want [%d]", want, destroyed, want-1)
		}
		// Every secret, active or previous, is under the new DEK.
		if sv := secretVersions(); len(sv) != 1 || sv[want] != liveSecrets {
			t.Fatalf("after rotation to v%d secrets by DEK version: %v", want, sv)
		}
		var oldFields int
		if err := h.d.System(ctx, func(tx db.Tx) error {
			return tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM customers WHERE tenant_id = $1 AND (get_byte(email_enc, 4) <> $2 OR get_byte(phone_enc, 4) <> $2))
				+ (SELECT count(*) FROM payment_method_tokens WHERE tenant_id = $1 AND get_byte(provider_token_enc, 4) <> $2)
				+ (SELECT count(*) FROM file_chunks WHERE tenant_id = $1 AND get_byte(data, 4) <> $2)
				+ (SELECT count(*) FROM payment_links WHERE tenant_id = $1 AND get_byte(customer_notify_enc, 4) <> $2)`,
				h.s.TenantID, want).Scan(&oldFields)
		}); err != nil || oldFields != 0 {
			t.Fatalf("fields still under an old DEK: %d %v", oldFields, err)
		}
		h.v.Purge()
		for _, id := range conns {
			code, out := h.do(keyPrincipal(h.s.TenantID, "test"), "POST", "/v1/admin/connections/"+id+"/validate", nil)
			if code != 200 || out["valid"] != true {
				t.Fatalf("connection %s after DEK v%d: %d %v", id, want, code, out)
			}
		}
		checkData(fmt.Sprintf("after rotation to DEK v%d", want))
	}
	k := keys(h.s.TenantID)
	if len(k) != 3 || k[3].status != "active" || k[2].status != "destroyed" || k[2].wrapped != 0 || k[1].status != "destroyed" || k[1].wrapped != 0 {
		t.Fatalf("data keys after two rotations: %+v", k)
	}
	// Lookup hashes are keyed with the tenant's lookup key, which DEK rotation never touches.
	var lookupKeys int
	if err := h.d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM lookup_keys WHERE tenant_id = $1 AND version = 1 AND status = 'active'`, h.s.TenantID).Scan(&lookupKeys)
	}); err != nil || lookupKeys != 1 {
		t.Fatalf("lookup key after DEK rotations: %d %v", lookupKeys, err)
	}
	if got := hashes(); got != hashesBefore || got == "" {
		t.Fatalf("lookup hashes changed by DEK rotation:\n%s\n%s", hashesBefore, got)
	}
	if sv := secretVersions(); sv[1] != 0 || sv[2] != 0 {
		t.Fatalf("secrets under retired keys: %v", sv)
	}
	// Plaintext intact (current and previous versions, and the field).
	if err := h.d.TenantRead(ctx, h.s, func(tx db.Tx) error {
		vs, err := h.v.GetSecretVersions(ctx, tx, vault.SecretRef{Scope: h.s, OwnerType: "connection", OwnerID: conns[0]}, "webhook_secret")
		if err != nil {
			return err
		}
		defer func() {
			for _, s := range vs {
				s.Close()
			}
		}()
		if len(vs) != 2 || vs[0].Reveal() != "whsec_sec004_rotated_0123456789abcdef" || !strings.HasPrefix(vs[1].Reveal(), "whsec_") {
			t.Fatalf("secret versions after rotation: %d", len(vs))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.d.TenantRead(ctx, live, func(tx db.Tx) error {
		var b []byte
		if err := tx.QueryRow(ctx, `SELECT email_enc FROM customers WHERE id = 'cus_sec004' AND tenant_id = $1`, live.TenantID).Scan(&b); err != nil {
			return err
		}
		pt, err := h.v.DecryptField(ctx, tx, live, "customers", "cus_sec004", "email_enc", b)
		if err != nil || string(pt) != "sec004@example.com" {
			t.Fatalf("field after rotation: %q %v", pt, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if after := keys("ten_other"); len(after) != len(otherBefore) || after[1].status != "active" {
		t.Fatalf("other tenant's keys changed: %+v → %+v", otherBefore, after)
	}
}
