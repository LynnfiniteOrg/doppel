package engine

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/appidle"
	"github.com/LynnfiniteOrg/doppel/internal/clock"
	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/envvars"
	"github.com/LynnfiniteOrg/doppel/internal/ownfile"
	"github.com/LynnfiniteOrg/doppel/internal/proc"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/shim"
)

func (p *Project) command(c *config.Config, argv []string, role string, vars map[string]string, layers ...map[string]string) ([]string, []string, error) {
	env, lookup, err := p.env(c, role, vars, layers...)
	if err != nil {
		return nil, nil, err
	}
	out := make([]string, len(argv))
	for i, a := range argv {
		out[i] = os.Expand(a, lookup)
	}
	return out, env, nil
}

func expandEnvLayer(before, layer map[string]string) map[string]string {
	out := maps.Clone(before)
	for k, v := range layer {
		out[k] = os.Expand(v, func(name string) string { return before[name] })
	}
	return out
}

func (p *Project) env(c *config.Config, role string, vars map[string]string, layers ...map[string]string) ([]string, func(string) string, error) {
	all := maps.Clone(vars)
	if _, ok := all[envvars.Clock]; !ok {
		all[envvars.Clock] = c.Clock
	}
	all[envvars.Seed] = c.Seed + "/" + role
	all[envvars.Streams] = c.Streams
	all["PYTHONHASHSEED"] = shim.PythonHashSeed(all[envvars.Seed])
	out := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			if runtime.GOOS == "windows" {
				switch {
				case strings.EqualFold(k, envvars.WindowsShim), strings.EqualFold(k, "DOPPEL_INTERNAL_WIN32"):
					continue
				case strings.EqualFold(k, "PYTHONHASHSEED"):
					k = "PYTHONHASHSEED"
				case strings.EqualFold(k, "PYTHONPATH"):
					k = "PYTHONPATH"
				case strings.EqualFold(k, "NODE_OPTIONS"):
					k = "NODE_OPTIONS"
				case strings.EqualFold(k, "RUBYLIB"):
					k = "RUBYLIB"
				case strings.EqualFold(k, "RUBYOPT"):
					k = "RUBYOPT"
				}
			}
			out[k] = v
		}
	}
	maps.Copy(out, all)
	shimsDir := filepath.Join(p.Store, "shims")
	if runtime.GOOS == "windows" {
		header, err := shim.WindowsHeader(shimsDir)
		if err != nil {
			return nil, nil, err
		}
		out[envvars.WindowsShim] = header
	}
	for _, layer := range append([]map[string]string{c.Env}, layers...) {
		out = expandEnvLayer(out, layer)
	}
	if v, ok := vars[envvars.NoProxy]; ok {
		maps.DeleteFunc(out, func(k, _ string) bool { return strings.EqualFold(k, envvars.NoProxy) })
		out[envvars.NoProxy], out[envvars.NoProxyLower] = v, v
	}
	if runtime.GOOS == "windows" && vars[envvars.AppSocket] != "" {
		out["DOPPEL_INTERNAL_WIN32"] = shim.WindowsSettings(out[envvars.Clock], out[envvars.Seed], vars[envvars.ClockFile] != "")
	}
	lookup := func(k string) string { return out[k] }
	nodeOpts, err := shim.NodeOptions(shimsDir)
	if err != nil {
		return nil, nil, err
	}
	out["NODE_OPTIONS"] = strings.TrimSpace(out["NODE_OPTIONS"] + " " + nodeOpts)
	pyPath, err := shim.PythonPath(shimsDir)
	if err != nil {
		return nil, nil, err
	}
	if cur := out["PYTHONPATH"]; cur == "" {
		out["PYTHONPATH"] = pyPath
	} else if cur != pyPath && !strings.HasPrefix(cur, pyPath+string(os.PathListSeparator)) {
		out["PYTHONPATH"] = pyPath + string(os.PathListSeparator) + cur
	}
	rbLib, err := shim.RubyLib(shimsDir)
	if err != nil {
		return nil, nil, err
	}
	if cur := out["RUBYLIB"]; cur == "" {
		out["RUBYLIB"] = rbLib
	} else if cur != rbLib && !strings.HasPrefix(cur, rbLib+string(os.PathListSeparator)) {
		out["RUBYLIB"] = rbLib + string(os.PathListSeparator) + cur
	}
	out["RUBYOPT"] = shim.RubyOpt(out["RUBYOPT"])
	if pre, err := p.preload(); err == nil {
		out[pre.Variable] = pre.Env(out[pre.Variable])
	}
	env := make([]string, 0, len(out))
	for k, v := range out {
		env = append(env, k+"="+v)
	}
	return env, lookup, nil
}

