package engine

import (
	"context"
	"sync"
)

type checkout struct {
	setup   bool
	mu      sync.Mutex
	changed *sync.Cond

	expected  int
	settingUp bool

	apps int

	flushMu sync.Mutex
	flushed map[string]bool
}

func newCheckout(setup bool) *checkout {
	c := &checkout{setup: setup}
	c.changed = sync.NewCond(&c.mu)
	return c
}

type ticket struct {
	c *checkout

	expected bool
}

func (c *checkout) join() *ticket {
	if c == nil || !c.setup {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expected++
	return &ticket{c: c, expected: true}
}

func (t *ticket) setup(ctx context.Context) (done func(), err error) {
	if t == nil {
		return func() {}, nil
	}
	c := t.c
	if err := c.wait(ctx, func() bool { return !c.settingUp && c.apps == 0 }); err != nil {
		t.leave()
		return nil, err
	}
	c.settingUp = true
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		c.settingUp = false
		t.leaveLocked()
		c.mu.Unlock()
		c.changed.Broadcast()
	}, nil
}

func (t *ticket) app(ctx context.Context) (done func(), err error) {
	if t == nil {
		return func() {}, nil
	}
	t.leave()
	c := t.c
	if err := c.wait(ctx, func() bool { return c.expected == 0 }); err != nil {
		return nil, err
	}
	c.apps++
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		c.apps--
		c.mu.Unlock()
		c.changed.Broadcast()
	}, nil
}

func (t *ticket) leave() {
	if t == nil {
		return
	}
	t.c.mu.Lock()
	t.leaveLocked()
	t.c.mu.Unlock()
	t.c.changed.Broadcast()
}

func (t *ticket) leaveLocked() {
	if t.expected {
		t.expected = false
		t.c.expected--
	}
}

func (c *checkout) wait(ctx context.Context, ready func() bool) error {
	stop := context.AfterFunc(ctx, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.changed.Broadcast()
	})
	defer stop()
	c.mu.Lock()
	for {
		if err := ctx.Err(); err != nil {
			c.mu.Unlock()
			return err
		}
		if ready() {
			return nil
		}
		c.changed.Wait()
	}
}

func (c *checkout) nodeFlush(scenario string) func() bool {
	if c == nil {
		return func() bool { return true }
	}
	return func() bool {
		c.flushMu.Lock()
		defer c.flushMu.Unlock()
		if c.flushed[scenario] {
			return false
		}
		if c.flushed == nil {
			c.flushed = map[string]bool{}
		}
		c.flushed[scenario] = true
		return true
	}
}
