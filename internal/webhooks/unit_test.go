package webhooks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestSignMatchesSpecFormula(t *testing.T) {
	secret := []byte("whsec_test")
	body := []byte(`{"id":"evt_1"}`)
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("1764399600." + string(body)))
	want := "v1=" + hex.EncodeToString(m.Sum(nil))
	if got := Sign(secret, 1764399600, body); got != want {
		t.Fatalf("Sign = %s, want %s", got, want)
	}
}

func TestSignatureHeaderRotation(t *testing.T) {
	body := []byte(`{"id":"evt_1","object":"event"}`)
	now := time.Unix(1764399600, 0)
	newS, oldS := []byte("whsec_new"), []byte("whsec_old")
	h := SignatureHeader([][]byte{newS, oldS}, now.Unix(), body)
	parts := strings.Split(h, ", ")
	if len(parts) != 2 || !strings.HasPrefix(parts[0], "v1=") || !strings.HasPrefix(parts[1], "v1=") {
		t.Fatalf("header %q: want two v1 elements separated by \", \"", h)
	}
	if parts[0] != Sign(newS, now.Unix(), body) {
		t.Fatal("the active secret must sign first")
	}
	for _, s := range [][]byte{newS, oldS} {
		if err := Verify(h, "1764399600", body, s, SignatureTolerance, now); err != nil {
			t.Fatalf("verify with %s: %v", s, err)
		}
	}
	if err := Verify(h, "1764399600", body, []byte("whsec_other"), SignatureTolerance, now); !errors.Is(err, ErrSignatureInvalid) {
		t.Fatalf("wrong secret: %v", err)
	}
	// After the overlap only the new secret signs.
	single := SignatureHeader([][]byte{newS}, now.Unix(), body)
	if strings.Contains(single, ",") {
		t.Fatalf("single secret header %q", single)
	}
	if err := Verify(single, "1764399600", body, oldS, SignatureTolerance, now); err == nil {
		t.Fatal("old secret accepted after overlap")
	}
	// Tampered body and stale timestamp.
	if err := Verify(h, "1764399600", append([]byte{}, append(body, ' ')...), newS, SignatureTolerance, now); err == nil {
		t.Fatal("tampered body accepted")
	}
	if err := Verify(h, "1764399600", body, newS, SignatureTolerance, now.Add(301*time.Second)); !errors.Is(err, ErrTimestamp) {
		t.Fatalf("stale timestamp: %v", err)
	}
	if err := Verify("t=1", "1764399600", body, newS, SignatureTolerance, now); !errors.Is(err, ErrNoSignature) {
		t.Fatalf("no v1: %v", err)
	}
}

func TestNewSecretFormat(t *testing.T) {
	a, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewSecret()
	if !strings.HasPrefix(a, "whsec_") || len(a) < 40 || a == b {
		t.Fatalf("secrets %q %q", a, b)
	}
}

func TestCheckAddr(t *testing.T) {
	cases := []struct {
		ip           string
		allowed      bool // without AllowPrivate
		allowPrivate bool // with AllowPrivate
	}{
		{"93.184.216.34", true, true},
		{"8.8.8.8", true, true},
		{"2606:4700:4700::1111", true, true},
		{"169.254.169.254", false, false}, // metadata: always blocked
		{"169.254.170.2", false, false},
		{"fd00:ec2::254", false, false},
		{"100.100.100.200", false, false},
		{"::ffff:169.254.169.254", false, false},
		{"10.0.0.1", false, true},
		{"10.255.255.255", false, true},
		{"172.16.5.4", false, true},
		{"172.31.255.1", false, true},
		{"172.32.0.1", true, true},
		{"192.168.1.1", false, true},
		{"127.0.0.1", false, true},
		{"127.10.0.1", false, true},
		{"::1", false, true},
		{"::ffff:127.0.0.1", false, true},
		{"::ffff:10.0.0.1", false, true},
		{"0.0.0.0", false, true},
		{"::", false, true},
		{"100.64.0.1", false, true}, // CGNAT
		{"100.127.255.254", false, true},
		{"169.254.1.1", false, true},
		{"fe80::1", false, true},
		{"fc00::1", false, true},
		{"fd12:3456::1", false, true},
		{"224.0.0.1", false, true},
		{"ff02::1", false, true},
		{"255.255.255.255", false, true},
		{"64:ff9b::a00:1", false, true},    // NAT64 of 10.0.0.1
		{"64:ff9b::5db8:d822", true, true}, // NAT64 of 93.184.216.34
		{"2002:7f00:1::", false, true},     // 6to4 of 127.0.0.1
		{"2002:a9fe:a9fe::", false, false}, // 6to4 of 169.254.169.254
		// Other IPv4-embedding forms (review finding): IPv4-compatible and Teredo addresses are
		// refused outright, local-use NAT64 is a local network whose /96 layout is unwrapped.
		{"::7f00:1", false, false},                             // ::127.0.0.1
		{"::a9fe:a9fe", false, false},                          // ::169.254.169.254
		{"::5db8:d822", false, false},                          // ::93.184.216.34, still deprecated
		{"64:ff9b:1::a00:1", false, true},                      // local NAT64 of 10.0.0.1
		{"64:ff9b:1::a9fe:a9fe", false, false},                 // local NAT64 of the metadata address
		{"2001:0:4136:e378:8000:63bf:80ff:fffe", false, false}, // Teredo
		{"2001:4860:4860::8888", true, true},                   // outside Teredo's 2001::/32
	}
	for _, c := range cases {
		a := netip.MustParseAddr(c.ip)
		if got := checkAddr(a, false) == nil; got != c.allowed {
			t.Errorf("%s: allowed=%v, want %v", c.ip, got, c.allowed)
		}
		if got := checkAddr(a, true) == nil; got != c.allowPrivate {
			t.Errorf("%s with AllowPrivate: allowed=%v, want %v", c.ip, got, c.allowPrivate)
		}
	}
}