func flushNodeCompileCache(mon *appidle.Monitor) {
	if os.Getenv("DOPPEL_NODE_COMPILE_CACHE") != "0" {
		mon.Flush(time.Second)
	}
}

func (p *Project) preload() (shim.Preload, error) {
	return shim.BuildPreload(filepath.Join(p.Store, "shims"))
}

func kernel(env []string) *shim.Kernel {
	if shim.KernelAvailable() != nil {
		return nil
	}
	k := &shim.Kernel{}
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, envvars.Clock+"="); ok {
			k.Clock = v
		} else if v, ok := strings.CutPrefix(kv, envvars.Seed+"="); ok {
			k.Seed = v
		} else if v, ok := strings.CutPrefix(kv, clock.FileVar+"="); ok {
			k.ClockFile = v
		}
	}
	return k
}

func (p *Project) shimWarnings() []string {
	var w []string
	if runtime.GOOS == "windows" {
		return []string{"native Windows clock and randomness require a test build with DOPPEL_WINDOWS_SHIM (see docs/config.md)"}
	}
	if _, err := p.preload(); err != nil {
		w = append(w, "processes run without the native shim, so native code sees the real time: "+err.Error())
	}
	if err := shim.KernelAvailable(); err != nil && runtime.GOOS == "linux" {
		w = append(w, "processes run without the kernel shim, so programs that skip libc, such as statically linked Go binaries, see the real time and randomness: "+err.Error())
	}
	return w
}

func (p *Project) stateEnv(c *config.Config, clk *clock.Clock) []string {
	env := append(os.Environ(), envvars.Clock+"="+c.Clock)
	if vars := clk.Env(); vars != nil {
		env = os.Environ()
		for k, v := range vars {
			env = append(env, k+"="+v)
		}
	}
	if pre, err := p.preload(); err == nil {
		env = append(env, pre.Variable+"="+pre.Env(os.Getenv(pre.Variable)))
	}
	return env
}

func runCommand(ctx context.Context, argv []string, dir string, env []string, logPath string, timeout time.Duration) error {
	log, err := ownfile.Create(logPath)
	if err != nil {
		return err
	}
	defer log.Close()
	p, err := proc.Start(argv, dir, env, log, kernel(env))
	if err != nil {
		return fmt.Errorf("%s: %w", argv[0], err)
	}
	select {
	case <-p.Done():
	case <-time.After(timeout):
		p.Stop(5 * time.Second)
		return fmt.Errorf("%s timed out after %s; log: %s", strings.Join(argv, " "), timeout, logPath)
	case <-ctx.Done():
		p.Stop(5 * time.Second)
		return ctx.Err()
	}
	p.Stop(5 * time.Second)
	code, err := p.Wait()
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("%s exited with %d: %s", strings.Join(argv, " "), code, tail(logPath, 15))
	}
	return nil
}

func tail(path string, lines int) string {
	b, _ := os.ReadFile(path)
	parts := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	return strings.Join(parts, "\n")
}

type app struct {
	process *proc.Process
	url     string
	host    string
	socket  string
	network string
	logPath string
	log     *os.File
}

func appURL() (int, string, func(), error) {
	port, release, err := proc.ReservePort()
	if err != nil {
		return 0, "", nil, err
	}
	return port, "http://127.0.0.1:" + strconv.Itoa(port), release, nil
}

func appTransport(url, socket string) *http.Transport {
	addr := strings.TrimPrefix(url, "http://")
	var d net.Dialer
	var socketSeen atomic.Bool
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			if socket != "" {
				if socketExists(socket) {
					socketSeen.Store(true)
				}
				if socketSeen.Load() {
					return dialSocket(ctx, socket)
				}
			}
			return d.DialContext(ctx, "tcp", addr)
		},
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     30 * time.Second,
	}
}

func (p *Project) startApp(ctx context.Context, c *config.Config, role string, vars map[string]string, logPath string, port int, url, socket string, requests *record.Requests) (*app, error) {
	vars = maps.Clone(vars)
	vars[envvars.Port] = strconv.Itoa(port)
	vars[envvars.AppURL] = url
	if socket != "" {
		vars[envvars.AppSocket] = socket
	}
	argv, env, err := p.command(c, c.App.Command, role, vars, c.App.Env)
	if err != nil {
		return nil, err
	}
	log, err := ownfile.Create(logPath)
	if err != nil {
		return nil, err
	}
	k := kernel(env)
	if k != nil && c.Streams != "process" {
		k.Request = requests.Current
	}
	if err := context.Cause(ctx); err != nil {
		log.Close()
		return nil, err
	}
	process, err := proc.Start(argv, c.Dir, env, log, k)
	if err != nil {
		log.Close()
		return nil, fmt.Errorf("start app: %w", err)
	}
	a := &app{process: process, url: url, host: c.App.Host, socket: socket, logPath: logPath, log: log}
	if err := a.waitReady(ctx, c.App.Ready); err != nil {
		a.stop()
		return nil, err
	}
	return a, nil
}

