package scenario

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/vault"
)

type logCapture struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (c *logCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.b.Write(p)
}

func (c *logCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.b.String()
}

var (
	// Card numbers: 13–19 digits, optionally grouped by spaces or dashes, with a card-network
	// leading digit (2–6, 8: Mastercard 2-series, Amex, Visa, Mastercard, Discover/RuPay, RuPay 8x).
	panRe = regexp.MustCompile(`(?:^|[^0-9A-Za-z])([2-68](?:[ -]?[0-9]){12,18})(?:[^0-9A-Za-z]|$)`)
	// A full VPA: handle@psp, where the psp has no dot (an e-mail domain has one). Masked VPAs
	// ("su****@sandbox") have no handle characters directly before the @.
	vpaRe = regexp.MustCompile(`[A-Za-z0-9._-]{1,256}@[A-Za-z][A-Za-z0-9]{1,63}(?:[^A-Za-z0-9.@]|$)`)
	// Credential shapes that must never be logged whatever their value.
	credRe = regexp.MustCompile(`\b(?:whsec_[A-Za-z0-9_]{8,}|(?:sk|rk|pk)_(?:test|live)_[A-Za-z0-9]{12,})`)
)

func luhn(digits string) bool {
	sum, double := 0, false
	for i := len(digits) - 1; i >= 0; i-- {
		d := int(digits[i] - '0')
		if double {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return sum%10 == 0
}

// findPANs returns Luhn-valid card-number-shaped digit runs.
func findPANs(s string) []string {
	var out []string
	for _, m := range panRe.FindAllStringSubmatch(s, -1) {
		d := strings.NewReplacer(" ", "", "-", "").Replace(m[1])
		if len(d) >= 13 && len(d) <= 19 && luhn(d) {
			out = append(out, m[1])
		}
	}
	return out
}

func TestLogScanners(t *testing.T) {
	for s, want := range map[string]bool{
		"card 4111111111111111 x": true, "pan=4111-1111-1111-1111": true, "5500 0000 0000 0004.": true,
		"ts 1767225600000": false, "4111111111111112": false, "id pay_01J4111111111111111ABC": false,
	} {
		if got := len(findPANs(s)) > 0; got != want {
			t.Errorf("findPANs(%q) = %v", s, got)
		}
	}
	for s, want := range map[string]bool{
		`"vpa":"success@sandbox"`: true, "payer asha.rao@okhdfcbank paid": true, `"vpa":"su****@sandbox"`: false,
		"mail asha@example.com": false, "conn_x@1": false,
	} {
		if got := vpaRe.MatchString(s); got != want {
			t.Errorf("vpa %q = %v", s, got)
		}
	}
}

// logAudit implements TST-SEC-003 inside TestScenarios (so the suite runs once): logs captured
// across the whole scenario suite (every file in test/scenarios, whatever another change adds
// there) contain no secret (stored credential values, webhook signing secrets, API key shapes,
// the vault key, the pepper), no PAN-shaped Luhn-valid number and no full VPA (store_payer_vpa
// is off in every scenario tenant). Engine, webhook, job and registry logs go to Options.Log;
// anything logging through slog.Default (the sandbox adapter has no logger of its own) is
// captured too.
type logAudit struct {
	d       *db.DB
	v       *vault.Vault
	logs    logCapture
	log     *slog.Logger
	pepper  []byte
	secrets map[string]string
	ran     int
}

func newLogAudit(t *testing.T, d *db.DB, v *vault.Vault, key []byte) *logAudit {
	a := &logAudit{d: d, v: v, pepper: []byte("scenario-sec003-pepper-0123456789abcdef")}
	h := slog.NewJSONHandler(&a.logs, &slog.HandlerOptions{Level: slog.LevelDebug})
	prev := slog.Default()
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(prev) })
	a.log = slog.New(h)
	a.secrets = map[string]string{"pepper": string(a.pepper), "kek": string(key), "kek-b64": base64.StdEncoding.EncodeToString(key),
		"kek-hex": hex.EncodeToString(key)}
	return a
}

// options wires the capture into a run.
func (a *logAudit) options(o Options) Options {
	o.Log, o.Pepper = a.log, a.pepper
	return o
}

// collect decrypts every credential the run stored (connection webhook secrets, the merchant
// endpoint's signing secret) so the final scan looks for the exact values.
func (a *logAudit) collect(t *testing.T, name string, rep *Report) {
	t.Helper()
	a.ran++
	if rep == nil || rep.TenantID == "" {
		return
	}
	ctx := context.Background()
	type ref struct{ env, ot, oid, field string }
	var refs []ref
	if err := a.d.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT environment, owner_type, owner_id, field_name FROM secrets
			WHERE tenant_id = $1 AND status <> 'destroyed'`, rep.TenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r ref
			if err := rows.Scan(&r.env, &r.ot, &r.oid, &r.field); err != nil {
				return err
			}
			refs = append(refs, r)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	for _, r := range refs {
		sc := db.Scope{TenantID: rep.TenantID, Environment: r.env}
		if err := a.d.TenantRead(ctx, sc, func(tx db.Tx) error {
			vs, err := a.v.GetSecretVersions(ctx, tx, vault.SecretRef{Scope: sc, OwnerType: r.ot, OwnerID: r.oid}, r.field)
			for i, s := range vs {
				a.secrets[name+"/"+r.oid+"/"+r.field+"#"+string(rune('0'+i))] = s.Reveal()
				s.Close()
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// check scans everything logged by the runs.
func (a *logAudit) check(t *testing.T) {
	t.Helper()
	if a.ran == 0 {
		return
	}
	out := a.logs.String()
	t.Logf("TST-SEC-003: %d scenario runs, %d log bytes, %d secret values checked", a.ran, len(out), len(a.secrets))
	// A whole suite always logs; one or two filtered scenarios (go test -run
	// 'TestScenarios/name') may legitimately log nothing, so the wiring check needs a few runs.
	const wiringRuns = 10
	switch {
	case len(out) == 0 && a.ran >= wiringRuns:
		t.Error("TST-SEC-003: nothing was logged: the capture is not wired")
	case len(out) == 0:
		t.Logf("TST-SEC-003: %d runs logged nothing; capture wiring is checked from %d runs", a.ran, wiringRuns)
	}
	snippet := func(i int) string {
		lo, hi := max(i-120, 0), min(i+120, len(out))
		return out[lo:hi]
	}
	for name, s := range a.secrets {
		if len(s) < 8 {
			continue
		}
		if i := strings.Index(out, s); i >= 0 {
			t.Errorf("TST-SEC-003: log contains secret %s: …%s…", name, snippet(i))
		}
	}
	if loc := credRe.FindStringIndex(out); loc != nil {
		t.Errorf("TST-SEC-003: log contains a credential-shaped value: …%s…", snippet(loc[0]))
	}
	if pans := findPANs(out); len(pans) > 0 {
		t.Errorf("TST-SEC-003: log contains PAN-shaped numbers: %v", pans)
	}
	if loc := vpaRe.FindStringIndex(out); loc != nil {
		t.Errorf("TST-SEC-003: log contains a full VPA: …%s…", snippet(loc[0]))
	}
}
