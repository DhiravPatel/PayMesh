package admin

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/stamp"
)

// listIDPrefix prefixes blocklists.id. Lists are addressed by name in the API, so this id
// never leaves the database.
const listIDPrefix = "bl_"

var listNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

// kinds are the list kinds (risk.Kind*); a list named after a kind gets that kind implicitly,
// so the dashboard's vpa / email_domain / ip / card_bin lists need no setup call.
var kinds = map[string]bool{risk.KindVPA: true, risk.KindEmail: true, risk.KindEmailDomain: true, risk.KindPhone: true,
	risk.KindIP: true, risk.KindBIN: true, risk.KindCustomer: true, risk.KindCountry: true, risk.KindFingerprint: true}

// Entry is a list entry. Values are stored normalised. Emails, phones and VPAs are personal
// data: they are stored as a keyed lookup hash, which risk.PGFacts matches on, plus a masked
// display form, empty once the customer with that identifier was erased (09 §9.6). The other
// kinds are stored in clear: membership needs CIDR containment for IPs, a prefix for BINs and
// a domain suffix for email domains, which a hash could not support.
type Entry struct {
	ID     string `json:"id"`
	Object string `json:"object"`
	List   string `json:"list"`
	Kind   string `json:"kind"`
	// ValueMasked and Value (kept for existing clients) both show the display form.
	ValueMasked string      `json:"value_masked"`
	Value       string      `json:"value"`
	Note        string      `json:"note,omitempty"`
	ExpiresAt   *stamp.Time `json:"expires_at,omitempty"`
	CreatedBy   string      `json:"created_by,omitempty"`
	CreatedAt   stamp.Time  `json:"created_at"`
	Livemode    bool        `json:"livemode"`
}

type list struct{ id, name, kind string }

// entryPreparer computes what a hashed entry stores (*risk.PGFacts), PepperID being the
// pepper_id of the hash. Without one (other Facts implementations) entries are stored in clear
// as before.
type entryPreparer interface {
	PrepareEntry(ctx context.Context, tx db.Tx, sc db.Scope, kind, norm string) ([]byte, string, error)
	PepperID() string
}

func listName(r *http.Request) (string, error) {
	name := r.PathValue("list")
	if !listNameRe.MatchString(name) {
		return "", apierr.Param("resource_missing", "list", "no such blocklist: '%s'", name)
	}
	return name, nil
}

func findList(ctx context.Context, tx db.Tx, sc db.Scope, name string) (*list, error) {
	l := &list{name: name}
	err := tx.QueryRow(ctx, `SELECT id, kind FROM blocklists WHERE tenant_id=$1 AND environment=$2 AND name=$3`,
		sc.TenantID, sc.Environment, name).Scan(&l.id, &l.kind)
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil, nil
	}
	return l, err
}

func entryID(n int64) string { return ids.BlocklistEntry + strconv.FormatInt(n, 10) }

func parseEntryID(s string) (int64, bool) {
	n, err := strconv.ParseInt(strings.TrimPrefix(s, ids.BlocklistEntry), 10, 64)
	return n, strings.HasPrefix(s, ids.BlocklistEntry) && err == nil && n > 0
}

const entryCols = `e.id, e.value, coalesce(e.note,''), e.expires_at, coalesce(e.created_by,''), e.created_at`

func scanEntry(row interface{ Scan(...any) error }, l *list, env string) (Entry, error) {
	e := Entry{Object: "blocklist_entry", List: l.name, Kind: l.kind, Livemode: env == "live"}
	var n int64
	err := row.Scan(&n, &e.Value, &e.Note, &e.ExpiresAt, &e.CreatedBy, &e.CreatedAt)
	e.ID, e.ValueMasked = entryID(n), e.Value
	return e, err
}

// valueMatch is the SQL predicate (on alias e) and arguments selecting a list's entries of a
// normalised value: by lookup hash for hashed kinds (under either pepper during a rotation, and
// plaintext entries not converted yet), by value otherwise. next is the number of the first
// placeholder it may use.
func (s *Service) valueMatch(sc db.Scope, kind, norm string, next int) (string, []any) {
	p := `$` + strconv.Itoa(next)
	if h, ok := s.facts.(risk.ListHasher); ok && risk.HashedKind(kind) {
		return `(e.value_hash = ANY(` + p + `) OR (e.value_hash IS NULL AND e.value = $` + strconv.Itoa(next+1) + `))`,
			[]any{h.ListValueHashes(sc.TenantID, sc.Environment, kind, norm), norm}
	}
	return `e.value = ` + p, []any{norm}
}

