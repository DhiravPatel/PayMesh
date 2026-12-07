package main

import (
	"slices"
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
