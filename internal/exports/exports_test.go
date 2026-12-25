package exports

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/files"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

func TestValues(t *testing.T) {
	ts := time.Date(2026, 12, 1, 10, 0, 0, 123456789, time.FixedZone("IST", 19800))
	cases := []struct {
		in   any
		want string
	}{
		{nil, ""},
		{"plain", "plain"},
		{"=HYPERLINK(\"x\")", "'=HYPERLINK(\"x\")"},
		{"+91 98765", "'+91 98765"},
		{"-5", "'-5"},
		{"@SUM(A1)", "'@SUM(A1)"},
		{"\tx", "'\tx"},
		{ts, "2026-12-01T04:30:00.123Z"},
		{true, "true"},
		{int64(-42), "-42"},
		{int32(7), "7"},
		{map[string]any{"k": "v"}, `{"k":"v"}`},
	}
	for _, c := range cases {
		if got := csvValue(c.in); got != c.want {
			t.Errorf("csvValue(%#v) = %q, want %q", c.in, got, c.want)
		}
	}
	if jsonValue(ts) != "2026-12-01T04:30:00.123Z" || jsonValue(int64(3)) != int64(3) {
		t.Fatal("jsonValue")
	}
	for _, tm := range []time.Time{time.Unix(0, 0), ts, time.Now()} {
		if got, want := ulidPrefix(tm), ids.ULIDAt(tm)[:10]; got != want {
			t.Errorf("ulidPrefix(%s) = %s, want %s", tm, got, want)
		}
	}
	h := Header([]string{"payments", "customers"})
	shared := 0
	for _, c := range h {
		if c == "id" || c == "created_at" {
			shared++
		}
	}
	if h[0] != "object" || h[1] != "id" || shared != 2 || h[len(h)-1] != "anonymised" {
		t.Fatalf("header %v", h)
	}
}

func TestMasking(t *testing.T) {
	var src bytes.Buffer
	enc := newEncoder("csv", &src, []string{"customers"})
	cols := []string{"id", "name", "email", "phone"}
	if err := enc.Write("customer", cols, []any{"cus_1", "Asha Rao", "asha@example.com", "+919876543210"}); err != nil {
		t.Fatal(err)
	}
	_ = enc.Close()
	var dst bytes.Buffer
	if err := maskCSV(&dst, &src); err != nil {
		t.Fatal(err)
	}
	recs, err := csv.NewReader(&dst).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	h := map[string]int{}
	for i, c := range recs[0] {
		h[c] = i
	}
	row := recs[1]
	if row[h["name"]] != "A. R." || row[h["email"]] != "as***@example.com" || row[h["phone"]] != "*********3210" || row[h["id"]] != "cus_1" {
		t.Fatalf("masked row %v", row)
	}

	src.Reset()
	enc = newEncoder("jsonl", &src, []string{"customers"})
	_ = enc.Write("payment", []string{"id", "description"}, []any{"pay_1", "asha@example.com"})
	_ = enc.Write("customer", cols, []any{"cus_1", "Asha Rao", "asha@example.com", nil})
	_ = enc.Close()
	dst.Reset()
	if err := maskJSONL(&dst, &src); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(dst.String()), "\n")
	if lines[0] != `{"object":"payment","id":"pay_1","description":"asha@example.com"}` ||
		lines[1] != `{"object":"customer","id":"cus_1","name":"A. R.","email":"as***@example.com","phone":null}` {
		t.Fatalf("jsonl %q", lines)
	}
}

