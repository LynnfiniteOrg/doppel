package fake

import (
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestDirectWaitsThroughTheActivitysSettle(t *testing.T) {
	act := record.NewActivity()
	var where []string
	act.SetSettle(func(w string) { where = append(where, w) })
	hooks := webhook.New(act, record.NewGate())
	defer hooks.Close()
	done := Direct(act, hooks)
	if len(where) != 1 || where[0] != "before a request sent straight to a fake" {
		t.Fatalf("settle called with %q", where)
	}
	if act.Idle() {
		t.Fatal("webhooks are not held")
	}
	done()
	if !act.WaitIdle(5 * time.Second) {
		t.Fatal("the hold was not released")
	}
	Direct(act, nil)()
	if len(where) != 2 || !act.Idle() {
		t.Fatalf("settle calls %q, idle %v", where, act.Idle())
	}
	plain := record.NewActivity()
	plain.Begin()
	go func() { time.Sleep(50 * time.Millisecond); plain.End() }()
	start := time.Now()
	Direct(plain, nil)()
	if time.Since(start) < 40*time.Millisecond {
		t.Fatal("Direct didn't wait for the fakes to be idle")
	}
}