// fakeResolver returns answers in sequence (the last one repeats).
type fakeResolver struct {
	answers [][]netip.Addr
	calls   int
}

func (f *fakeResolver) LookupNetIP(_ context.Context, _, _ string) ([]netip.Addr, error) {
	i := min(f.calls, len(f.answers)-1)
	f.calls++
	return f.answers[i], nil
}

// TST-WHK-006: DNS rebinding after validation is blocked at dial time (the private and
// metadata address list is TestCheckAddr; create-time rejection is TestEndpointAndEventsAPI).
func TestDNSRebindingBlockedAtDial(t *testing.T) {
	res := &fakeResolver{answers: [][]netip.Addr{
		{netip.MustParseAddr("93.184.216.34")},
		{netip.MustParseAddr("127.0.0.1")}, // rebinding after validation
	}}
	g := guard{resolver: res, connectTimeout: time.Second}
	u, err := validateURL("https://merchant.example/hooks", "live", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.checkResolvable(context.Background(), u); err != nil {
		t.Fatalf("validation: %v", err)
	}
	dial := g.dialContext(&net.Dialer{Timeout: time.Second})
	if _, err := dial(context.Background(), "tcp", "merchant.example:443"); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("dial after rebinding: %v, want ErrBlockedAddress", err)
	}
	// A name resolving to one public and one private address is rejected as a whole.
	mixed := &fakeResolver{answers: [][]netip.Addr{{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.7")}}}
	g.resolver = mixed
	if err := g.checkResolvable(context.Background(), u); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("mixed answer: %v", err)
	}
	// Literal addresses never reach the resolver.
	for _, h := range []string{"169.254.169.254:80", "[::1]:443", "[::ffff:127.0.0.1]:443", "10.0.0.1:443", "localhost:443"} {
		if _, err := dial(context.Background(), "tcp", h); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("dial %s: %v", h, err)
		}
	}
}

func TestValidateURL(t *testing.T) {
	cases := []struct {
		url, env     string
		allowPrivate bool
		ok           bool
	}{
		{"https://merchant.example/hooks", "live", false, true},
		{"https://merchant.example:8443/hooks?x=1", "test", false, true},
		{"http://merchant.example/hooks", "live", false, false},
		{"http://merchant.example/hooks", "test", false, false},
		{"http://merchant.example/hooks", "test", true, false}, // http only to loopback
		{"http://127.0.0.1:3000/hooks", "test", true, true},
		{"http://localhost:3000/hooks", "test", true, true},
		{"http://localhost:3000/hooks", "test", false, false},
		{"http://127.0.0.1:3000/hooks", "live", true, false},
		{"https://user:pw@merchant.example/hooks", "live", false, false},
		{"https://merchant.example/hooks#frag", "live", false, false},
		{"ftp://merchant.example/hooks", "test", false, false},
		{"/relative", "test", false, false},
		{"https://", "test", false, false},
		{"https://merchant.example:0/", "test", false, false},
		{"https://merchant.example:99999/", "test", false, false},
		{"https://merchant.example/" + strings.Repeat("a", 2100), "test", false, false},
	}
	for _, c := range cases {
		_, err := validateURL(c.url, c.env, c.allowPrivate)
		if (err == nil) != c.ok {
			t.Errorf("validateURL(%q, %s, %v) err=%v, want ok=%v", c.url, c.env, c.allowPrivate, err, c.ok)
		}
	}
}

func TestRetrySchedule(t *testing.T) {
	mid := func() float64 { return 0.5 } // no jitter
	want := []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 5 * time.Hour, 10 * time.Hour, 10 * time.Hour, 10 * time.Hour}
	var total time.Duration
	for i, w := range want {
		got := retryDelay(i+1, mid)
		if got != w {
			t.Errorf("after attempt %d: %s, want %s", i+1, got, w)
		}
		total += got
	}
	if total < 37*time.Hour || total > 38*time.Hour {
		t.Errorf("total schedule %s, want about 38 h", total)
	}
	if got := retryDelay(12, mid); got != 10*time.Hour {
		t.Errorf("beyond the table: %s", got)
	}
	lo, hi := retryDelay(1, func() float64 { return 0 }), retryDelay(1, func() float64 { return 0.999999 })
	if lo != 48*time.Second || hi < 71*time.Second || hi > 72*time.Second {
		t.Errorf("jitter bounds %s..%s, want 48s..72s", lo, hi)
	}
	for i := 0; i < 1000; i++ {
		d := retryDelay(2, nil)
		if d < 4*time.Minute || d > 6*time.Minute {
			t.Fatalf("random jitter out of ±20%%: %s", d)
		}
	}
	if len(retrySchedule) != DefaultMaxAttempts || retrySchedule[0] != 0 {
		t.Fatal("9 attempts, the first immediately")
	}
	if scheduleAt(parseBackoff, 1) != 10*time.Second || scheduleAt(parseBackoff, 99) != 30*time.Minute {
		t.Fatal("parse backoff")
	}
	if otherBackoff(1) != 10*time.Second || otherBackoff(30) != time.Hour {
		t.Fatal("other backoff")
	}
}

