package engine

import (
	"context"
	"testing"
	"testing/synctest"
)

func TestCheckoutSetupsExclusiveAppsShared(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newCheckout(true)
		a, b := c.join(), c.join()
		doneA, err := a.setup(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		setupB := make(chan func(), 1)
		go func() { done, _ := b.setup(context.Background()); setupB <- done }()
		appA := make(chan func(), 1)
		go func() { done, _ := a.app(context.Background()); appA <- done }()
		synctest.Wait()
		if len(setupB) != 0 || len(appA) != 0 {
			t.Fatal("setup overlapped another setup or app")
		}
		doneA()
		synctest.Wait()
		doneB := <-setupB
		if len(appA) != 0 {
			t.Fatal("app started during second setup")
		}
		doneB()
		synctest.Wait()
		stopA := <-appA
		stopB, err := b.app(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if c.apps != 2 {
			t.Fatalf("apps did not overlap: %d", c.apps)
		}
		later := c.join()
		setupLater := make(chan func(), 1)
		go func() { done, _ := later.setup(context.Background()); setupLater <- done }()
		synctest.Wait()
		if len(setupLater) != 0 {
			t.Fatal("later setup overlaps apps")
		}
		stopA()
		synctest.Wait()
		if len(setupLater) != 0 {
			t.Fatal("setup did not wait for both apps")
		}
		stopB()
		synctest.Wait()
		(<-setupLater)()
	})
}

func TestCheckoutFailedAndCancelledRunsReleaseWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newCheckout(true)
		a, failed := c.join(), c.join()
		done, err := a.setup(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		done()
		app := make(chan func(), 1)
		go func() { stop, _ := a.app(context.Background()); app <- stop }()
		synctest.Wait()
		if len(app) != 0 {
			t.Fatal("app ignored pending setup")
		}
		failed.leave()
		failed.leave()
		synctest.Wait()
		stop := <-app
		ctx, cancel := context.WithCancel(context.Background())
		b := c.join()
		errCh := make(chan error, 1)
		go func() { _, err := b.setup(ctx); errCh <- err }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		if err := <-errCh; err != context.Canceled {
			t.Fatal(err)
		}
		stop()
		if c.expected != 0 || c.apps != 0 || c.settingUp {
			t.Fatalf("leaked ticket: %+v", c)
		}
		if _, err := c.join().setup(ctx); err != context.Canceled {
			t.Fatalf("cancelled context acquired setup: %v", err)
		}
	})
}
