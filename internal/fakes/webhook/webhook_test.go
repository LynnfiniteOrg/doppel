package webhook

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestOneAtATimeInEmissionOrder(t *testing.T) {
	act := record.NewActivity()
	q := New(act, record.NewGate())
	var running atomic.Int32
	var mu sync.Mutex
	var order []string
	deliver := func(name string) func() {
		return func() {
			if running.Add(1) != 1 {
				t.Errorf("%s was delivered while another webhook was in flight", name)
			}
			time.Sleep(2 * time.Millisecond)
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			running.Add(-1)
		}
	}
	var want []string
	for i := 0; i < 20; i++ {
		fake := "stripe"
		if i%3 == 0 {
			fake = "sms"
		}
		name := fmt.Sprintf("%s-%d", fake, i)
		want = append(want, name)
		q.Push(deliver(name))
	}
	if !act.WaitIdle(10 * time.Second) {
		t.Fatal("the queue never went idle: pushed webhooks must count as activity")
	}
	q.Close()
	if strings.Join(order, " ") != strings.Join(want, " ") {
		t.Fatalf("delivered %v, want %v", order, want)
	}
}

func TestWaitsForTheGate(t *testing.T) {
	act, gate := record.NewActivity(), record.NewGate()
	q := New(act, gate)
	gate.Enter()
	var delivered atomic.Bool
	q.Push(func() { delivered.Store(true) })
	time.Sleep(50 * time.Millisecond)
	if delivered.Load() {
		t.Fatal("delivered during a scenario request")
	}
	gate.Leave()
	if !act.WaitIdle(10*time.Second) || !delivered.Load() {
		t.Fatal("not delivered once the request ended")
	}
	q.Close()
}
