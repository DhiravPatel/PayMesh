package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/paymesh/paymesh/internal/webhooks"
)

// `paymesh trigger <event-type>` must offer only real event types: a webhook endpoint can
// subscribe only to types of the catalogue.
func TestTriggerEventsAreInTheCatalogue(t *testing.T) {
	for event := range triggers {
		if !slices.Contains(webhooks.EventTypes, event) {
			t.Errorf("trigger %q is not an event type of internal/webhooks.EventTypes", event)
		}
	}
}

// The quickstart exports PAYMESH_SECRET_KEY, so the CLI accepts it; PAYMESH_API_KEY wins.
func TestAPIClientKeySources(t *testing.T) {
	t.Setenv("PAYMESH_API_KEY", "")
	t.Setenv("PAYMESH_SECRET_KEY", "")
	if _, err := newAPIClient("http://localhost:8080", ""); err == nil || !strings.Contains(err.Error(), "PAYMESH_SECRET_KEY") {
		t.Fatalf("no key: %v", err)
	}
	t.Setenv("PAYMESH_SECRET_KEY", "secret")
	if c, err := newAPIClient("http://localhost:8080", ""); err != nil || c.key != "secret" {
		t.Fatalf("PAYMESH_SECRET_KEY: %v %v", c, err)
	}
	t.Setenv("PAYMESH_API_KEY", "api")
	if c, err := newAPIClient("http://localhost:8080", ""); err != nil || c.key != "api" {
		t.Fatalf("PAYMESH_API_KEY: %v %v", c, err)
	}
	if _, err := newAPIClient("localhost:8080", "k"); err == nil {
		t.Fatal("a base without a scheme was accepted")
	}
}

func TestListenEventFilter(t *testing.T) {
	q, err := eventFilter("payment.*, refund.succeeded,")
	if err != nil || !slices.Equal(q["types[]"], []string{"payment.*", "refund.succeeded"}) {
		t.Fatalf("%v %v", q, err)
	}
	if _, err := eventFilter("payment.paid"); err == nil {
		t.Fatal("an unknown event type was accepted")
	}
}

// A refused key ends `paymesh listen` with the API's message instead of retrying forever.
func TestListenStopsOnRefusal(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if got := r.URL.Query()["types[]"]; !slices.Equal(got, []string{"payment.*"}) {
			t.Errorf("types[] = %v", got)
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":"authentication_failed","message":"The API key is not valid."}}`))
	}))
	defer srv.Close()
	err := cmdListen(context.Background(), []string{"--api-base", srv.URL, "--api-key", "x", "--forward-to", "http://localhost:1/", "--events", "payment.*"})
	if err == nil || !strings.Contains(err.Error(), "The API key is not valid.") || calls.Load() != 1 {
		t.Fatalf("%d calls, error %v", calls.Load(), err)
	}
}

// Wrong usage exits with status 2 and never runs the command.
func TestUsageExitCodes(t *testing.T) {
	for _, c := range []struct {
		args string
		want int
	}{
		{"help", 0}, {"help backup create", 0}, {"backup -h", 0}, {"trigger -h", 0}, {"sandbox start -h", 0},
		{"nope", 2}, {"help nope", 2}, {"version --nope", 2}, {"version extra", 2}, {"doctor extra", 2},
		{"migrate status junk", 2}, {"verify invariants junk", 2}, {"keys rotate-dek", 2}, {"audit anchor junk", 2},
		{"trigger", 2}, {"trigger payment.nope", 2}, {"trigger --api-base http://localhost:1 payment.succeeded extra", 2},
		{"payments list extra", 2}, {"listen", 2}, {"listen --forward-to localhost:3000", 2},
		{"listen --forward-to http://localhost:3000 --events nope.*", 2},
		{"sandbox clock advance 2days --tenant ten_x", 2}, {"sandbox clock show extra --tenant ten_x", 2},
	} {
		if got := run(strings.Fields(c.args)); got != c.want {
			t.Errorf("paymesh %s: exit %d, want %d", c.args, got, c.want)
		}
	}
}