// listEntries lists a list's entries newest first. A list that does not exist yet but is
// named after a kind lists as empty; other unknown names are 404.
func (s *Service) listEntries(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRiskRead); err != nil {
		return err
	}
	name, err := listName(r)
	if err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	var after int64
	if pg.StartingAfter != "" {
		var ok bool
		if after, ok = parseEntryID(pg.StartingAfter); !ok {
			return apierr.Invalid("starting_after", "starting_after must be a %s id", ids.BlocklistEntry)
		}
	}
	value := r.URL.Query().Get("value")
	sc := httpx.Scope(r)
	out := []Entry{}
	err = s.db.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		l, err := findList(r.Context(), tx, sc, name)
		if err != nil {
			return err
		}
		if l == nil {
			if kinds[name] {
				return nil
			}
			return apierr.Param("resource_missing", "list", "no such blocklist: '%s'", name)
		}
		sql := `SELECT ` + entryCols + ` FROM blocklist_entries e WHERE e.list_id=$1 AND e.tenant_id=$2 AND e.environment=$3`
		args := []any{l.id, sc.TenantID, sc.Environment}
		if after > 0 {
			args = append(args, after)
			sql += ` AND e.id < $` + strconv.Itoa(len(args))
		}
		if value != "" {
			norm, err := risk.NormalizeEntry(l.kind, value)
			if err != nil {
				return apierr.Invalid("value", "%s", err.Error())
			}
			pred, vals := s.valueMatch(sc, l.kind, norm, len(args)+1)
			args = append(args, vals...)
			sql += ` AND ` + pred
		}
		args = append(args, pg.Limit+1)
		rows, err := tx.Query(r.Context(), sql+` ORDER BY e.id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			e, err := scanEntry(rows, l, sc.Environment)
			if err != nil {
				return err
			}
			out = append(out, e)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	hasMore := len(out) > pg.Limit
	if hasMore {
		out = out[:pg.Limit]
	}
	next := ""
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	httpx.List(w, out, hasMore, next)
	return nil
}

type addEntryRequest struct {
	Value     string     `json:"value"`
	Note      string     `json:"note,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// Kind and Description create the list on first use when its name is not a kind.
	Kind        string `json:"kind,omitempty"`
	Description string `json:"description,omitempty"`
}

