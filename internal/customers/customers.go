// Package customers stores customers with encrypted personal data (name, email, phone) and
// tenant-salted lookup hashes (spec 04 §4.6, 11). Deletion anonymises: payments are retained.
package customers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"slices"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/stamp"
	"github.com/paymesh/paymesh/internal/tax"
	"github.com/paymesh/paymesh/internal/vault"
)

// Customer is a decrypted customer.
type Customer struct {
	ID          string
	TenantID    string
	Environment string
	Reference   string
	Name        string
	Email       string
	Phone       string
	// TaxID and Address are for invoices.
	TaxID      string
	Address    *tax.Address
	Metadata   map[string]string
	Anonymised bool
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// Object is the API representation. PII is masked unless full is requested with
// customers:read_pii.
type Object struct {
	ID         string            `json:"id"`
	Object     string            `json:"object"`
	Reference  string            `json:"reference,omitempty"`
	Name       string            `json:"name,omitempty"`
	Email      string            `json:"email,omitempty"`
	Phone      string            `json:"phone,omitempty"`
	TaxID      string            `json:"tax_id,omitempty"`
	Address    *tax.Address      `json:"address,omitempty"`
	Metadata   map[string]string `json:"metadata"`
	Anonymised bool              `json:"anonymised"`
	Livemode   bool              `json:"livemode"`
	CreatedAt  stamp.Time        `json:"created_at"`
	UpdatedAt  stamp.Time        `json:"updated_at"`
}

// Render renders a customer; full reveals PII.
func (c *Customer) Render(full bool) Object {
	o := Object{ID: c.ID, Object: "customer", Reference: c.Reference, Metadata: c.Metadata, Anonymised: c.Anonymised,
		Livemode: c.Environment == "live", CreatedAt: stamp.At(c.CreatedAt), UpdatedAt: stamp.At(c.UpdatedAt)}
	if o.Metadata == nil {
		o.Metadata = map[string]string{}
	}
	if full {
		o.Name, o.Email, o.Phone, o.TaxID, o.Address = c.Name, c.Email, c.Phone, c.TaxID, c.Address
	} else {
		o.Name, o.Email, o.Phone, o.TaxID, o.Address = MaskName(c.Name), MaskEmail(c.Email), MaskPhone(c.Phone), MaskPhone(c.TaxID), MaskAddress(c.Address)
	}
	return o
}

// MaskAddress keeps the state and country.
func MaskAddress(a *tax.Address) *tax.Address {
	if a == nil {
		return nil
	}
	return &tax.Address{State: a.State, Country: a.Country}
}

// MaskEmail renders "cu***@example.com".
func MaskEmail(e string) string {
	if e == "" {
		return ""
	}
	u, d, ok := strings.Cut(e, "@")
	if !ok {
		return "***"
	}
	if len(u) > 2 {
		u = u[:2]
	}
	return u + "***@" + d
}

// MaskPhone keeps the last 4 digits.
func MaskPhone(p string) string {
	if p == "" {
		return ""
	}
	if len(p) <= 4 {
		return "****"
	}
	return strings.Repeat("*", len(p)-4) + p[len(p)-4:]
}

// MaskName keeps initials.
func MaskName(n string) string {
	if n == "" {
		return ""
	}
	var parts []string
	for _, w := range strings.Fields(n) {
		r := []rune(w)
		parts = append(parts, string(r[0])+".")
	}
	return strings.Join(parts, " ")
}

// Params creates or updates a customer.
type Params struct {
	Reference *string
	Name      *string
	Email     *string
	Phone     *string
	TaxID     *string
	Address   *tax.Address // an empty one removes it
	Metadata  map[string]string
}

// Validate checks formats.
func (p *Params) Validate() error {
	if p.Reference != nil && len(*p.Reference) > 64 {
		return apierr.Invalid("reference", "reference must be at most 64 characters")
	}
	if p.Name != nil && len(*p.Name) > 200 {
		return apierr.Invalid("name", "name must be at most 200 characters")
	}
	if p.Email != nil && *p.Email != "" {
		a, err := mail.ParseAddress(*p.Email)
		if err != nil || a.Address != strings.TrimSpace(*p.Email) || len(*p.Email) > 254 {
			return apierr.Invalid("email", "email is not a valid address")
		}
	}
	if p.Phone != nil && *p.Phone != "" {
		n := NormalizePhone(*p.Phone)
		if len(strings.TrimPrefix(n, "+")) < 6 || len(n) > 16 {
			return apierr.Invalid("phone", "phone must be in E.164 format")
		}
	}
	if p.TaxID != nil && len(*p.TaxID) > 30 {
		return apierr.Invalid("tax_id", "tax_id must be at most 30 characters")
	}
	if msg := p.Address.Problem(); msg != "" {
		return apierr.Invalid("address", "%s", msg)
	}
	if p.TaxID != nil && *p.TaxID != "" && p.Address != nil && p.Address.Country == "IN" && !tax.ValidGSTIN(strings.ToUpper(strings.TrimSpace(*p.TaxID))) {
		return apierr.Invalid("tax_id", "tax_id is not a valid GSTIN")
	}
	fields := []struct {
		name string
		v    *string
	}{{"name", p.Name}, {"reference", p.Reference}, {"tax_id", p.TaxID}}
	if a := p.Address; a != nil {
		fields = append(fields, []struct {
			name string
			v    *string
		}{{"address", &a.Line1}, {"address", &a.Line2}, {"address", &a.City}}...)
	}
	for _, f := range fields {
		if f.v != nil && sdk.ContainsPAN(*f.v) {
			return apierr.Invalid(f.name, "card numbers must not be sent to PayMesh") // REQ-PCI-001
		}
	}
	return ValidateMetadata(p.Metadata)
}

// ValidateMetadata enforces metadata limits (≤ 50 keys, key ≤ 40, value ≤ 500, ≤ 8 KiB, no
// card numbers).
func ValidateMetadata(m map[string]string) error {
	if len(m) > 50 {
		return apierr.Invalid("metadata", "metadata may have at most 50 keys")
	}
	total := 0
	for k, v := range m {
		if k == "" || len(k) > 40 {
			return apierr.Invalid("metadata", "metadata keys must be 1–40 characters")
		}
		if len(v) > 500 {
			return apierr.Invalid("metadata["+k+"]", "metadata values must be at most 500 characters")
		}
		if sdk.ContainsPAN(v) || sdk.ContainsPAN(k) {
			return apierr.Invalid("metadata", "metadata must not contain card numbers") // REQ-PCI-001
		}
		total += len(k) + len(v)
	}
	if total > 8192 {
		return apierr.Invalid("metadata", "metadata must be at most 8 KiB")
	}
	return nil
}

// NormalizePhone keeps digits and a leading +.
func NormalizePhone(p string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(p) {
		if r >= '0' && r <= '9' || (r == '+' && b.Len() == 0) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Store manages customers.
type Store struct {
	Vault *vault.Vault
}

// ErrNotFound is returned for unknown customers.
var ErrNotFound = errors.New("customer not found")

func (s *Store) enc(ctx context.Context, tx db.Tx, sc db.Scope, id, col, v string) ([]byte, error) {
	if v == "" {
		return nil, nil
	}
	return s.Vault.EncryptField(ctx, tx, sc, "customers", id, col, []byte(v))
}

func (s *Store) dec(ctx context.Context, tx db.Tx, sc db.Scope, id, col string, b []byte) (string, error) {
	if b == nil {
		return "", nil
	}
	pt, err := s.Vault.DecryptField(ctx, tx, sc, "customers", id, col, b)
	return string(pt), err
}

// billing is the content of customers.billing_enc.
type billing struct {
	TaxID   string       `json:"tax_id,omitempty"`
	Address *tax.Address `json:"address,omitempty"`
}

func (s *Store) readBilling(ctx context.Context, tx db.Tx, sc db.Scope, c *Customer, b []byte) error {
	raw, err := s.dec(ctx, tx, sc, c.ID, "billing_enc", b)
	if err != nil || raw == "" {
		return err
	}
	var v billing
	err = json.Unmarshal([]byte(raw), &v)
	c.TaxID, c.Address = v.TaxID, v.Address
	return err
}

// setBilling applies the given tax number and address.
func (c *Customer) setBilling(p Params) {
	if p.TaxID != nil {
		c.TaxID = strings.ToUpper(strings.TrimSpace(*p.TaxID))
	}
	if p.Address != nil {
		if c.Address = p.Address; *p.Address == (tax.Address{}) {
			c.Address = nil
		}
	}
}

func (s *Store) hash(ctx context.Context, tx db.Tx, tenant, purpose, v string) ([]byte, error) {
	if v == "" {
		return nil, nil
	}
	return s.Vault.LookupHash(ctx, tx, tenant, purpose, v)
}

// hashes returns every lookup hash a stored value may have (search; see vault.LookupHashes).
func (s *Store) hashes(ctx context.Context, tx db.Tx, tenant, purpose, v string) ([][]byte, error) {
	if v == "" {
		return nil, nil
	}
	return s.Vault.LookupHashes(ctx, tx, tenant, purpose, v)
}

var errReferenceTaken = errors.New("reference taken")

func referenceTaken() error {
	return apierr.Param("invalid_request", "reference", "a customer with this reference already exists").Wrap(errReferenceTaken)
}

// Create inserts a customer.
func (s *Store) Create(ctx context.Context, tx db.Tx, sc db.Scope, p Params) (*Customer, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	id := ids.New(ids.Customer)
	c := &Customer{ID: id, TenantID: sc.TenantID, Environment: sc.Environment, Metadata: p.Metadata}
	if p.Reference != nil {
		c.Reference = *p.Reference
	}
	if p.Name != nil {
		c.Name = strings.TrimSpace(*p.Name)
	}
	if p.Email != nil {
		c.Email = strings.ToLower(strings.TrimSpace(*p.Email))
	}
	if p.Phone != nil {
		c.Phone = NormalizePhone(*p.Phone)
	}
	c.setBilling(p)
	if err := s.write(ctx, tx, sc, c, true); err != nil {
		return nil, err
	}
	return s.Get(ctx, tx, sc, id)
}

func (s *Store) write(ctx context.Context, tx db.Tx, sc db.Scope, c *Customer, insert bool) error {
	nameEnc, err := s.enc(ctx, tx, sc, c.ID, "name_enc", c.Name)
	if err != nil {
		return err
	}
	emailEnc, err := s.enc(ctx, tx, sc, c.ID, "email_enc", c.Email)
	if err != nil {
		return err
	}
	phoneEnc, err := s.enc(ctx, tx, sc, c.ID, "phone_enc", c.Phone)
	if err != nil {
		return err
	}
	var billingEnc []byte
	if c.TaxID != "" || c.Address != nil {
		b, err := json.Marshal(billing{c.TaxID, c.Address})
		if err != nil {
			return err
		}
		if billingEnc, err = s.enc(ctx, tx, sc, c.ID, "billing_enc", string(b)); err != nil {
			return err
		}
	}
	emailHash, err := s.hash(ctx, tx, sc.TenantID, "email", c.Email)
	if err != nil {
		return err
	}
	phoneHash, err := s.hash(ctx, tx, sc.TenantID, "phone", c.Phone)
	if err != nil {
		return err
	}
	meta, _ := json.Marshal(nonNil(c.Metadata))
	if insert {
		// No error, so that Upsert can go on in the same transaction.
		tag, err := tx.Exec(ctx, `INSERT INTO customers (id, tenant_id, environment, reference, name_enc, email_enc, phone_enc, email_hash, phone_hash, metadata, billing_enc)
			VALUES ($1,$2,$3,NULLIF($4,''),$5,$6,$7,$8,$9,$10,$11) ON CONFLICT (tenant_id, environment, reference) DO NOTHING`, c.ID, sc.TenantID,
			sc.Environment, c.Reference, nameEnc, emailEnc, phoneEnc, emailHash, phoneHash, meta, billingEnc)
		if err == nil && tag.RowsAffected() == 0 {
			return referenceTaken()
		}
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE customers SET reference=NULLIF($2,''), name_enc=$3, email_enc=$4, phone_enc=$5, email_hash=$6,
		phone_hash=$7, metadata=$8, billing_enc=$11 WHERE id=$1 AND tenant_id=$9 AND environment=$10`,
		c.ID, c.Reference, nameEnc, emailEnc, phoneEnc, emailHash, phoneHash, meta, sc.TenantID, sc.Environment, billingEnc)
	return err
}

func nonNil(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

const cols = `id, tenant_id, environment, coalesce(reference,''), name_enc, email_enc, phone_enc, metadata, anonymised_at IS NOT NULL, created_at, updated_at, billing_enc`

func (s *Store) scan(ctx context.Context, tx db.Tx, sc db.Scope, row interface{ Scan(...any) error }) (*Customer, error) {
	var c Customer
	var n, e, p, meta, bill []byte
	if err := row.Scan(&c.ID, &c.TenantID, &c.Environment, &c.Reference, &n, &e, &p, &meta, &c.Anonymised, &c.CreatedAt, &c.UpdatedAt, &bill); err != nil {
		return nil, err
	}
	var err error
	if c.Name, err = s.dec(ctx, tx, sc, c.ID, "name_enc", n); err != nil {
		return nil, err
	}
	if c.Email, err = s.dec(ctx, tx, sc, c.ID, "email_enc", e); err != nil {
		return nil, err
	}
	if c.Phone, err = s.dec(ctx, tx, sc, c.ID, "phone_enc", p); err != nil {
		return nil, err
	}
	if err := s.readBilling(ctx, tx, sc, &c, bill); err != nil {
		return nil, err
	}
	_ = json.Unmarshal(meta, &c.Metadata)
	return &c, nil
}

// Get reads a customer.
func (s *Store) Get(ctx context.Context, tx db.Tx, sc db.Scope, id string) (*Customer, error) {
	c, err := s.scan(ctx, tx, sc, tx.QueryRow(ctx, `SELECT `+cols+` FROM customers WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
		id, sc.TenantID, sc.Environment))
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil, ErrNotFound
	}
	return c, err
}

// ByReference finds a customer by merchant reference.
func (s *Store) ByReference(ctx context.Context, tx db.Tx, sc db.Scope, ref string) (*Customer, error) {
	c, err := s.scan(ctx, tx, sc, tx.QueryRow(ctx, `SELECT `+cols+` FROM customers WHERE tenant_id=$1 AND environment=$2 AND reference=$3`,
		sc.TenantID, sc.Environment, ref))
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil, ErrNotFound
	}
	return c, err
}