func TestMatchEvent(t *testing.T) {
	cases := []struct {
		patterns []string
		typ      string
		want     bool
	}{
		{[]string{"*"}, "payment.succeeded", true},
		{[]string{"payment.*"}, "payment.succeeded", true},
		{[]string{"payment.*"}, "payment.attempt_failed", true},
		{[]string{"payment.*"}, "refund.succeeded", false},
		{[]string{"payment.*"}, "payments.succeeded", false},
		{[]string{"payment.*"}, "payment", false},
		{[]string{"refund.succeeded"}, "refund.succeeded", true},
		{[]string{"refund.succeeded"}, "refund.failed", false},
		{[]string{"refund.failed", "dispute.*"}, "dispute.closed", true},
		{[]string{"checkout_session.*"}, "checkout_session.completed", true},
		{nil, "payment.succeeded", false},
	}
	for _, c := range cases {
		if got := MatchEvent(c.patterns, c.typ); got != c.want {
			t.Errorf("MatchEvent(%v, %s) = %v", c.patterns, c.typ, got)
		}
	}
}

func TestValidatePatterns(t *testing.T) {
	got, err := validatePatterns([]string{"payment.*", "refund.succeeded", "payment.*", "*"})
	if err != nil || len(got) != 3 {
		t.Fatalf("got %v %v", got, err)
	}
	for _, bad := range [][]string{nil, {"payment.succeded"}, {"paymnt.*"}, {"Payment.succeeded"}, {"payment.**"}, {"payment.*.x"}, {""}} {
		if _, err := validatePatterns(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestEventRenderAndTypeClause(t *testing.T) {
	e := &storedEvent{ID: "evt_1", TenantID: "ten_1", Environment: "live", Type: "payment.attempt_failed", Sequence: 4,
		Payload: json.RawMessage(`{"id":"pay_1","object":"payment","note":"<b>"}`), Previous: json.RawMessage(`{"status":"processing"}`),
		Extra: json.RawMessage(`{"attempt":{"id":"att_1"},"object":"ignored"}`), CreatedAt: time.Date(2026, 11, 29, 7, 0, 0, 0, time.UTC)}
	b, err := e.render("2026-12-01").body()
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	data := got["data"].(map[string]any)
	if got["object"] != "event" || got["livemode"] != true || got["created_at"] != "2026-11-29T07:00:00.000Z" ||
		got["api_version"] != "2026-12-01" || got["sequence"].(float64) != 4 {
		t.Fatalf("envelope %s", b)
	}
	if data["object"].(map[string]any)["id"] != "pay_1" || data["attempt"] == nil || data["previous_attributes"] == nil {
		t.Fatalf("data %s", b)
	}
	if !strings.Contains(string(b), `"note":"<b>"`) || strings.HasSuffix(string(b), "\n") {
		t.Fatalf("body must be compact without HTML escaping: %s", b)
	}
	var args []any
	if c := typeClause([]string{"payment.*", "refund.succeeded"}, &args); !strings.Contains(c, "starts_with") || len(args) != 2 {
		t.Fatalf("clause %q args %v", c, args)
	}
	if c := typeClause([]string{"*"}, &args); c != "" {
		t.Fatalf("wildcard clause %q", c)
	}
}

func TestExcerptAndDedupeKey(t *testing.T) {
	long := strings.Repeat("é", 2000)
	if ex := excerpt([]byte(long)); len(ex) > responseExcerptLimit || !strings.HasPrefix(long, ex) {
		t.Fatalf("excerpt cut %d bytes", len(ex))
	}
	if ex := excerpt([]byte(`{"password":"hunter2","ok":true}`)); strings.Contains(ex, "hunter2") {
		t.Fatalf("not redacted: %s", ex)
	}
	if ex := excerpt([]byte("a\x00b")); strings.Contains(ex, "\x00") {
		t.Fatal("NUL kept")
	}
	if k := dedupeKey("", []byte("body")); !strings.HasPrefix(k, "sha256:") {
		t.Fatal(k)
	}
	if k := dedupeKey(strings.Repeat("x", 300), nil); len(k) > 80 {
		t.Fatal(k)
	}
	if k := dedupeKey(" evt_1 ", nil); k != "evt_1" {
		t.Fatal(k)
	}
}