// addEntry adds (or refreshes the note and expiry of) an entry, creating the list on first
// use. Re-adding an existing value is idempotent and returns the existing entry.
func (s *Service) addEntry(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRiskWrite); err != nil {
		return err
	}
	name, err := listName(r)
	if err != nil {
		return err
	}
	var req addEntryRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if len(req.Note) > 500 {
		return apierr.Invalid("note", "note is limited to 500 characters")
	}
	if len(req.Description) > 500 {
		return apierr.Invalid("description", "description is limited to 500 characters")
	}
	// REQ-PCI-001: card numbers are refused anywhere, notes included.
	if sdk.ContainsPAN(req.Note) || sdk.ContainsPAN(req.Description) {
		return apierr.Invalid("note", "notes must not contain card numbers")
	}
	now := s.now()
	if req.ExpiresAt != nil && !req.ExpiresAt.After(now) {
		return apierr.Invalid("expires_at", "expires_at must be in the future")
	}
	if req.Kind != "" && !kinds[req.Kind] {
		return apierr.Invalid("kind", "unknown list kind %q", req.Kind)
	}
	sc := httpx.Scope(r)
	by := httpx.Principal(r).ActorID()
	var e Entry
	err = s.db.Tenant(r.Context(), sc, func(tx db.Tx) error {
		l, err := findList(r.Context(), tx, sc, name)
		if err != nil {
			return err
		}
		created := false
		if l == nil {
			kind := req.Kind
			if kind == "" && kinds[name] {
				kind = name
			}
			if kind == "" {
				return apierr.Invalid("kind", "blocklist '%s' does not exist; pass kind to create it", name)
			}
			l = &list{id: ids.New(listIDPrefix), name: name, kind: kind}
			// ON CONFLICT: a concurrent first add created it; use that one.
			if err := tx.QueryRow(r.Context(), `INSERT INTO blocklists (id, tenant_id, environment, name, kind, description)
				VALUES ($1,$2,$3,$4,$5,NULLIF($6,'')) ON CONFLICT (tenant_id, environment, name) DO UPDATE SET name=EXCLUDED.name
				RETURNING id, kind`, l.id, sc.TenantID, sc.Environment, name, kind, req.Description).Scan(&l.id, &l.kind); err != nil {
				return err
			}
			created = true
		}
		if req.Kind != "" && req.Kind != l.kind {
			return apierr.Invalid("kind", "blocklist '%s' holds %s entries", name, l.kind)
		}
		norm, err := risk.NormalizeEntry(l.kind, req.Value)
		if err != nil {
			return apierr.Invalid("value", "%s", err.Error())
		}
		var cidr any
		if l.kind == risk.KindIP {
			cidr = norm
		}
		// Personal kinds keep only the lookup hash and a masked display value; re-adding a
		// value also restores the display value of an entry erased with its customer.
		value, conflict := norm, `(list_id, value) WHERE value_hash IS NULL`
		var hash []byte
		var pepperID *string // of the hash; NULL for entries stored in clear
		if p, ok := s.facts.(entryPreparer); ok && risk.HashedKind(l.kind) {
			if hash, value, err = p.PrepareEntry(r.Context(), tx, sc, l.kind, norm); err != nil {
				return err
			}
			id := p.PepperID()
			pepperID, conflict = &id, `(list_id, value_hash) WHERE value_hash IS NOT NULL`
		}
		var inserted bool
		row := tx.QueryRow(r.Context(), `INSERT INTO blocklist_entries AS e (list_id, tenant_id, environment, value, value_hash, value_cidr, note, expires_at, created_by, pepper_id)
			VALUES ($1,$2,$3,$4,$5,$6::cidr,NULLIF($7,''),$8,$9,$10)
			ON CONFLICT `+conflict+` DO UPDATE SET value=EXCLUDED.value, note=coalesce(EXCLUDED.note, e.note), expires_at=EXCLUDED.expires_at,
				pepper_id=EXCLUDED.pepper_id
			RETURNING `+entryCols+`, (xmax = 0)`, l.id, sc.TenantID, sc.Environment, value, hash, cidr, req.Note, req.ExpiresAt, by, pepperID)
		var n int64
		e = Entry{Object: "blocklist_entry", List: l.name, Kind: l.kind, Livemode: sc.Environment == "live"}
		if err := row.Scan(&n, &e.Value, &e.Note, &e.ExpiresAt, &e.CreatedBy, &e.CreatedAt, &inserted); err != nil {
			return err
		}
		e.ID, e.ValueMasked = entryID(n), e.Value
		action := "blocklist.entry_added"
		if !inserted {
			action = "blocklist.entry_updated"
		}
		// The value itself stays out of the audit log: most kinds are personal data (VPA,
		// email, phone, IP) and the entry id identifies it.
		return writeAudit(r.Context(), tx, auditEvent(r, action, "blocklist_entry", e.ID,
			map[string]any{"list": name, "kind": l.kind, "list_created": created, "expires_at": e.ExpiresAt}))
	})
	if err != nil {
		return err
	}
	httpx.Created(w, e)
	return nil
}

// DeletedEntry is the response of a delete.
type DeletedEntry struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Deleted bool   `json:"deleted"`
}

func (s *Service) deleteEntry(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRiskWrite); err != nil {
		return err
	}
	name, err := listName(r)
	if err != nil {
		return err
	}
	raw := r.PathValue("entry_id")
	n, ok := parseEntryID(raw)
	if !ok {
		return apierr.Missing("blocklist_entry", raw)
	}
	sc := httpx.Scope(r)
	err = s.db.Tenant(r.Context(), sc, func(tx db.Tx) error {
		l, err := findList(r.Context(), tx, sc, name)
		if err != nil {
			return err
		}
		if l == nil {
			return apierr.Missing("blocklist_entry", raw)
		}
		tag, err := tx.Exec(r.Context(), `DELETE FROM blocklist_entries WHERE id=$1 AND list_id=$2 AND tenant_id=$3 AND environment=$4`,
			n, l.id, sc.TenantID, sc.Environment)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apierr.Missing("blocklist_entry", raw)
		}
		return writeAudit(r.Context(), tx, auditEvent(r, "blocklist.entry_removed", "blocklist_entry", raw,
			map[string]any{"list": name, "kind": l.kind}))
	})
	if err != nil {
		return err
	}
	httpx.OK(w, DeletedEntry{ID: raw, Object: "blocklist_entry", Deleted: true})
	return nil
}
