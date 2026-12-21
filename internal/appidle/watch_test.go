package appidle

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func eachListing(t *testing.T, test func(t *testing.T, m *Monitor)) {
	t.Run("watched", func(t *testing.T) {
		m := listenT(t)
		if _, err := m.AnnounceDir(); err != nil {
			t.Fatal(err)
		}
		if m.watch == nil {
			t.Skip("the directory can't be watched here")
		}
		test(t, m)
	})
	t.Run("listed", func(t *testing.T) {
		m := listenT(t)
		if _, err := m.AnnounceDir(); err != nil {
			t.Fatal(err)
		}
		if m.watch != nil {
			m.watch.close()
			m.watch = nil
		}
		test(t, m)
	})
}

func notConnected(key string) string {
	return "process " + key + " has started and not yet connected to doppel"
}

func TestAnUnchangedDirectoryIsNotListedAgain(t *testing.T) {
	m := listenT(t)
	key := strconv.Itoa(os.Getpid())
	announce(t, m, key)
	if m.watch == nil {
		t.Skip("the directory can't be watched here")
	}
	connect(t, m, key, idleAfter(0))
	waitConnected(t, m, 1)
	if r := m.Wait(5 * time.Second); !r.Idle {
		t.Fatalf("%+v", r)
	}
	before := m.listings.Load()
	for i := 0; i < 50; i++ {
		if r := m.Wait(5 * time.Second); !r.Idle {
			t.Fatalf("%+v", r)
		}
	}
	if n := m.listings.Load() - before; n != 0 {
		t.Fatalf("listed the announcements %d more times with nothing changed", n)
	}
}

func TestAThreadAnnouncedLaterIsBusy(t *testing.T) {
	eachListing(t, func(t *testing.T, m *Monitor) {
		pid := strconv.Itoa(os.Getpid())
		announce(t, m, pid)
		connect(t, m, pid, idleAfter(0))
		waitConnected(t, m, 1)
		for i := 0; i < 3; i++ {
			if r := m.Wait(5 * time.Second); !r.Idle {
				t.Fatalf("%+v", r)
			}
		}
		worker := pid + "/7"
		path := announce(t, m, worker)
		for i := 0; i < 2; i++ {
			if r := m.Wait(50 * time.Millisecond); r.Idle || !strings.Contains(strings.Join(r.Pending, "; "), notConnected(worker)) {
				t.Fatalf("%+v: a thread announced after an idle answer must count as starting", r)
			}
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if r := m.Wait(5 * time.Second); !r.Idle {
			t.Fatalf("%+v: the announcement is gone", r)
		}
		announce(t, m, worker)
		if r := m.Wait(50 * time.Millisecond); r.Idle {
			t.Fatalf("%+v: announced again", r)
		}
		connect(t, m, worker, idleAfter(0))
		if r := m.Wait(5 * time.Second); !r.Idle {
			t.Fatalf("%+v: it has connected", r)
		}
	})
}

func TestAThreadThatDisconnectsIsStartingAgain(t *testing.T) {
	eachListing(t, func(t *testing.T, m *Monitor) {
		pid := strconv.Itoa(os.Getpid())
		announce(t, m, pid)
		th := connect(t, m, pid, idleAfter(0))
		waitConnected(t, m, 1)
		for i := 0; i < 3; i++ {
			if r := m.Wait(5 * time.Second); !r.Idle {
				t.Fatalf("%+v", r)
			}
		}
		th.c.Close()
		waitConnected(t, m, 0)
		if r := m.Wait(50 * time.Millisecond); r.Idle || strings.Join(r.Pending, "; ") != notConnected(pid) {
			t.Fatalf("%+v", r)
		}
		connect(t, m, pid, idleAfter(0))
		if r := m.Wait(5 * time.Second); !r.Idle {
			t.Fatalf("%+v", r)
		}
	})
}

func TestManyWaitsSeeAThreadAnnouncedMeanwhile(t *testing.T) {
	eachListing(t, func(t *testing.T, m *Monitor) {
		pid := strconv.Itoa(os.Getpid())
		announce(t, m, pid)
		connect(t, m, pid, idleAfter(0))
		waitConnected(t, m, 1)
		stop := make(chan struct{})
		done := make(chan struct{})
		for i := 0; i < 4; i++ {
			go func() {
				defer func() { done <- struct{}{} }()
				for {
					select {
					case <-stop:
						return
					default:
						m.Wait(20 * time.Millisecond)
					}
				}
			}()
		}
		for i := 0; i < 20; i++ {
			worker := pid + "/" + strconv.Itoa(100+i)
			path := announce(t, m, worker)
			if r := m.Wait(20 * time.Millisecond); r.Idle {
				t.Fatalf("%+v: thread %s had just announced itself", r, worker)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		close(stop)
		for i := 0; i < 4; i++ {
			<-done
		}
		if r := m.Wait(5 * time.Second); !r.Idle {
			t.Fatalf("%+v", r)
		}
	})
}
