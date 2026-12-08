package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/webhooks"
)

// apiClient talks to a PayMesh instance with a secret API key. The CLI commands that
// change state go through the public API so they get the same validation, idempotency and
// audit trail as any other client.
type apiClient struct {
	base string
	key  string
	http *http.Client
}

func apiFlags(fs *flag.FlagSet) (base, key *string) {
	defBase := os.Getenv("PAYMESH_API_BASE")
	if defBase == "" {
		defBase = os.Getenv("PAYMESH_PUBLIC_BASE_URL")
	}
	if defBase == "" {
		defBase = "http://localhost:8080"
	}
	base = fs.String("api-base", defBase, "PayMesh base URL (PAYMESH_API_BASE or PAYMESH_PUBLIC_BASE_URL)")
	key = fs.String("api-key", "", "secret API key (default PAYMESH_API_KEY, then PAYMESH_SECRET_KEY)")
	return
}

func newAPIClient(base, key string) (*apiClient, error) {
	if key == "" {
		key = os.Getenv("PAYMESH_API_KEY")
	}
	if key == "" {
		key = os.Getenv("PAYMESH_SECRET_KEY") // the name the quickstart and the SDK samples use
	}
	if key == "" {
		return nil, errors.New("a secret API key is required: set PAYMESH_SECRET_KEY (or PAYMESH_API_KEY), or pass --api-key")
	}
	if !isHTTPURL(base) {
		return nil, fmt.Errorf("invalid --api-base %q: give a URL such as http://localhost:8080", base)
	}
	return &apiClient{base: strings.TrimRight(base, "/"), key: key, http: &http.Client{Timeout: 60 * time.Second}}, nil
}

func isHTTPURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https")
}

// apiError is a non-2xx answer of the API.
type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return e.msg }

// permanent reports whether sending the same request again cannot help.
func (e *apiError) permanent() bool {
	return e.status/100 == 4 && e.status != http.StatusTooManyRequests && e.status != http.StatusRequestTimeout
}

