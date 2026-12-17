package models

import (
	"fmt"
	"strings"
)

type Step[S comparable] struct {
	Action string
	Next   S
}

type Out[S comparable] []Step[S]

func (o *Out[S]) Add(action string, next S) {
	*o = append(*o, Step[S]{Action: action, Next: next})
}

type Invariant[S comparable] struct {
	Name  string
	Check func(S) bool
}

type Violation[S comparable] struct {
	Kind  string
	Name  string
	Trace []TraceStep[S]
}

type TraceStep[S comparable] struct {
	Action string
	State  S
}

func (v *Violation[S]) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s violation %q after %d steps:\n", v.Kind, v.Name, len(v.Trace)-1)
	for i, step := range v.Trace {
		if i == 0 {
			fmt.Fprintf(&b, "  0. [init] %+v\n", step.State)
		} else {
			fmt.Fprintf(&b, "  %d. %s -> %+v\n", i, step.Action, step.State)
		}
	}
	return b.String()
}

type Spec[S comparable] struct {
	Initial       []S
	Next          func(S) []Step[S]
	Invariants    []Invariant[S]
	AllowTerminal func(S) bool
	MaxStates     int
}

type Result[S comparable] struct {
	StatesExplored      int
	TransitionsExplored int
	Violation           *Violation[S]
}

type parentEdge[S comparable] struct {
	hasParent bool
	parent    S
	action    string
}

func Explore[S comparable](spec Spec[S]) Result[S] {
	maxStates := spec.MaxStates
	if maxStates <= 0 {
		maxStates = 200000
	}
	visited := make(map[S]parentEdge[S], 1024)
	queue := make([]S, 0, 1024)

	traceOf := func(target S) []TraceStep[S] {
		var rev []TraceStep[S]
		cur := target
		for {
			edge := visited[cur]
			rev = append(rev, TraceStep[S]{Action: edge.action, State: cur})
			if !edge.hasParent {
				break
			}
			cur = edge.parent
		}
		for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
			rev[i], rev[j] = rev[j], rev[i]
		}
		return rev
	}

	checkInvariants := func(s S) *Violation[S] {
		for _, inv := range spec.Invariants {
			if !inv.Check(s) {
				return &Violation[S]{Kind: "invariant", Name: inv.Name, Trace: traceOf(s)}
			}
		}
		return nil
	}

	for _, init := range spec.Initial {
		if _, seen := visited[init]; seen {
			continue
		}
		visited[init] = parentEdge[S]{}
		queue = append(queue, init)
		if v := checkInvariants(init); v != nil {
			return Result[S]{StatesExplored: len(visited), Violation: v}
		}
	}

	transitions := 0
	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		steps := spec.Next(cur)
		if len(steps) == 0 && spec.AllowTerminal != nil && !spec.AllowTerminal(cur) {
			return Result[S]{
				StatesExplored:      len(visited),
				TransitionsExplored: transitions,
				Violation:           &Violation[S]{Kind: "deadlock", Name: "unexpected_terminal_state", Trace: traceOf(cur)},
			}
		}
		for _, st := range steps {
			transitions++
			if _, seen := visited[st.Next]; seen {
				continue
			}
			visited[st.Next] = parentEdge[S]{hasParent: true, parent: cur, action: st.Action}
			if v := checkInvariants(st.Next); v != nil {
				return Result[S]{StatesExplored: len(visited), TransitionsExplored: transitions, Violation: v}
			}
			if len(visited) > maxStates {
				return Result[S]{
					StatesExplored:      len(visited),
					TransitionsExplored: transitions,
					Violation:           &Violation[S]{Kind: "limit", Name: "max_states_exceeded", Trace: traceOf(st.Next)},
				}
			}
			queue = append(queue, st.Next)
		}
	}
	return Result[S]{StatesExplored: len(visited), TransitionsExplored: transitions}
}
