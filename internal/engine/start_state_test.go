package engine

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/state"
)

type delayedState struct {
	state.State
	running state.Running
	wait    func() error
}

func (s delayedState) StartPending(context.Context, string, io.Writer) (state.Running, func() error, error) {
	return s.running, s.wait, nil
}

func TestStateFailureAbortsReadiness(t *testing.T) {
	startErr := errors.New("database failure")
	ctx, abort := context.WithCancelCause(t.Context())
	defer abort(nil)
	release := make(chan struct{})
	delayed := delayedState{wait: func() error {
		<-release
		return startErr
	}}
	cost := &RunCost{}
	s := startRunState(ctx, abort, delayed, t.TempDir(), io.Discard, cost, true)
	if ctx.Err() != nil {
		t.Fatal("unexpected failure before readiness")
	}
	close(release)
	select {
	case <-ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("state failure did not cancel app readiness")
	}
	if err := s.wait(); !errors.Is(err, startErr) || !errors.Is(context.Cause(ctx), startErr) {
		t.Fatalf("wait returned %v, cancellation caused by %v", err, context.Cause(ctx))
	}
}
