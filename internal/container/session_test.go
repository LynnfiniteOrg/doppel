package container

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/config"
)

func TestSessionContainerNameStrictKeying(t *testing.T) {
	base := dockerRunSpec{
		image: "doppel-runtime:local",
		mounts: []dockerMount{
			{Type: "bind", Source: "/a", Target: "/a"},
			{Type: "bind", Source: "/b", Target: "/b", ReadOnly: true},
		},
		env:     []string{"APP_SECRET=super-secret-value", "FOO=1"},
		uid:     1001,
		gid:     1001,
		hostPID: 111,
	}
	nameBase := sessionContainerName("sha256:img1", base, true)
	if !strings.HasPrefix(nameBase, "doppel-sess-") {
		t.Fatalf("unexpected prefix: %q", nameBase)
	}
	if strings.Contains(nameBase, "super-secret-value") {
		t.Fatalf("secret leaked into session container name: %q", nameBase)
	}

	reordered := base
	reordered.mounts = []dockerMount{base.mounts[1], base.mounts[0]}
	reordered.env = []string{"FOO=1", "APP_SECRET=super-secret-value", "DOPPEL_INTERNAL_HOST_PID=999"}
	reordered.hostPID = 999
	if got := sessionContainerName("sha256:img1", reordered, true); got != nameBase {
		t.Fatalf("reordering changed session name: %q != %q", got, nameBase)
	}

	mutations := []struct {
		label string
		imgID string
		spec  func(dockerRunSpec) dockerRunSpec
	}{
		{"image_id", "sha256:img2", func(s dockerRunSpec) dockerRunSpec { return s }},
		{"uid", "sha256:img1", func(s dockerRunSpec) dockerRunSpec { s.uid = 1002; return s }},
		{"gid", "sha256:img1", func(s dockerRunSpec) dockerRunSpec { s.gid = 1002; return s }},
		{"env_value", "sha256:img1", func(s dockerRunSpec) dockerRunSpec {
			s.env = []string{"APP_SECRET=different", "FOO=1"}
			return s
		}},
		{"env_key", "sha256:img1", func(s dockerRunSpec) dockerRunSpec {
			s.env = []string{"APP_SECRET=super-secret-value", "BAR=1"}
			return s
		}},
		{"mount_readonly", "sha256:img1", func(s dockerRunSpec) dockerRunSpec {
			s.mounts = []dockerMount{
				{Type: "bind", Source: "/a", Target: "/a"},
				{Type: "bind", Source: "/b", Target: "/b", ReadOnly: false},
			}
			return s
		}},
		{"extra_mount", "sha256:img1", func(s dockerRunSpec) dockerRunSpec {
			s.mounts = append(slices.Clone(s.mounts), dockerMount{Type: "bind", Source: "/c", Target: "/c"})
			return s
		}},
	}
	for _, m := range mutations {
		if got := sessionContainerName(m.imgID, m.spec(base), true); got == nameBase {
			t.Errorf("mutation %s did not change session key %q", m.label, nameBase)
		}
	}
}

type mockSessionDocker struct {
	mu               sync.Mutex
	containers       map[string]*mockSessionContainer
	execs            map[string]*mockSessionExec
	createCalls      int
	startCalls       int
	execCreateCalls  int
	conflictOnce     bool
	expireExecOnce   bool
	imageEntrypoint  []string
	nextID           int
}

type mockSessionContainer struct {
	id      string
	name    string
	image   string
	running bool
	req     dockerContainerCreateRequest
}

type mockSessionExec struct {
	id       string
	req      dockerExecCreateRequest
	exitCode int
	stdout   []byte
}