func newAPIError(status int, body []byte) *apiError {
	var e struct {
		Error struct {
			Code, Message, Param string
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) != nil || e.Error.Code == "" {
		return &apiError{status, fmt.Sprintf("HTTP %d (is --api-base a PayMesh server?)", status)}
	}
	msg := e.Error.Code + ": " + e.Error.Message
	if e.Error.Param != "" {
		msg += " (" + e.Error.Param + ")"
	}
	return &apiError{status, msg}
}

// unreachable explains a request that got no answer.
func (c *apiClient) unreachable(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return fmt.Errorf("cannot reach PayMesh at %s: %w (set --api-base or PAYMESH_API_BASE if it runs elsewhere)", c.base, err)
}

func newIdempotencyKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// do sends a request; POSTs carry a fresh Idempotency-Key. Non-2xx responses become errors with
// the API's error message.
func (c *apiClient) do(ctx context.Context, method, path string, body any, headers map[string]string) (json.RawMessage, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("User-Agent", "paymesh-cli/"+version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method == http.MethodPost {
		req.Header.Set("Idempotency-Key", newIdempotencyKey())
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, c.unreachable(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, newAPIError(resp.StatusCode, b)
	}
	return b, nil
}

func printJSON(b json.RawMessage) error {
	var out bytes.Buffer
	if err := json.Indent(&out, b, "", "  "); err != nil {
		_, err = os.Stdout.Write(b)
		return err
	}
	out.WriteByte('\n')
	_, err := out.WriteTo(os.Stdout)
	return err
}

// readJSONArg reads a JSON document from a file path, or stdin for "-".
func readJSONArg(path string) (json.RawMessage, error) {
	var b []byte
	var err error
	if path == "-" {
		b, err = io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	} else {
		b, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, err
	}
	if !json.Valid(b) {
		return nil, fmt.Errorf("%s is not valid JSON", path)
	}
	return b, nil
}

// apiCommand builds a verb that runs fn with a client and exactly nArgs positional arguments.
func apiCommand(name, synopsis string, nArgs int, fn func(ctx context.Context, c *apiClient, args []string) error) func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error {
		fs := newFlags(name, synopsis)
		base, key := apiFlags(fs)
		if err := parseFlags(fs, args); err != nil {
			return err
		}
		if fs.NArg() < nArgs {
			fs.Usage()
			return errUsage
		}
		if err := maxArgs(fs, nArgs); err != nil {
			return err
		}
		c, err := newAPIClient(*base, *key)
		if err != nil {
			return err
		}
		return fn(ctx, c, fs.Args())
	}
}

func cmdConnection(ctx context.Context, args []string) error {
	return subcommand(ctx, "connection", args, map[string]func(context.Context, []string) error{
		"list": apiCommand("connection list", "", 0, func(ctx context.Context, c *apiClient, _ []string) error {
			b, err := c.do(ctx, http.MethodGet, "/v1/admin/connections?limit=100", nil, nil)
			if err != nil {
				return err
			}
			return printJSON(b)
		}),
		"add": apiCommand("connection add", "<connection.json | ->", 1, func(ctx context.Context, c *apiClient, a []string) error {
			body, err := readJSONArg(a[0])
			if err != nil {
				return err
			}
			b, err := c.do(ctx, http.MethodPost, "/v1/admin/connections", body, nil)
			if err != nil {
				return err
			}
			return printJSON(b)
		}),
		"validate": apiCommand("connection validate", "<conn_...>", 1, func(ctx context.Context, c *apiClient, a []string) error {
			b, err := c.do(ctx, http.MethodPost, "/v1/admin/connections/"+url.PathEscape(a[0])+"/validate", map[string]any{}, nil)
			if err != nil {
				return err
			}
			return printJSON(b)
		}),
		"rotate": apiCommand("connection rotate", "<conn_...> <credentials.json | ->", 2, func(ctx context.Context, c *apiClient, a []string) error {
			body, err := readJSONArg(a[1])
			if err != nil {
				return err
			}
			// The file may be the credentials alone or the request body {"credentials": {...}}.
			var m map[string]json.RawMessage
			if json.Unmarshal(body, &m) == nil && m["credentials"] == nil {
				if body, err = json.Marshal(map[string]any{"credentials": body}); err != nil {
					return err
				}
			}
			b, err := c.do(ctx, http.MethodPost, "/v1/admin/connections/"+url.PathEscape(a[0])+"/rotate_credentials", body, nil)
			if err != nil {
				return err
			}
			return printJSON(b)
		}),
	})
}

func cmdRouting(ctx context.Context, args []string) error {
	policyPost := func(verb string) func(context.Context, []string) error {
		return apiCommand("routing "+verb, "<rtp_...>", 1, func(ctx context.Context, c *apiClient, a []string) error {
			b, err := c.do(ctx, http.MethodPost, "/v1/admin/routing_policies/"+url.PathEscape(a[0])+"/"+verb, map[string]any{}, nil)
			if err != nil {
				return err
			}
			return printJSON(b)
		})
	}
	return subcommand(ctx, "routing", args, map[string]func(context.Context, []string) error{
		"validate": policyPost("validate"),
		"activate": policyPost("activate"),
		"simulate": apiCommand("routing simulate", "<simulation.json | ->", 1, func(ctx context.Context, c *apiClient, a []string) error {
			body, err := readJSONArg(a[0])
			if err != nil {
				return err
			}
			b, err := c.do(ctx, http.MethodPost, "/v1/admin/routing/simulate", body, nil)
			if err != nil {
				return err
			}
			return printJSON(b)
		}),
		"replay": apiCommand("routing replay", "<rtd_...>", 1, func(ctx context.Context, c *apiClient, a []string) error {
			b, err := c.do(ctx, http.MethodPost, "/v1/admin/routing/decisions/"+url.PathEscape(a[0])+"/replay", map[string]any{}, nil)
			if err != nil {
				return err
			}
			return printJSON(b)
		}),
	})
}

func cmdPayments(ctx context.Context, args []string) error {
	return subcommand(ctx, "payments", args, map[string]func(context.Context, []string) error{
		"get": apiCommand("payments get", "<pay_...>", 1, func(ctx context.Context, c *apiClient, a []string) error {
			b, err := c.do(ctx, http.MethodGet, "/v1/payments/"+url.PathEscape(a[0])+"?expand[]=attempts&expand[]=refunds", nil, nil)
			if err != nil {
				return err
			}
			return printJSON(b)
		}),
		"list": apiCommand("payments list", "", 0, func(ctx context.Context, c *apiClient, _ []string) error {
			b, err := c.do(ctx, http.MethodGet, "/v1/payments?limit=20", nil, nil)
			if err != nil {
				return err
			}
			return printJSON(b)
		}),
		"sync": apiCommand("payments sync", "<pay_...>", 1, func(ctx context.Context, c *apiClient, a []string) error {
			b, err := c.do(ctx, http.MethodPost, "/v1/payments/"+url.PathEscape(a[0])+"/sync", map[string]any{}, nil)
			if err != nil {
				return err
			}
			return printJSON(b)
		}),
	})
}

// triggers map an event type to a sandbox payment that produces it (test environment only).
// Every key is a type of the event catalogue (internal/webhooks.EventTypes; see client_test.go).
var triggers = map[string]struct {
	scenario string
	amount   int64
	refund   bool
}{
	"payment.succeeded":       {"instant_success", 10000, false},
	"payment.failed":          {"decline", 10001, false},
	"payment.requires_action": {"success_after_action", 10000, false},
	"payment.processing":      {"delayed_success", 10003, false},
	"refund.created":          {"instant_success", 10000, true},
	"refund.succeeded":        {"instant_success", 10000, true},
}

// cmdTrigger emits a real event by creating a sandbox payment with a scenario that produces it,
// so the event flows through the outbox and webhook delivery like production events.
func cmdTrigger(ctx context.Context, args []string) error {
	names := make([]string, 0, len(triggers))
	for k := range triggers {
		names = append(names, k)
	}
	sort.Strings(names)
	fs := newFlags("trigger", "<event-type> [flags]\nEvent types: "+strings.Join(names, ", "))
	base, key := apiFlags(fs)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := maxArgs(fs, 1); err != nil {
		return err
	}
	event := fs.Arg(0)
	t, ok := triggers[event]
	if !ok {
		if event != "" {
			fmt.Fprintf(fs.Output(), "cannot trigger %q\n", event)
		}
		fs.Usage()
		return errUsage
	}
	c, err := newAPIClient(*base, *key)
	if err != nil {
		return err
	}
	if !strings.Contains(c.key, "_test_") {
		return errors.New("trigger works only with test-environment keys")
	}
	pay := map[string]any{"amount": t.amount, "currency": "INR", "order_id": "trigger_" + strconv.FormatInt(time.Now().UnixNano(), 36),
		"payment_method": map[string]any{"type": "upi", "upi": map[string]any{"flow": "intent"}}, "confirm": true,
		"description": "paymesh trigger " + event}
	b, err := c.do(ctx, http.MethodPost, "/v1/payments", pay, map[string]string{"PayMesh-Sandbox-Scenario": t.scenario})
	if err != nil {
		return err
	}
	var p struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	_ = json.Unmarshal(b, &p)
	stdout("payment %s (%s)\n", p.ID, p.Status)
	if t.refund {
		rb, err := c.do(ctx, http.MethodPost, "/v1/payments/"+url.PathEscape(p.ID)+"/refunds", map[string]any{"reason": "requested_by_customer"}, nil)
		if err != nil {
			return err
		}
		var r struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		}
		_ = json.Unmarshal(rb, &r)
		stdout("refund %s (%s)\n", r.ID, r.Status)
	}
	return nil
}

// cmdListen relays events to a local URL (07 §7.3). It reads the authenticated Server-Sent
// Events stream (an outbound connection from the developer's machine, so no tunnel is needed)
// and re-signs each event with a local secret in the PayMesh-Signature format, so the
// developer's webhook handler verifies it exactly like production deliveries.
func cmdListen(ctx context.Context, args []string) error {
	fs := newFlags("listen", "--forward-to <url> [--events payment.*,refund.*]")
	base, key := apiFlags(fs)
	forward := fs.String("forward-to", "", "local URL receiving the events (required)")
	events := fs.String("events", "", "comma-separated event types or wildcards (default: all)")
	secret := fs.String("secret", "", "signing secret for forwarded events (default: generated and printed)")
	if err := parseOnlyFlags(fs, args); err != nil {
		return err
	}
	if *forward == "" {
		fs.Usage()
		return errUsage
	}
	if !isHTTPURL(*forward) {
		return &exitError{code: 2, msg: fmt.Sprintf("listen: --forward-to %q must be a URL such as http://localhost:3000/webhooks", *forward)}
	}
	q, err := eventFilter(*events)
	if err != nil {
		return err
	}
	c, err := newAPIClient(*base, *key)
	if err != nil {
		return err
	}
	sec := *secret
	if sec == "" {
		b := make([]byte, 24)
		_, _ = rand.Read(b)
		sec = "whsec_cli_" + hex.EncodeToString(b)
	}
	fmt.Fprintf(os.Stderr, "Forwarding events to %s\nSigning secret for this session: %s\n", *forward, sec)
	backoff := time.Second
	var lastID string
	for {
		connected := func() {
			backoff = time.Second
			fmt.Fprintf(os.Stderr, "Connected to %s, waiting for events (Ctrl+C stops)\n", c.base)
		}
		err := c.stream(ctx, q, lastID, connected, func(id string, data []byte) {
			lastID = id
			forwardEvent(ctx, *forward, sec, id, data)
		})
		if ctx.Err() != nil {
			return nil
		}
		var ae *apiError
		if errors.As(err, &ae) && ae.permanent() {
			return err // a wrong key or URL does not get better by retrying
		}
		fmt.Fprintf(os.Stderr, "stream interrupted (%v); reconnecting in %s\n", err, backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// eventFilter turns --events into the query of the event stream. A type that does not exist is
// refused: the stream would stay silent without a hint.
func eventFilter(events string) (url.Values, error) {
	q := url.Values{}
	for p := range strings.SplitSeq(events, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !slices.ContainsFunc(webhooks.EventTypes, func(t string) bool { return webhooks.MatchEvent([]string{p}, t) }) {
			return nil, &exitError{code: 2, msg: fmt.Sprintf("listen: no event type matches %q (docs/guides/webhooks.md lists them; use quotes around *)", p)}
		}
		q.Add("types[]", p)
	}
	return q, nil
}

// stream reads GET /v1/events/stream until it ends, calling open once connected and fn for each
// event.
func (c *apiClient) stream(ctx context.Context, q url.Values, lastID string, open func(), fn func(id string, data []byte)) error {
	u := c.base + "/v1/events/stream"
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Accept", "text/event-stream")
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := (&http.Client{}).Do(req) // no timeout: the stream is long-lived
	if err != nil {
		return c.unreachable(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return newAPIError(resp.StatusCode, b)
	}
	open()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	var id string
	var data bytes.Buffer
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if data.Len() > 0 {
				fn(id, bytes.Clone(data.Bytes()))
			}
			id = ""
			data.Reset()
		case strings.HasPrefix(line, ":"):
			// heartbeat comment
		case strings.HasPrefix(line, "id:"):
			id = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
		case strings.HasPrefix(line, "data:"):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

func forwardEvent(ctx context.Context, target, secret, id string, body []byte) {
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "."))
	m.Write(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		fmt.Fprintf(os.Stderr, "  %s → invalid target: %v\n", id, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("PayMesh-Signature", "v1="+hex.EncodeToString(m.Sum(nil)))
	req.Header.Set("PayMesh-Timestamp", ts)
	req.Header.Set("PayMesh-Event-Id", id)
	req.Header.Set("User-Agent", "paymesh-cli/"+version)
	var ev struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(body, &ev)
	start := time.Now()
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "  %-28s %s → error: %v\n", ev.Type, id, err)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	fmt.Fprintf(os.Stderr, "  %-28s %s → %d (%s)\n", ev.Type, id, resp.StatusCode, time.Since(start).Round(time.Millisecond))
}
