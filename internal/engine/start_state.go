package engine

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/state"
)

type pendingStarter interface {
	StartPending(context.Context, string, io.Writer) (state.Running, func() error, error)
}

type stateStartup struct {
	running state.Running
	ready   chan struct{}
	err     error
	abort   context.CancelCauseFunc
}

func (s *stateStartup) wait() error {
	if s.ready != nil {
		<-s.ready
	}
	if s.err != nil {
		return fmt.Errorf("start state: %w", s.err)
	}
	return nil
}

func startRunState(ctx context.Context, abort context.CancelCauseFunc, st state.State, dir string, log io.Writer, cost *RunCost, overlap bool) *stateStartup {
	start := time.Now()
	s := &stateStartup{abort: abort}
	record := func() {
		if cost != nil {
			cost.Timings.StateMS = time.Since(start).Milliseconds()
		}
	}
	if p, ok := st.(pendingStarter); ok && overlap {
		var wait func() error
		s.running, wait, s.err = p.StartPending(ctx, dir, log)
		if s.err == nil {
			s.ready = make(chan struct{})
			go func() {
				s.err = wait()
				if s.err != nil {
					abort(fmt.Errorf("start state: %w", s.err))
				}
				record()
				close(s.ready)
			}()
			return s
		}
	} else {
		s.running, s.err = st.Start(ctx, dir, log)
	}
	record()
	return s
}