func startMockSessionServer(t *testing.T, m *mockSessionDocker) string {
	t.Helper()
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("isolated host runtime requires a non-root Unix host")
	}
	m.containers = map[string]*mockSessionContainer{}
	m.execs = map[string]*mockSessionExec{}
	if m.imageEntrypoint == nil {
		m.imageEntrypoint = []string{defaultDoppelEntrypoint}
	}
	sockPath := testSocketPath(t)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := r.URL.Path
			switch {
			case r.Method == http.MethodGet && strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]any{
					"Id":     "sha256:sessimg1",
					"Config": map[string]any{"Entrypoint": m.imageEntrypoint},
				})

			case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
				key := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/json")
				m.mu.Lock()
				c := m.containers[key]
				m.mu.Unlock()
				if c == nil {
					w.WriteHeader(http.StatusNotFound)
					w.Write([]byte(`{"message":"No such container"}`))
					return
				}
				status := "created"
				if c.running {
					status = "running"
				}
				json.NewEncoder(w).Encode(map[string]any{
					"Id":    c.id,
					"Image": c.image,
					"State": map[string]any{"Status": status, "Running": c.running},
				})

			case r.Method == http.MethodPost && path == "/containers/create":
				name := r.URL.Query().Get("name")
				var req dockerContainerCreateRequest
				json.NewDecoder(r.Body).Decode(&req)
				m.mu.Lock()
				m.createCalls++
				if m.conflictOnce {
					m.conflictOnce = false
					m.nextID++
					id := fmt.Sprintf("sess-cid-%d", m.nextID)
					c := &mockSessionContainer{id: id, name: name, image: "sha256:sessimg1", running: true, req: req}
					m.containers[name] = c
					m.containers[id] = c
					m.mu.Unlock()
					w.WriteHeader(http.StatusConflict)
					w.Write([]byte(`{"message":"Conflict. The container name is already in use"}`))
					return
				}
				m.nextID++
				id := fmt.Sprintf("sess-cid-%d", m.nextID)
				c := &mockSessionContainer{id: id, name: name, image: "sha256:sessimg1", running: false, req: req}
				m.containers[name] = c
				m.containers[id] = c
				m.mu.Unlock()
				w.WriteHeader(http.StatusCreated)
				json.NewEncoder(w).Encode(map[string]any{"Id": id})

			case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/start"):
				key := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/start")
				m.mu.Lock()
				m.startCalls++
				if c := m.containers[key]; c != nil {
					c.running = true
				}
				m.mu.Unlock()
				w.WriteHeader(http.StatusNoContent)

			case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/exec"):
				key := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/exec")
				var req dockerExecCreateRequest
				json.NewDecoder(r.Body).Decode(&req)
				m.mu.Lock()
				m.execCreateCalls++
				if m.expireExecOnce {
					m.expireExecOnce = false
					if c := m.containers[key]; c != nil {
						delete(m.containers, c.name)
						delete(m.containers, c.id)
					}
					m.mu.Unlock()
					w.WriteHeader(http.StatusConflict)
					w.Write([]byte(`{"message":"Container is not running"}`))
					return
				}
				if m.containers[key] == nil || !m.containers[key].running {
					m.mu.Unlock()
					w.WriteHeader(http.StatusConflict)
					w.Write([]byte(`{"message":"Container is not running"}`))
					return
				}
				m.nextID++
				eid := fmt.Sprintf("exec-%d", m.nextID)
				m.execs[eid] = &mockSessionExec{
					id:       eid,
					req:      req,
					exitCode: 0,
					stdout:   []byte("exec:" + strings.Join(req.Cmd, " ") + "\n"),
				}
				m.mu.Unlock()
				w.WriteHeader(http.StatusCreated)
				json.NewEncoder(w).Encode(map[string]any{"Id": eid})

			case r.Method == http.MethodPost && strings.HasPrefix(path, "/exec/") && strings.HasSuffix(path, "/start"):
				eid := strings.TrimSuffix(strings.TrimPrefix(path, "/exec/"), "/start")
				m.mu.Lock()
				ex := m.execs[eid]
				m.mu.Unlock()
				if ex == nil {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				hj := w.(http.Hijacker)
				conn, rw, err := hj.Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				rw.WriteString("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.multiplexed-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
				rw.Write(makeDockerFrame(1, ex.stdout))
				rw.Flush()

			case r.Method == http.MethodGet && strings.HasPrefix(path, "/exec/") && strings.HasSuffix(path, "/json"):
				eid := strings.TrimSuffix(strings.TrimPrefix(path, "/exec/"), "/json")
				m.mu.Lock()
				ex := m.execs[eid]
				m.mu.Unlock()
				if ex == nil {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				json.NewEncoder(w).Encode(map[string]any{
					"ID":       eid,
					"Running":  false,
					"ExitCode": ex.exitCode,
				})

			case r.Method == http.MethodDelete && strings.HasPrefix(path, "/containers/"):
				key := strings.TrimPrefix(path, "/containers/")
				m.mu.Lock()
				if c := m.containers[key]; c != nil {
					delete(m.containers, c.name)
					delete(m.containers, c.id)
				}
				m.mu.Unlock()
				w.WriteHeader(http.StatusNoContent)

			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}),
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return sockPath
}

