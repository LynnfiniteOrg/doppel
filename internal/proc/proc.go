package proc

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/lock"
	"github.com/LynnfiniteOrg/doppel/internal/shim"
)

type Process struct {
	cmd      *exec.Cmd
	done     chan struct{}
	err      error
	group    group
	stopShim func()
}

func Start(argv []string, dir string, env []string, out *os.File, k *shim.Kernel) (*Process, error) {
	if len(argv) == 0 {
		return nil, fmt.Errorf("empty command")
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = out
	cmd.Stderr = out
	setGroup(cmd)
	p := &Process{cmd: cmd, done: make(chan struct{}), stopShim: func() {}}
	if k != nil {
		stop, err := k.Start(cmd)
		if err != nil {
			return nil, err
		}
		p.stopShim = stop
	} else if err := cmd.Start(); err != nil {
		return nil, err
	}
	g, err := startGroup(cmd)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		p.stopShim()
		return nil, err
	}
	p.group = g
	go func() {
		p.err = cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

func (p *Process) Pid() int { return p.cmd.Process.Pid }

func (p *Process) Done() <-chan struct{} { return p.done }

func (p *Process) Wait() (int, error) {
	<-p.done
	return exitCode(p.err)
}

func (p *Process) Stop(grace time.Duration) {
	select {
	case <-p.done:
	default:
		terminate(p)
		select {
		case <-p.done:
		case <-time.After(grace):
			kill(p)
			<-p.done
		}
	}
	kill(p)
	p.group.close()
	p.stopShim()
}

func exitCode(err error) (int, error) {
	if err == nil {
		return 0, nil
	}
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode(), nil
	}
	return -1, err
}

func ReservePort() (int, func(), error) {
	dir := filepath.Join(os.TempDir(), "doppel-ports-"+strconv.Itoa(os.Getuid()))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, nil, fmt.Errorf("reserve a port: %w", err)
	}
	for attempt := 0; attempt < 500; attempt++ {
		port := 20000 + rand.IntN(12000)
		l, err := lock.Try(filepath.Join(dir, strconv.Itoa(port)), true)
		if errors.Is(err, lock.ErrBusy) {
			continue
		}
		if err != nil {
			return 0, nil, fmt.Errorf("reserve a port: %w", err)
		}
		ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			l.Unlock()
			continue
		}
		ln.Close()
		return port, l.Unlock, nil
	}
	return 0, nil, fmt.Errorf("no free port between 20000 and 32000")
}