type env struct {
	t   *testing.T
	ctx context.Context
	d   *db.DB
	v   *vault.Vault
	sc  db.Scope
	s   *Service
	mux *http.ServeMux
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if err := e.d.System(e.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(e.ctx, q, args...)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) call(p *auth.Principal, method, url, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, url, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req = req.WithContext(httpx.WithPrincipal(req.Context(), p))
	rec := httptest.NewRecorder()
	contract.Handler(e.t, e.mux).ServeHTTP(rec, req)
	return rec
}

func user(sc db.Scope, role string) *auth.Principal {
	return &auth.Principal{Kind: auth.KindUser, TenantID: sc.TenantID, Environment: sc.Environment, UserID: "usr_" + role, Role: role}
}

func TestExportLifecycle(t *testing.T) {
	d := testdb.New(t)
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	v := vault.New(d, kek)
	e := &env{t: t, ctx: context.Background(), d: d, v: v, sc: db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_exp"), Environment: "test"}}
	e.s = New(d, v, files.New(d, v), nil)
	e.s.PageSize = 2 // exercise keyset pagination
	e.mux = http.NewServeMux()
	e.s.Routes(e.mux)

	now := time.Now().UTC()
	for i, desc := range []string{"first", "=cmd|' /C calc'!A0", "third"} {
		id := ids.New(ids.Payment)
		e.exec(`INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method, expires_at, created_at,
				description) VALUES ($1,$2,$3,$1,$4,'INR','created','automatic',$5,$5,$6)`,
			id, e.sc.TenantID, e.sc.Environment, int64(1000*(i+1)), now.Add(-time.Duration(3-i)*time.Minute), desc)
	}
	// Another tenant's rows never leak into the export.
	other := testdb.SeedTenant(t, d, "ten_other")
	e.exec(`INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method, expires_at, created_at)
		VALUES ($1,$2,'test',$1,5,'INR','created','automatic',now(),now())`, ids.New(ids.Payment), other)
	cus := ids.New(ids.Customer)
	if err := d.Tenant(e.ctx, e.sc, func(tx db.Tx) error {
		enc := func(col, val string) []byte {
			b, err := v.EncryptField(e.ctx, tx, e.sc, "customers", cus, col, []byte(val))
			if err != nil {
				t.Fatal(err)
			}
			return b
		}
		_, err := tx.Exec(e.ctx, `INSERT INTO customers (id, tenant_id, environment, reference, name_enc, email_enc, phone_enc, created_at)
			VALUES ($1,$2,$3,'c-1',$4,$5,$6,$7)`, cus, e.sc.TenantID, e.sc.Environment, enc("name_enc", "Asha Rao"),
			enc("email_enc", "asha@example.com"), enc("phone_enc", "+919876543210"), now.Add(-time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	finance, auditor := user(e.sc, auth.RoleFinance), user(e.sc, auth.RoleAuditor)
	body := `{"objects":["payments","customers"],"format":"csv","from":"` + now.Add(-time.Hour).Format(time.RFC3339) + `","to":` +
		jsonNum(now.Add(time.Minute).Unix()) + `}`
	if rec := e.call(user(e.sc, auth.RoleDeveloper), http.MethodPost, "/v1/admin/exports", body); rec.Code != http.StatusForbidden {
		t.Fatalf("developer create: %d", rec.Code)
	}
	if rec := e.call(finance, http.MethodPost, "/v1/admin/exports", `{"objects":["secrets"],"format":"csv","from":0,"to":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown object: %d", rec.Code)
	}
	rec := e.call(finance, http.MethodPost, "/v1/admin/exports", body)
	var obj Object
	if err := json.Unmarshal(rec.Body.Bytes(), &obj); rec.Code != http.StatusCreated || err != nil || obj.Status != "queued" || !obj.PIIIncluded {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if rec := e.call(finance, http.MethodGet, "/v1/admin/exports/"+obj.ID+"/download", ""); rec.Code != http.StatusConflict {
		t.Fatalf("download before completion: %d", rec.Code)
	}
	if err := e.s.Build(e.ctx, e.sc, obj.ID); err != nil {
		t.Fatal(err)
	}
	got, err := e.s.Get(e.ctx, e.sc, obj.ID)
	if err != nil || got.Status != statusSucceeded || got.RowCount == nil || *got.RowCount != 4 || got.ExpiresAt == nil {
		t.Fatalf("built export %+v %v", got, err)
	}

	// The finance role holds customers:read_pii: clear values.
	rec = e.call(finance, http.MethodGet, "/v1/admin/exports/"+obj.ID+"/download", "")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/csv" ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), obj.ID+".csv") {
		t.Fatalf("download: %d %v", rec.Code, rec.Header())
	}
	recs, err := csv.NewReader(rec.Body).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 5 {
		t.Fatalf("csv rows %d: %v", len(recs), recs)
	}
	col := map[string]int{}
	for i, c := range recs[0] {
		col[c] = i
	}
	if recs[1][0] != "payment" || recs[1][col["amount"]] != "1000" || recs[2][col["description"]] != "'=cmd|' /C calc'!A0" ||
		recs[4][0] != "customer" || recs[4][col["email"]] != "asha@example.com" || recs[4][col["phone"]] != "'+919876543210" {
		t.Fatalf("contents %v", recs)
	}
	// The auditor role exports but lacks customers:read_pii: masked on the fly.
	rec = e.call(auditor, http.MethodGet, "/v1/admin/exports/"+obj.ID+"/download", "")
	recs, err = csv.NewReader(rec.Body).ReadAll()
	if err != nil || rec.Code != http.StatusOK {
		t.Fatalf("auditor download %d %v", rec.Code, err)
	}
	if recs[4][col["email"]] != "as***@example.com" || recs[4][col["name"]] != "A. R." || recs[4][col["phone"]] != "*********3210" {
		t.Fatalf("masked contents %v", recs[4])
	}
	var audits int
	if err := d.System(e.ctx, func(tx db.Tx) error {
		return tx.QueryRow(e.ctx, `SELECT count(*) FILTER (WHERE action='export.downloaded'), 0 FROM audit_events WHERE object_id=$1`,
			obj.ID).Scan(&audits, new(int))
	}); err != nil || audits != 2 {
		t.Fatalf("download audits %d %v", audits, err)
	}

	// Created without PII (auditor): the stored file is already masked.
	rec = e.call(auditor, http.MethodPost, "/v1/admin/exports", strings.Replace(body, `"csv"`, `"jsonl"`, 1))
	if err := json.Unmarshal(rec.Body.Bytes(), &obj); err != nil || obj.PIIIncluded {
		t.Fatalf("auditor create %s", rec.Body)
	}
	if err := e.s.Build(e.ctx, e.sc, obj.ID); err != nil {
		t.Fatal(err)
	}
	rec = e.call(finance, http.MethodGet, "/v1/admin/exports/"+obj.ID+"/download", "")
	b, _ := io.ReadAll(rec.Body)
	if rec.Header().Get("Content-Type") != "application/x-ndjson" || strings.Contains(string(b), "asha@example.com") ||
		!strings.Contains(string(b), `"email":"as***@example.com"`) || strings.Count(string(b), "\n") != 4 {
		t.Fatalf("jsonl export %s", b)
	}

	// List and expiry.
	rec = e.call(auditor, http.MethodGet, "/v1/admin/exports?limit=1", "")
	var list struct {
		Data    []Object `json:"data"`
		HasMore bool     `json:"has_more"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Data) != 1 || !list.HasMore || list.Data[0].ID != obj.ID {
		t.Fatalf("list %s", rec.Body)
	}
	if n, err := Expire(e.ctx, d, now.Add(8*24*time.Hour), 10); err != nil || n != 2 {
		t.Fatalf("expire %d %v", n, err)
	}
	if rec := e.call(finance, http.MethodGet, "/v1/admin/exports/"+obj.ID+"/download", ""); rec.Code != http.StatusConflict {
		t.Fatalf("download after expiry: %d", rec.Code)
	}
}

func jsonNum(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// Invoices are exported by the time they were issued, drafts not at all, and the buyer is masked for
// those who may not see personal data.
func TestInvoiceExport(t *testing.T) {
	d := testdb.New(t)
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	v := vault.New(d, kek)
	e := &env{t: t, ctx: context.Background(), d: d, v: v, sc: db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_expi"), Environment: "test"}}
	e.s = New(d, v, files.New(d, v), nil)
	e.mux = http.NewServeMux()
	e.s.Routes(e.mux)
	now := time.Now().UTC()
	// Made long ago and issued now; issued long ago; a draft.
	for n, x := range []struct {
		status string
		issued *time.Time
	}{{"issued", &now}, {"issued", ptr(now.AddDate(0, -2, 0))}, {"draft", nil}} {
		id := ids.New(ids.Invoice)
		if err := d.Tenant(e.ctx, e.sc, func(tx db.Tx) error {
			name, err := v.EncryptField(e.ctx, tx, e.sc, "invoices", id, "buyer_name_enc", []byte("Ravi Kumar"))
			if err != nil {
				return err
			}
			gstin, err := v.EncryptField(e.ctx, tx, e.sc, "invoices", id, "buyer_tax_id_enc", []byte("27AAPFU0939F1ZV"))
			if err != nil {
				return err
			}
			var number, date any
			if x.issued != nil {
				number, date = fmt.Sprintf("INV-2627-%05d", n+1), x.issued.Format(time.DateOnly)
			}
			_, err = tx.Exec(e.ctx, `INSERT INTO invoices (id, tenant_id, environment, kind, status, number, issued_at, issue_date, payment_id, currency, amount,
					taxable_amount, tax_amount, buyer_name_enc, buyer_tax_id_enc, created_at)
				VALUES ($1,$2,$3,'invoice',$4,$5,$6,$7::date,$8,'INR',11800,10000,1800,$9,$10,$11)`, id, e.sc.TenantID, e.sc.Environment, x.status, number,
				x.issued, date, ids.New(ids.Payment), name, gstin, now.AddDate(0, -3, 0))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, format := range []string{"csv", "jsonl"} {
		ex, err := e.s.Create(e.ctx, e.sc, CreateParams{Objects: []string{"invoices"}, Format: format, From: now.Add(-time.Hour), To: now.Add(time.Hour), IncludePII: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.s.Build(e.ctx, e.sc, ex.ID); err != nil {
			t.Fatal(err)
		}
		for role, want := range map[string]string{auth.RoleFinance: "Ravi Kumar", auth.RoleAuditor: "R. K."} {
			rec := e.call(user(e.sc, role), http.MethodGet, "/v1/admin/exports/"+ex.ID+"/download", "")
			body := rec.Body.String()
			if rec.Code != http.StatusOK || strings.Count(body, "INV-2627-") != 1 || !strings.Contains(body, "INV-2627-00001") || !strings.Contains(body, want) ||
				role == auth.RoleAuditor && strings.Contains(body, "27AAPFU0939F1ZV") {
				t.Errorf("%s as %s: %d %s", format, role, rec.Code, body)
			}
		}
	}
}

func ptr[T any](v T) *T { return &v }

// Requested exports are bounded: a period of at most MaxRange and at most MaxActive queued or
// running per environment. Scheduled report exports are not counted.
func TestExportLimits(t *testing.T) {
	d := testdb.New(t)
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	v := vault.New(d, kek)
	e := &env{t: t, ctx: context.Background(), d: d, v: v, sc: db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_expl"), Environment: "test"}}
	e.s = New(d, v, files.New(d, v), nil)
	e.mux = http.NewServeMux()
	e.s.Routes(e.mux)
	finance := user(e.sc, auth.RoleFinance)
	now := time.Now().UTC()
	p := CreateParams{Objects: []string{"payments"}, Format: "csv", From: now.Add(-time.Hour), To: now, CreatedBy: "usr_1"}

	long := p
	long.From = now.Add(-MaxRange - time.Hour)
	if _, err := e.s.Create(e.ctx, e.sc, long); err == nil {
		t.Fatal("export over more than a year accepted")
	}
	var first *Export
	for i := range MaxActive {
		x, err := e.s.Create(e.ctx, e.sc, p)
		if err != nil {
			t.Fatalf("export %d: %v", i, err)
		}
		if first == nil {
			first = x
		}
	}
	body := `{"objects":["payments"],"format":"csv","from":` + jsonNum(now.Add(-time.Hour).Unix()) + `,"to":` + jsonNum(now.Unix()) + `}`
	if rec := e.call(finance, http.MethodPost, "/v1/admin/exports", body); rec.Code != http.StatusTooManyRequests ||
		!strings.Contains(rec.Body.String(), `"rate_limited"`) {
		t.Fatalf("export over the limit: %d %s", rec.Code, rec.Body)
	}
	cus := ids.New(ids.Customer)
	e.exec(`INSERT INTO customers (id, tenant_id, environment, reference, created_at) VALUES ($1,$2,'test','l-1',now())`, cus, e.sc.TenantID)
	if _, err := e.s.CreateCustomerData(e.ctx, e.sc, cus, "usr_1", nil); err == nil || !strings.Contains(err.Error(), "rate_limited") {
		t.Fatalf("customer data export over the limit: %v", err)
	}
	rep := p
	rep.CreatedBy = systemReport
	if _, err := e.s.Create(e.ctx, e.sc, rep); err != nil {
		t.Fatalf("report export: %v", err)
	}
	// A completed export frees its place.
	if err := e.s.Build(e.ctx, e.sc, first.ID); err != nil {
		t.Fatal(err)
	}
	if rec := e.call(finance, http.MethodPost, "/v1/admin/exports", body); rec.Code != http.StatusCreated {
		t.Fatalf("export after one completed: %d %s", rec.Code, rec.Body)
	}
}

// exports:write alone exports nothing: a restricted key needs the read scope of each object.
func TestExportNeedsReadScopes(t *testing.T) {
	d := testdb.New(t)
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	v := vault.New(d, kek)
	e := &env{t: t, ctx: context.Background(), d: d, v: v, sc: db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_exps"), Environment: "test"}}
	e.s = New(d, v, files.New(d, v), nil)
	e.mux = http.NewServeMux()
	e.s.Routes(e.mux)
	restricted := func(scopes ...string) *auth.Principal {
		return &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "restricted", TenantID: e.sc.TenantID, Environment: e.sc.Environment, Scopes: scopes}
	}
	now := time.Now().UTC()
	body := func(objects string) string {
		return fmt.Sprintf(`{"objects":[%s],"format":"csv","from":%q,"to":%q}`, objects, now.Add(-time.Hour).Format(time.RFC3339), now.Format(time.RFC3339))
	}
	if rec := e.call(restricted(auth.ScopeExports), "POST", "/v1/admin/exports", body(`"payments"`)); rec.Code != http.StatusForbidden {
		t.Fatalf("exports:write alone: %d %s", rec.Code, rec.Body)
	}
	if rec := e.call(restricted(auth.ScopeExports, auth.ScopePaymentsRead), "POST", "/v1/admin/exports", body(`"payments","disputes"`)); rec.Code != http.StatusForbidden {
		t.Fatalf("disputes without disputes:read: %d %s", rec.Code, rec.Body)
	}
	rec := e.call(restricted(auth.ScopeExports, auth.ScopePaymentsRead), "POST", "/v1/admin/exports", body(`"payments","transfers"`))
	if rec.Code != http.StatusAccepted && rec.Code != http.StatusCreated {
		t.Fatalf("with payments:read: %d %s", rec.Code, rec.Body)
	}
	var o struct{ ID string }
	if err := json.Unmarshal(rec.Body.Bytes(), &o); err != nil || o.ID == "" {
		t.Fatalf("%v %s", err, rec.Body)
	}
	if rec := e.call(restricted(auth.ScopeExports), "GET", "/v1/admin/exports/"+o.ID+"/download", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("download without the read scope: %d %s", rec.Code, rec.Body)
	}
}
