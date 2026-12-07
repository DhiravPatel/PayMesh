package auth

import (
	"bufio"
	"context"
	"crypto/sha1" //nolint:gosec // G505: the Pwned Passwords range API is keyed by SHA-1; only a 5-hex-digit prefix leaves the process
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// BreachChecker reports whether a new password appears in a corpus of breached passwords
// (ASVS V2.1.7). It fails open: when the corpus cannot be reached it reports false.
type BreachChecker interface {
	Breached(ctx context.Context, password string) bool
}

// Breach-check modes (PAYMESH_PASSWORD_BREACH_CHECK).
const (
	BreachCheckOff  = "off"
	BreachCheckHIBP = "hibp"
)

// NewBreachChecker returns the checker for a PAYMESH_PASSWORD_BREACH_CHECK mode, or nil for
// "off" (and anything else; the configuration validates the value).
func NewBreachChecker(mode string, log *slog.Logger) BreachChecker {
	if mode == BreachCheckHIBP {
		return &HIBP{Log: log}
	}
	return nil
}

// HIBP queries the Have I Been Pwned "Pwned Passwords" range API with k-anonymity: only the
// first 5 hex digits of the password's SHA-1 are sent, and the Add-Padding header makes every
// response about the same size, so neither the service nor an observer learns the password or
// whether it matched.
type HIBP struct {
	Endpoint string        // default https://api.pwnedpasswords.com/range/
	Client   *http.Client  // default http.DefaultClient
	Timeout  time.Duration // default 3s
	Log      *slog.Logger
}

// hibpMaxBody bounds a range response (padded responses are a few tens of KiB).
const hibpMaxBody = 4 << 20

// Breached implements BreachChecker.
func (h *HIBP) Breached(ctx context.Context, password string) bool {
	found, err := h.lookup(ctx, password)
	if err != nil {
		log := h.Log
		if log == nil {
			log = slog.Default()
		}
		log.WarnContext(ctx, "password breach check unavailable; password accepted without it", "check", BreachCheckHIBP, "error", err)
		return false
	}
	return found
}

func (h *HIBP) lookup(ctx context.Context, password string) (bool, error) {
	sum := sha1.Sum([]byte(password)) //nolint:gosec // G401: see the import
	hash := strings.ToUpper(hex.EncodeToString(sum[:]))
	prefix, suffix := hash[:5], hash[5:]
	endpoint, client, timeout := h.Endpoint, h.Client, h.Timeout
	if endpoint == "" {
		endpoint = "https://api.pwnedpasswords.com/range/"
	}
	if client == nil {
		client = http.DefaultClient
	}
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+prefix, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Add-Padding", "true")
	req.Header.Set("User-Agent", "paymesh-password-check")
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("range API answered %s", resp.Status)
	}
	sc := bufio.NewScanner(io.LimitReader(resp.Body, hibpMaxBody))
	for sc.Scan() {
		// SUFFIX:COUNT; padding lines have a count of 0.
		s, count, ok := strings.Cut(strings.TrimSpace(sc.Text()), ":")
		if ok && strings.EqualFold(s, suffix) {
			return strings.TrimLeft(count, "0") != "", nil
		}
	}
	return false, sc.Err()
}
