package fake

import (
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const IdleLimit = 30 * time.Second

func Direct(act *record.Activity, hooks *webhook.Queue) (done func()) {
	if act != nil {
		act.Settle("before a request sent straight to a fake", IdleLimit)
	}
	if hooks == nil {
		return func() {}
	}
	release := make(chan struct{})
	hooks.Push(func() { <-release })
	var once sync.Once
	return func() { once.Do(func() { close(release) }) }
}
