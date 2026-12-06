package admin

import (
	"testing"

	"github.com/paymesh/paymesh/internal/routing"
)

func TestParsePolicyBody(t *testing.T) {
	in, err := parsePolicyBody([]byte(`{"name":"A","description":"d"}`))
	if err != nil || *in.Name != "A" || *in.Description != "d" || in.Draft != nil {
		t.Fatalf("params without draft: %+v %v", in, err)
	}
	in, err = parsePolicyBody([]byte(`{"name":"Doc","rules":[]}`))
	if err != nil || *in.Name != "Doc" || in.Description != nil || in.Draft == nil {
		t.Fatalf("document body: %+v %v", in, err)
	}
	for _, bad := range []string{`{"name":"x","draft":{"bogus":1}}`, `{"name":"x","rules":[],"bogus":1}`, `[1]`, `{"name":1}`} {
		if _, err := parsePolicyBody([]byte(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestDiffDecisions(t *testing.T) {
	a := routing.Decision{Strategy: "priority", Candidates: []routing.CandidateOut{{ConnectionID: "conn_a", Rank: 1}}}
	b := a
	if d := diffDecisions(a, b); len(d) != 0 {
		t.Fatalf("identical decisions differ: %v", d)
	}
	b.Candidates = nil // nil and empty are the same outcome
	a.Candidates = []routing.CandidateOut{}
	if d := diffDecisions(a, b); len(d) != 0 {
		t.Fatalf("nil vs empty: %v", d)
	}
	b.Strategy = "weighted"
	if d := diffDecisions(a, b); len(d) != 1 || d[0].Field != "strategy" {
		t.Fatalf("strategy diff: %v", d)
	}
}
