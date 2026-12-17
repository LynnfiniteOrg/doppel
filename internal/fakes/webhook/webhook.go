package webhook

import (
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type Queue struct {
	act  *record.Activity
	gate *record.Gate
	jobs chan func()
	done chan struct{}
	once sync.Once
}

func New(act *record.Activity, gate *record.Gate) *Queue {
	q := &Queue{act: act, gate: gate, jobs: make(chan func(), 4096), done: make(chan struct{})}
	go q.run()
	return q
}

func (q *Queue) Push(deliver func()) {
	q.act.Begin()
	q.jobs <- deliver
}

func (q *Queue) Close() {
	q.once.Do(func() { close(q.jobs) })
	<-q.done
}

func (q *Queue) run() {
	defer close(q.done)
	for deliver := range q.jobs {
		q.gate.Wait(5 * time.Second)
		deliver()
		q.act.End()
	}
}