// Update patches a customer.
func (s *Store) Update(ctx context.Context, tx db.Tx, sc db.Scope, id string, p Params) (*Customer, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM customers WHERE id=$1 AND tenant_id=$2 AND environment=$3 FOR UPDATE`,
		id, sc.TenantID, sc.Environment); err != nil {
		return nil, err
	}
	c, err := s.Get(ctx, tx, sc, id)
	if err != nil {
		return nil, err
	}
	if c.Anonymised {
		return nil, apierr.Transition("customer %s was deleted (anonymised)", id)
	}
	if p.Reference != nil {
		c.Reference = *p.Reference
	}
	if p.Name != nil {
		c.Name = strings.TrimSpace(*p.Name)
	}
	if p.Email != nil {
		c.Email = strings.ToLower(strings.TrimSpace(*p.Email))
	}
	if p.Phone != nil {
		c.Phone = NormalizePhone(*p.Phone)
	}
	if p.Metadata != nil {
		c.Metadata = p.Metadata
	}
	c.setBilling(p)
	if err := s.write(ctx, tx, sc, c, false); err != nil {
		if db.IsUniqueViolation(err) {
			return nil, referenceTaken()
		}
		return nil, err
	}
	return s.Get(ctx, tx, sc, id)
}

// Upsert finds a customer by reference or creates one (inline customer on payment create).
func (s *Store) Upsert(ctx context.Context, tx db.Tx, sc db.Scope, p Params) (*Customer, error) {
	if p.Reference == nil || *p.Reference == "" {
		return s.Create(ctx, tx, sc, p)
	}
	// Twice: another payment may create the customer between the read and the insert.
	for try := 0; ; try++ {
		// Share lock, as GetForShare: an erasure in progress is waited for (an anonymised customer
		// has no reference any more, so a new customer is created).
		c, err := s.scan(ctx, tx, sc, tx.QueryRow(ctx, `SELECT `+cols+` FROM customers WHERE tenant_id=$1 AND environment=$2 AND reference=$3 FOR SHARE`,
			sc.TenantID, sc.Environment, *p.Reference))
		if !errors.Is(db.NotFound(err), db.ErrNotFound) {
			return c, err
		}
		if c, err = s.Create(ctx, tx, sc, p); try > 0 || !errors.Is(err, errReferenceTaken) {
			return c, err
		}
	}
}

// Anonymise erases PII, detaches saved methods and scrubs the customer's stored idempotent
// responses; payments are retained (04 §4.6). The copies in payments and blocklists are
// erased by the caller (see Erase).
func (s *Store) Anonymise(ctx context.Context, tx db.Tx, sc db.Scope, id string) (*Customer, error) {
	_, c, err := s.Erase(ctx, tx, sc, id)
	return c, err
}

// ListFilter filters customers.
type ListFilter struct {
	Email         string
	Phone         string
	Reference     string
	CreatedGTE    *time.Time
	CreatedLT     *time.Time
	Limit         int
	StartingAfter string
}

// List lists customers newest first.
func (s *Store) List(ctx context.Context, tx db.Tx, sc db.Scope, f ListFilter) ([]*Customer, bool, error) {
	limit := f.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	q := `SELECT ` + cols + ` FROM customers WHERE tenant_id=$1 AND environment=$2`
	args := []any{sc.TenantID, sc.Environment}
	if f.Email != "" {
		h, err := s.hashes(ctx, tx, sc.TenantID, "email", strings.ToLower(strings.TrimSpace(f.Email)))
		if err != nil {
			return nil, false, err
		}
		args = append(args, h)
		q += fmt.Sprintf(" AND email_hash = ANY($%d::bytea[])", len(args))
	}
	if f.Phone != "" {
		h, err := s.hashes(ctx, tx, sc.TenantID, "phone", NormalizePhone(f.Phone))
		if err != nil {
			return nil, false, err
		}
		args = append(args, h)
		q += fmt.Sprintf(" AND phone_hash = ANY($%d::bytea[])", len(args))
	}
	if f.Reference != "" {
		args = append(args, f.Reference)
		q += fmt.Sprintf(" AND reference = $%d", len(args))
	}
	if f.CreatedGTE != nil {
		args = append(args, *f.CreatedGTE)
		q += fmt.Sprintf(" AND created_at >= $%d", len(args))
	}
	if f.CreatedLT != nil {
		args = append(args, *f.CreatedLT)
		q += fmt.Sprintf(" AND created_at < $%d", len(args))
	}
	if f.StartingAfter != "" {
		args = append(args, f.StartingAfter)
		q += fmt.Sprintf(" AND (created_at, id) < (SELECT created_at, id FROM customers WHERE id = $%d)", len(args))
	}
	q += fmt.Sprintf(" ORDER BY created_at DESC, id DESC LIMIT %d", limit+1)
	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		return nil, false, err
	}
	type raw struct {
		id, tenant, env, ref string
		n, e, p, meta, bill  []byte
		anon                 bool
		created, updated     time.Time
	}
	var rs []raw
	for rows.Next() {
		var r raw
		if err := rows.Scan(&r.id, &r.tenant, &r.env, &r.ref, &r.n, &r.e, &r.p, &r.meta, &r.anon, &r.created, &r.updated, &r.bill); err != nil {
			rows.Close()
			return nil, false, err
		}
		rs = append(rs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(rs) > limit
	if more {
		rs = rs[:limit]
	}
	out := make([]*Customer, 0, len(rs))
	for _, r := range rs {
		c := &Customer{ID: r.id, TenantID: r.tenant, Environment: r.env, Reference: r.ref, Anonymised: r.anon, CreatedAt: r.created, UpdatedAt: r.updated}
		var err error
		if c.Name, err = s.dec(ctx, tx, sc, c.ID, "name_enc", r.n); err != nil {
			return nil, false, err
		}
		if c.Email, err = s.dec(ctx, tx, sc, c.ID, "email_enc", r.e); err != nil {
			return nil, false, err
		}
		if c.Phone, err = s.dec(ctx, tx, sc, c.ID, "phone_enc", r.p); err != nil {
			return nil, false, err
		}
		if err := s.readBilling(ctx, tx, sc, c, r.bill); err != nil {
			return nil, false, err
		}
		_ = json.Unmarshal(r.meta, &c.Metadata)
		out = append(out, c)
	}
	return out, more, nil
}

// ---------------- Saved payment methods (04 §4.6) ----------------

// Token is a saved payment method token.
type Token struct {
	ID           string            `json:"id"`
	Object       string            `json:"object"`
	CustomerID   string            `json:"customer_id,omitempty"`
	Type         string            `json:"type"`
	Card         *sdk.TokenDisplay `json:"card,omitempty"`
	Display      json.RawMessage   `json:"-"`
	ConnectionID string            `json:"connection_id"`
	Kind         string            `json:"provider_token_kind"`
	Portable     bool              `json:"portable"`
	Status       string            `json:"status"`
	Livemode     bool              `json:"livemode"`
	CreatedAt    stamp.Time        `json:"created_at"`
}

// SaveToken stores a provider token returned with a successful payment (encrypted).
func (s *Store) SaveToken(ctx context.Context, tx db.Tx, sc db.Scope, customerID, connectionID string, method sdk.MethodType, t *sdk.SavedToken) (string, error) {
	return s.saveToken(ctx, tx, sc, customerID, connectionID, method, t, "active")
}

// DiscardToken takes a token the provider returned for a customer that is erased by now: it is
// never usable here, and the removal at the provider is queued.
func (s *Store) DiscardToken(ctx context.Context, tx db.Tx, sc db.Scope, connectionID string, method sdk.MethodType, t *sdk.SavedToken) (string, error) {
	id, err := s.saveToken(ctx, tx, sc, "", connectionID, method, t, "detached")
	if err != nil {
		return "", err
	}
	return id, queueRemoval(ctx, tx, sc, id, false)
}

func (s *Store) saveToken(ctx context.Context, tx db.Tx, sc db.Scope, customerID, connectionID string, method sdk.MethodType, t *sdk.SavedToken, status string) (string, error) {
	id := ids.New(ids.PaymentMethod)
	enc, err := s.Vault.EncryptField(ctx, tx, sc, "payment_method_tokens", id, "provider_token_enc", []byte(t.Token))
	if err != nil {
		return "", err
	}
	disp, _ := json.Marshal(t.Display)
	kind := t.Kind
	if kind == "" {
		kind = "provider_token"
	}
	_, err = tx.Exec(ctx, `INSERT INTO payment_method_tokens (id, tenant_id, environment, customer_id, connection_id, type, provider_token_enc, token_kind, portable, display, provider_customer_id, status)
		VALUES ($1,$2,$3,NULLIF($4,''),$5,$6,$7,$8,$9,$10,NULLIF($11,''),$12)`, id, sc.TenantID, sc.Environment, customerID, connectionID, string(method), enc, kind,
		t.Portable, disp, t.ProviderCustomerID, status)
	if err != nil || status != "active" || customerID == "" {
		return id, err
	}
	return id, emitMethod(ctx, tx, sc, id, EvMethodAttached)
}

// Saved method events (07 §7.2.4): a method was saved for a customer, or no longer can be used
// (detached by the merchant or the customer in the portal, or with the customer's erasure).
const (
	EvMethodAttached = "payment_method.attached"
	EvMethodDetached = "payment_method.detached"
)

// EvCustomerUpdated is sent when a customer's details change through the API, the dashboard or the
// customer portal.
const EvCustomerUpdated = "customer.updated"

// EmitUpdated queues customer.updated for c as it is now. The object is masked like a response
// without customers:read_pii (webhooks carry no personal data); data.changed_fields names the
// fields and data.via says who changed them (api, customer_portal).
func EmitUpdated(ctx context.Context, tx db.Tx, sc db.Scope, c *Customer, fields []string, via string) error {
	fields = slices.Clone(fields)
	slices.Sort(fields)
	_, err := outbox.Emit(ctx, tx, sc, outbox.Event{Type: EvCustomerUpdated, ObjectType: "customer", ObjectID: c.ID,
		Sequence: c.UpdatedAt.UnixMicro(), Object: c.Render(false), Extra: map[string]any{"changed_fields": fields, "via": via}})
	return err
}

// emitMethod queues an event of saved method id, read back in the caller's transaction. A method
// has two events at most, so attached is sequence 1 and detached 2.
func emitMethod(ctx context.Context, tx db.Tx, sc db.Scope, id, typ string) error {
	var t Token
	var disp []byte
	if err := tx.QueryRow(ctx, `SELECT id, coalesce(customer_id,''), type, display, connection_id, token_kind, portable, status, created_at
		FROM payment_method_tokens WHERE id=$1 AND tenant_id=$2 AND environment=$3`, id, sc.TenantID, sc.Environment).
		Scan(&t.ID, &t.CustomerID, &t.Type, &disp, &t.ConnectionID, &t.Kind, &t.Portable, &t.Status, &t.CreatedAt); err != nil {
		return err
	}
	t.Object, t.Livemode = "payment_method", sc.Environment == "live"
	if t.Type == "card" {
		t.Card = &sdk.TokenDisplay{}
		_ = json.Unmarshal(disp, t.Card)
	}
	seq := int64(1)
	if typ == EvMethodDetached {
		seq = 2
	}
	_, err := outbox.Emit(ctx, tx, sc, outbox.Event{Type: typ, ObjectType: "payment_method", ObjectID: id, Sequence: seq, Object: t})
	return err
}

// ResolvedToken is a decrypted token for a provider request.
type ResolvedToken struct {
	ID           string
	CustomerID   string
	ConnectionID string
	Type         string
	Portable     bool
	Token        string
	Display      sdk.TokenDisplay
	// ProviderCustomerID is the provider's customer record that holds the token.
	ProviderCustomerID string
}

// ResolveToken loads and decrypts an active token.
func (s *Store) ResolveToken(ctx context.Context, tx db.Tx, sc db.Scope, id string) (*ResolvedToken, error) {
	return s.resolveToken(ctx, tx, sc, id, "")
}

// ResolveTokenForShare is ResolveToken with the token row locked: an erasure of its customer
// running at the same time either waits for the payment being created or has committed, and
// then the token is gone. Not for read-only transactions.
func (s *Store) ResolveTokenForShare(ctx context.Context, tx db.Tx, sc db.Scope, id string) (*ResolvedToken, error) {
	return s.resolveToken(ctx, tx, sc, id, " FOR SHARE")
}

func (s *Store) resolveToken(ctx context.Context, tx db.Tx, sc db.Scope, id, lock string) (*ResolvedToken, error) {
	var r ResolvedToken
	var enc, disp []byte
	err := tx.QueryRow(ctx, `SELECT id, coalesce(customer_id,''), connection_id, type, portable, provider_token_enc, display, coalesce(provider_customer_id,'')
		FROM payment_method_tokens
		WHERE id=$1 AND tenant_id=$2 AND environment=$3 AND status='active'`+lock, id, sc.TenantID, sc.Environment).
		Scan(&r.ID, &r.CustomerID, &r.ConnectionID, &r.Type, &r.Portable, &enc, &disp, &r.ProviderCustomerID)
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	pt, err := s.Vault.DecryptField(ctx, tx, sc, "payment_method_tokens", r.ID, "provider_token_enc", enc)
	if err != nil {
		return nil, err
	}
	r.Token = string(pt)
	_ = json.Unmarshal(disp, &r.Display)
	return &r, nil
}

// Tokens lists a customer's active saved methods.
func (s *Store) Tokens(ctx context.Context, tx db.Tx, sc db.Scope, customerID string) ([]Token, error) {
	rows, err := tx.Query(ctx, `SELECT id, coalesce(customer_id,''), type, display, connection_id, token_kind, portable, status, created_at
		FROM payment_method_tokens WHERE tenant_id=$1 AND environment=$2 AND customer_id=$3 AND status='active' ORDER BY created_at DESC, id DESC`,
		sc.TenantID, sc.Environment, customerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Token{}
	for rows.Next() {
		t := Token{Object: "payment_method", Livemode: sc.Environment == "live"}
		var disp []byte
		if err := rows.Scan(&t.ID, &t.CustomerID, &t.Type, &disp, &t.ConnectionID, &t.Kind, &t.Portable, &t.Status, &t.CreatedAt); err != nil {
			return nil, err
		}
		if t.Type == "card" {
			t.Card = &sdk.TokenDisplay{}
			_ = json.Unmarshal(disp, t.Card)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// DetachToken detaches a saved method and queues its removal at the provider.
func (s *Store) DetachToken(ctx context.Context, tx db.Tx, sc db.Scope, customerID, id string) error {
	tag, err := tx.Exec(ctx, `UPDATE payment_method_tokens SET status='detached' WHERE id=$1 AND tenant_id=$2 AND environment=$3 AND customer_id=$4 AND status='active'`,
		id, sc.TenantID, sc.Environment, customerID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := emitMethod(ctx, tx, sc, id, EvMethodDetached); err != nil {
		return err
	}
	return queueRemoval(ctx, tx, sc, id, false)
}