func (a *app) waitReady(parent context.Context, r config.Ready) error {
	ctx, cancel := context.WithTimeout(parent, r.Timeout.Duration)
	defer cancel()
	var log *readyLog
	if r.Log != "" {
		f, err := os.Open(a.logPath)
		if err != nil {
			return err
		}
		defer f.Close()
		log = &readyLog{file: f, marker: r.Log}
	}
	go func() {
		select {
		case <-a.process.Done():
			cancel()
		case <-ctx.Done():
		}
	}()
	start := time.Now()
	for {
		select {
		case <-a.process.Done():
			return errorf(ErrAppExited, "the app exited before it was ready: %s", tail(a.logPath, 15))
		case <-ctx.Done():
			select {
			case <-a.process.Done():
				return errorf(ErrAppExited, "the app exited before it was ready: %s", tail(a.logPath, 15))
			default:
			}
			if parent.Err() != nil {
				return parent.Err()
			}
			return errorf(ErrAppNotReady, "the app was not ready within %s: %s", r.Timeout.Duration, tail(a.logPath, 15))
		default:
		}
		if r.Log != "" {
			matched, err := log.matches(ctx)
			if err != nil && ctx.Err() == nil {
				return err
			}
			if matched {
				a.network = "tcp"
				if a.socket != "" {
					if socketExists(a.socket) {
						a.network = socketNetwork
					}
				}
				return a.checkIsolation()
			}
		} else if a.network = a.listening(); a.network != "" {
			if err := a.checkIsolation(); err != nil {
				return err
			}
			if r.TCP {
				return nil
			}
			ready, err := a.answers(ctx, r.Path)
			if ready || err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(readyPoll(time.Since(start))):
			continue
		}
		select {
		case <-a.process.Done():
			return errorf(ErrAppExited, "the app exited before it was ready: %s", tail(a.logPath, 15))
		default:
		}
		if parent.Err() != nil {
			return parent.Err()
		}
		what := "at " + r.Path
		if r.TCP {
			what = "to accept connections"
		}
		return errorf(ErrAppNotReady, "the app was not ready %s within %s: %s", what, r.Timeout.Duration, tail(a.logPath, 15))
	}
}

func readyPoll(elapsed time.Duration) time.Duration {
	return min(max(elapsed/50, time.Millisecond), 10*time.Millisecond)
}

func (a *app) listening() string {
	if a.socket != "" && (runtime.GOOS == "windows" || socketExists(a.socket)) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		if c, err := dialSocket(ctx, a.socket); err == nil {
			c.Close()
			return socketNetwork
		}
	}
	if c, err := net.DialTimeout("tcp", strings.TrimPrefix(a.url, "http://"), 200*time.Millisecond); err == nil {
		c.Close()
		return "tcp"
	}
	return ""
}

func (a *app) answers(ctx context.Context, path string) (bool, error) {
	t := appTransport(a.url, "")
	if a.network == socketNetwork {
		t = appTransport(a.url, a.socket)
	}
	t.DisableKeepAlives = true
	req, err := http.NewRequestWithContext(ctx, "GET", a.url+path, nil)
	if err != nil {
		return false, err
	}
	if a.host != "" {
		req.Host = a.host
	}
	resp, err := (&http.Client{Transport: t}).Do(req)
	if err != nil {
		return false, nil
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if svc := resp.Header.Get("Doppel-Service"); svc != "" {
		return false, errorf(ErrAppPortTaken, "port %s answered as doppel's %s, not the app; the app likely failed to bind it: %s", strings.TrimPrefix(a.url, "http://127.0.0.1:"), svc, tail(a.logPath, 10))
	}
	return resp.StatusCode < 500, nil
}

func (a *app) checkIsolation() error {
	if a.network == "tcp" && runtime.GOOS == "windows" {
		return errorf(ErrAppRequiresIsolation, "the app listens on TCP, where any local process can reach it, and doppel has no isolation for that on Windows yet; run doppel on macOS or Linux")
	}
	if a.network == "tcp" && !(runtime.GOOS == "linux" && os.Getenv("DOPPEL_INTERNAL_CONTAINER") == "1") {
		return errorf(ErrAppRequiresIsolation, "the app listens on TCP outside an isolated runtime; configure runtime.image (see docs/runtime.md), or bind DOPPEL_APP_SOCKET")
	}
	return nil
}

func (a *app) stop() {
	a.process.Stop(10 * time.Second)
	a.log.Close()
}
