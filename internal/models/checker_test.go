package models

import "testing"

func TestExploreFindsShortestCounterexample(t *testing.T) {
	res := Explore(Spec[int]{
		Initial: []int{0},
		Next: func(s int) []Step[int] {
			if s >= 3 {
				return nil
			}
			return []Step[int]{
				{Action: "inc1", Next: s + 1},
				{Action: "inc2", Next: s + 2},
			}
		},
		Invariants: []Invariant[int]{
			{Name: "BelowThree", Check: func(s int) bool { return s < 3 }},
		},
	})
	if res.Violation == nil || res.Violation.Kind != "invariant" || res.Violation.Name != "BelowThree" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if got := len(res.Violation.Trace) - 1; got != 2 {
		t.Fatalf("expected shortest 2-step trace (0->2->3 or 0->1->3), got %d:\n%s", got, res.Violation)
	}
}

func TestExploreDetectsDeadlockAndStateLimit(t *testing.T) {
	dl := Explore(Spec[int]{
		Initial: []int{0},
		Next: func(s int) []Step[int] {
			if s == 0 {
				return []Step[int]{{Action: "stall", Next: 1}}
			}
			return nil
		},
		AllowTerminal: func(s int) bool { return s == 2 },
	})
	if dl.Violation == nil || dl.Violation.Kind != "deadlock" {
		t.Fatalf("expected deadlock, got %+v", dl)
	}

	exact := Explore(Spec[int]{
		Initial: []int{0},
		Next: func(s int) []Step[int] {
			if s < 2 {
				return []Step[int]{{Action: "inc", Next: s + 1}}
			}
			return nil
		},
		MaxStates: 3,
	})
	if exact.Violation != nil || exact.StatesExplored != 3 {
		t.Fatalf("exact MaxStates=3 should succeed, got %+v", exact)
	}

	over := Explore(Spec[int]{
		Initial: []int{0},
		Next: func(s int) []Step[int] {
			if s < 3 {
				return []Step[int]{{Action: "inc", Next: s + 1}}
			}
			return nil
		},
		MaxStates: 3,
	})
	if over.Violation == nil || over.Violation.Kind != "limit" {
		t.Fatalf("expected limit violation, got %+v", over)
	}
}
