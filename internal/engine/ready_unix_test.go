//go:build !windows

package engine

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/proc"
)

func TestReadyPollFollowsTheTimeSpent(t *testing.T) {
	previous := time.Duration(0)
	for elapsed := time.Duration(0); elapsed < 2*time.Second; elapsed += 250 * time.Microsecond {
		got := readyPoll(elapsed)
		if got < time.Millisecond || got > 10*time.Millisecond {
			t.Fatalf("readyPoll(%s) = %s, outside 1 ms to 10 ms", elapsed, got)
		}
		if got < previous {
			t.Fatalf("readyPoll(%s) = %s, shorter than the %s before it", elapsed, got, previous)
		}
		if elapsed >= 50*time.Millisecond && got > elapsed/50 {
			t.Fatalf("readyPoll(%s) = %s, more than 2%% of the time spent", elapsed, got)
		}
		previous = got
	}
	if got := readyPoll(time.Minute); got != 10*time.Millisecond {
		t.Fatalf("readyPoll(1m) = %s, want 10ms", got)
	}
}

func waitingApp(t *testing.T, command ...string) *app {
	t.Helper()
	if _, err := exec.LookPath(command[0]); err != nil {
		t.Skip(command[0] + " is not installed")
	}
	dir, err := os.MkdirTemp("", "doppel-ready-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	logPath := filepath.Join(dir, "app.log")
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	process, err := proc.Start(command, dir, os.Environ(), log, nil)
	if err != nil {
		log.Close()
		t.Fatal(err)
	}
	a := &app{process: process, url: "http://127.0.0.1:1", socket: filepath.Join(dir, "app.sock"), logPath: logPath, log: log}
	t.Cleanup(a.stop)
	return a
}

func serveSocket(t *testing.T, path string, handler http.Handler) {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Error(err)
		return
	}
	srv := &http.Server{Handler: handler}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
}

func TestWaitReadyNoticesALateListenerAndWaitsForItsPath(t *testing.T) {
	a := waitingApp(t, "sleep", "60")
	var healthy atomic.Bool
	var probes atomic.Int32
	go func() {
		time.Sleep(120 * time.Millisecond)
		serveSocket(t, a.socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/health" {
				t.Errorf("probed %s, want /health", r.URL.Path)
			}
			probes.Add(1)
			if !healthy.Load() {
				http.Error(w, "starting", http.StatusServiceUnavailable)
			}
		}))
		time.Sleep(60 * time.Millisecond)
		healthy.Store(true)
	}()
	start := time.Now()
	if err := a.waitReady(context.Background(), config.Ready{Path: "/health", Timeout: config.Duration{Duration: 20 * time.Second}}); err != nil {
		t.Fatal(err)
	}
	if a.network != socketNetwork {
		t.Fatalf("network = %q, want %q", a.network, socketNetwork)
	}
	if !healthy.Load() {
		t.Fatal("ready before the path answered below 500")
	}
	if probes.Load() < 2 {
		t.Fatalf("the path was probed %d times, want one failure and one success at least", probes.Load())
	}
	if elapsed := time.Since(start); elapsed < 180*time.Millisecond {
		t.Fatalf("ready after %s, before the app was", elapsed)
	}
}

func TestWaitReadyAcceptsAConnectionAloneForTCPReadiness(t *testing.T) {
	a := waitingApp(t, "sleep", "60")
	l, err := net.Listen("unix", a.socket)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := a.waitReady(context.Background(), config.Ready{TCP: true, Timeout: config.Duration{Duration: 20 * time.Second}}); err != nil {
		t.Fatal(err)
	}
	if a.network != socketNetwork {
		t.Fatalf("network = %q, want %q", a.network, socketNetwork)
	}
}

func TestWaitReadyReportsAnAppThatExits(t *testing.T) {
	a := waitingApp(t, "sh", "-c", "echo gave up; sleep 0.1; exit 3")
	err := a.waitReady(context.Background(), config.Ready{Path: "/health", Timeout: config.Duration{Duration: 20 * time.Second}})
	if !hasCode(err, ErrAppExited) || !strings.Contains(err.Error(), "gave up") {
		t.Fatalf("err = %v, want %s with the app's output", err, ErrAppExited)
	}
}

func TestWaitReadyTimesOut(t *testing.T) {
	a := waitingApp(t, "sleep", "60")
	start := time.Now()
	err := a.waitReady(context.Background(), config.Ready{Path: "/health", Timeout: config.Duration{Duration: 150 * time.Millisecond}})
	if !hasCode(err, ErrAppNotReady) || !strings.Contains(err.Error(), "at /health within 150ms") {
		t.Fatalf("err = %v, want %s naming the path and timeout", err, ErrAppNotReady)
	}
	if elapsed := time.Since(start); elapsed < 150*time.Millisecond || elapsed > 5*time.Second {
		t.Fatalf("timed out after %s, want about 150ms", elapsed)
	}
}

func TestWaitReadyStopsWhenTheRunIsCancelled(t *testing.T) {
	a := waitingApp(t, "sleep", "60")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	err := a.waitReady(ctx, config.Ready{Path: "/health", Timeout: config.Duration{Duration: 20 * time.Second}})
	if err != context.Canceled {
		t.Fatalf("err = %v, want %v", err, context.Canceled)
	}
}

func TestWaitReadyRefusesADoppelServiceOnTheAppsAddress(t *testing.T) {
	a := waitingApp(t, "sleep", "60")
	serveSocket(t, a.socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Doppel-Service", "stripe")
	}))
	err := a.waitReady(context.Background(), config.Ready{Path: "/health", Timeout: config.Duration{Duration: 20 * time.Second}})
	if !hasCode(err, ErrAppPortTaken) {
		t.Fatalf("err = %v, want %s", err, ErrAppPortTaken)
	}
}