func TestSessionReuseAcrossInvocations(t *testing.T) {
	m := &mockSessionDocker{}
	sockPath := startMockSessionServer(t, m)
	t.Setenv("DOCKER_HOST", "unix://"+sockPath)
	t.Setenv("DOPPEL_RUNTIME_SESSION", "1")
	t.Setenv("MY_VAR", "alpha")

	dir := t.TempDir()
	store := filepath.Join(dir, "store")

	var out1, out2, out3 bytes.Buffer
	code, err := Run(context.Background(), config.Runtime{Image: "doppel-runtime:local", Env: []string{"MY_VAR"}}, []string{"diff", "a", "b"}, dir, store, nil, nil, false, false, &out1, io.Discard)
	if err != nil || code != 0 {
		t.Fatalf("first run: (%d, %v)", code, err)
	}
	code, err = Run(context.Background(), config.Runtime{Image: "doppel-runtime:local", Env: []string{"MY_VAR"}}, []string{"check", "--code", "."}, dir, store, nil, nil, false, false, &out2, io.Discard)
	if err != nil || code != 0 {
		t.Fatalf("second run: (%d, %v)", code, err)
	}

	m.mu.Lock()
	if m.createCalls != 1 || m.startCalls != 1 || m.execCreateCalls != 2 {
		t.Fatalf("expected 1 create, 1 start, 2 execs; got create=%d start=%d exec=%d", m.createCalls, m.startCalls, m.execCreateCalls)
	}
	m.mu.Unlock()

	if !strings.Contains(out1.String(), "/usr/local/bin/doppel diff a b") {
		t.Fatalf("out1 = %q", out1.String())
	}
	if !strings.Contains(out2.String(), "/usr/local/bin/doppel check --code .") {
		t.Fatalf("out2 = %q", out2.String())
	}

	t.Setenv("MY_VAR", "beta")
	code, err = Run(context.Background(), config.Runtime{Image: "doppel-runtime:local", Env: []string{"MY_VAR"}}, []string{"diff", "a", "b"}, dir, store, nil, nil, false, false, &out3, io.Discard)
	if err != nil || code != 0 {
		t.Fatalf("third run: (%d, %v)", code, err)
	}
	m.mu.Lock()
	if m.createCalls != 2 {
		t.Fatalf("expected new session container on env value change, createCalls=%d", m.createCalls)
	}
	m.mu.Unlock()
}

func TestSessionConcurrentCreateConflict(t *testing.T) {
	m := &mockSessionDocker{conflictOnce: true}
	sockPath := startMockSessionServer(t, m)
	t.Setenv("DOCKER_HOST", "unix://"+sockPath)
	t.Setenv("DOPPEL_RUNTIME_SESSION", "1")

	dir := t.TempDir()
	var out bytes.Buffer
	code, err := Run(context.Background(), config.Runtime{Image: "doppel-runtime:local"}, []string{"list"}, dir, filepath.Join(dir, "store"), nil, nil, false, false, &out, io.Discard)
	if err != nil || code != 0 {
		t.Fatalf("Run after 409 conflict: (%d, %v)", code, err)
	}
	if !strings.Contains(out.String(), "/usr/local/bin/doppel list") {
		t.Fatalf("out = %q", out.String())
	}
}

func TestSessionRetriesExpiredContainer(t *testing.T) {
	m := &mockSessionDocker{expireExecOnce: true}
	sockPath := startMockSessionServer(t, m)
	t.Setenv("DOCKER_HOST", "unix://"+sockPath)
	t.Setenv("DOPPEL_RUNTIME_SESSION", "1")

	dir := t.TempDir()
	var out bytes.Buffer
	code, err := Run(context.Background(), config.Runtime{Image: "doppel-runtime:local"}, []string{"list"}, dir, filepath.Join(dir, "store"), nil, nil, false, false, &out, io.Discard)
	if err != nil || code != 0 {
		t.Fatalf("Run after expired container retry: (%d, %v)", code, err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.createCalls != 2 || m.execCreateCalls != 2 {
		t.Fatalf("expected retry recreate (2 creates, 2 execs), got create=%d exec=%d", m.createCalls, m.execCreateCalls)
	}
}

func TestSessionOffByDefaultAndSkipsPostgres(t *testing.T) {
	t.Run("off_by_default", func(t *testing.T) {
		b := &mockDockerBehavior{stdoutFrames: [][]byte{[]byte("oneshot\n")}, exitCode: 0}
		sockPath := startMockDockerServer(t, b)
		t.Setenv("DOCKER_HOST", "unix://"+sockPath)
		t.Setenv("DOPPEL_RUNTIME_SESSION", "")

		dir := t.TempDir()
		var out bytes.Buffer
		code, err := Run(context.Background(), config.Runtime{Image: "doppel-runtime:local"}, []string{"list"}, dir, filepath.Join(dir, "store"), nil, nil, false, false, &out, io.Discard)
		if err != nil || code != 0 || out.String() != "oneshot\n" {
			t.Fatalf("Run = (%d, %v, %q)", code, err, out.String())
		}
	})

	t.Run("skips_postgres", func(t *testing.T) {
		b := &mockDockerBehavior{stdoutFrames: [][]byte{[]byte("pg-oneshot\n")}, exitCode: 0}
		sockPath := startMockDockerServer(t, b)
		t.Setenv("DOCKER_HOST", "unix://"+sockPath)
		t.Setenv("DOPPEL_RUNTIME_SESSION", "1")

		dir := t.TempDir()
		var out bytes.Buffer
		code, err := Run(context.Background(), config.Runtime{Image: "doppel-runtime:local"}, []string{"list"}, dir, filepath.Join(dir, "store"), nil, nil, false, true, &out, io.Discard)
		if err != nil || code != 0 || out.String() != "pg-oneshot\n" {
			t.Fatalf("Run = (%d, %v, %q)", code, err, out.String())
		}
	})
}
