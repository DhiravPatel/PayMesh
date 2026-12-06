package risk

import (
	"context"
	"sync"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// MemoryFacts is an in-memory Facts implementation for tests, simulation and the sandbox.
type MemoryFacts struct {
	mu     sync.Mutex
	Now    func() time.Time
	events []memEvent
	lists  map[string]memList
}

type memEvent struct {
	dim, value, currency string
	amount               int64
	at                   time.Time
}

type memList struct {
	kind    string
	entries []string
}

// NewMemoryFacts creates an empty store.
func NewMemoryFacts(now func() time.Time) *MemoryFacts {
	if now == nil {
		now = time.Now
	}
	return &MemoryFacts{Now: now, lists: map[string]memList{}}
}

// RecordAttempt adds a velocity event for every dimension present in the input.
func (m *MemoryFacts) RecordAttempt(in Input) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for dim := range velocityDimensions {
		if v := in.DimensionValue(dim); v != "" {
			m.events = append(m.events, memEvent{dim, v, in.Routing.Currency, in.Routing.Amount, m.Now()})
		}
	}
}

// AddList creates or replaces a list.
func (m *MemoryFacts) AddList(name, kind string, entries ...string) error {
	norm := make([]string, 0, len(entries))
	for _, e := range entries {
		v, err := NormalizeEntry(kind, e)
		if err != nil {
			return err
		}
		norm = append(norm, v)
	}
	m.mu.Lock()
	m.lists[name] = memList{kind, norm}
	m.mu.Unlock()
	return nil
}

// Velocity implements Facts.
func (m *MemoryFacts) Velocity(_ context.Context, _ string, _ sdk.Environment, f VelocityField, value, currency string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cutoff := m.Now().Add(-f.Window)
	var n int64
	for _, e := range m.events {
		if e.dim != f.Dimension || e.value != value || e.at.Before(cutoff) {
			continue
		}
		if f.Metric == "amount" {
			if e.currency == currency {
				n += e.amount
			}
		} else {
			n++
		}
	}
	return n, nil
}

// InList implements Facts.
func (m *MemoryFacts) InList(_ context.Context, _ string, _ sdk.Environment, list, _ string, value string) (bool, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.lists[list]
	if !ok {
		return false, false, nil
	}
	for _, e := range l.entries {
		if EntryMatches(l.kind, e, value) {
			return true, true, nil
		}
	}
	return false, true, nil
}
