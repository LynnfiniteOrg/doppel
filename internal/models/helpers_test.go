package models

import "testing"

const deadlock = "unexpected_terminal_state"

func replays[S comparable](t *testing.T, label string, res Result[S], kind, name string) {
	t.Helper()
	if res.Violation == nil || res.Violation.Kind != kind || res.Violation.Name != name {
		t.Fatalf("expected %s to give %s violation %q, got %+v", label, kind, name, res.Violation)
	}
	if len(res.Violation.Trace) < 2 {
		t.Fatalf("expected %s violation trace length >= 2, got %d", label, len(res.Violation.Trace))
	}
	t.Logf("%s counterexample:\n%s", label, res.Violation)
}

func holds[S comparable](t *testing.T, protocol string, res Result[S], floor int) {
	t.Helper()
	if res.Violation != nil {
		t.Fatalf("fixed %s protocol violated:\n%s", protocol, res.Violation)
	}
	if res.StatesExplored < floor {
		t.Fatalf("too few states explored (%d); model may be vacuous", res.StatesExplored)
	}
	t.Logf("verified %d states, %d transitions", res.StatesExplored, res.TransitionsExplored)
}
