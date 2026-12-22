package connections

import (
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/httpx"
)

// skipCheck lets customers pay through a live connection that has not passed its connection check:
// a decision someone takes on purpose, with a reason that the audit log keeps.
type skipCheck struct {
	Skip   bool   `json:"skip_check"`
	Reason string `json:"skip_check_reason"`
}

const (
	minSkipReason = 10
	maxSkipReason = 500
)

// valid checks the request.
func (k *skipCheck) valid() error {
	k.Reason = strings.TrimSpace(k.Reason)
	switch {
	case !k.Skip && k.Reason != "":
		return apierr.Invalid("skip_check_reason", "skip_check_reason is only read with skip_check: true")
	case !k.Skip:
		return nil
	case utf8.RuneCountInString(k.Reason) < minSkipReason || utf8.RuneCountInString(k.Reason) > maxSkipReason:
		return apierr.Invalid("skip_check_reason", "say in %d to %d characters why customers may pay before the connection check has passed", minSkipReason, maxSkipReason)
	}
	return nil
}

// use is called when skipping the check lets customers in. That is as sensitive as storing live
// credentials, so a dashboard user must have re-authenticated recently.
func (k skipCheck) use(r *http.Request, now time.Time) error {
	return httpx.RequireReauth(r, now)
}

// notVerified refuses to let customers pay through a live connection whose check has not passed.
func notVerified(pending []string) error {
	msg := "customers cannot pay through a live connection before its connection check has passed"
	if len(pending) > 0 {
		msg += " (still open: " + strings.Join(pending, ", ") + ")"
	}
	msg += ": make a test payment and refund it, then enable the connection, or send skip_check with skip_check_reason"
	return apierr.New("connection_not_verified", "%s", msg).WithDetails(map[string]any{"open_checks": nonNil(pending)})
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// openChecks lists the steps of a verification that have not passed.
func openChecks(v Verification) []string {
	var out []string
	for _, k := range v.Checks {
		if k.Status != checkPassed {
			out = append(out, k.Name)
		}
	}
	return out
}

func gated(env sdk.Environment) bool { return env == sdk.EnvLive }

// skipReason is the reason to audit, or nil when the check was not skipped.
func skipReason(k skipCheck, used bool) any {
	if !used || !k.Skip {
		return nil
	}
	return k.Reason
}
