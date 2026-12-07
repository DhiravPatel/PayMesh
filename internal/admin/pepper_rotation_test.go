package admin

import (
	"testing"

	"github.com/paymesh/paymesh/internal/pepper"
	"github.com/paymesh/paymesh/internal/risk"
)

// During a secret pepper rotation the blocklist API finds an entry hashed under the previous
// pepper by its value, and adding the value again returns that entry, re-keyed, instead of a
// second one.
func TestBlocklistEntriesDuringPepperRotation(t *testing.T) {
	h := newHarness(t)
	oldPep, newPep := []byte("admin-old-pepper-0123456789abcdef"), []byte("admin-new-pepper-0123456789abcdef")
	h.svc.facts = &risk.PGFacts{DB: h.d, Pepper: oldPep}
	code, e1 := h.do(h.key, "POST", "/v1/admin/blocklists/vpa/entries", map[string]any{"value": "fraud@okbank"})
	if code != 201 || h.count(`SELECT count(*) FROM blocklist_entries WHERE pepper_id = $1`, pepper.ID(oldPep)) != 1 {
		t.Fatalf("add under the old pepper: %d %v", code, e1)
	}
	h.svc.facts = &risk.PGFacts{DB: h.d, Pepper: newPep, PreviousPepper: oldPep}
	code, out := h.do(h.key, "GET", "/v1/admin/blocklists/vpa/entries?value=Fraud@okbank", nil)
	if data, _ := out["data"].([]any); code != 200 || len(data) != 1 {
		t.Fatalf("listing by value during the rotation: %d %v", code, out)
	}
	code, e2 := h.do(h.key, "POST", "/v1/admin/blocklists/vpa/entries", map[string]any{"value": "fraud@okbank", "note": "again"})
	if code != 201 || e2["id"] != e1["id"] {
		t.Fatalf("re-adding during the rotation: %d %v, first entry %v", code, e2, e1["id"])
	}
	if h.count(`SELECT count(*) FROM blocklist_entries WHERE value_hash IS NOT NULL`) != 1 ||
		h.count(`SELECT count(*) FROM blocklist_entries WHERE pepper_id = $1`, pepper.ID(newPep)) != 1 {
		t.Fatal("the entry was duplicated or not re-keyed")
	}
}
