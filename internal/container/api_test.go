package container

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
)

func testSocketPath(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if len(dir) > 70 {
		var err error
		dir, err = os.MkdirTemp("/tmp", "dsk-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
	}
	return filepath.Join(dir, "d.sock")
}

func makeDockerFrame(stream byte, payload []byte) []byte {
	buf := make([]byte, 8+len(payload))
	buf[0] = stream
	binary.BigEndian.PutUint32(buf[4:8], uint32(len(payload)))
	copy(buf[8:], payload)
	return buf
}

type mockDockerBehavior struct {
	imageID           string
	imageEntrypoint   []string
	imageNotFound     bool
	requireAPIVersion string
	stdoutFrames      [][]byte
	stderrFrames      [][]byte
	exitCode          int
	blockUntilStop    bool
	stopExitCode      int
	stopStdout        []byte
	mu                sync.Mutex
	seenPaths         []string
	createdReq        *dockerContainerCreateRequest
	createdName       string
	stopCalls         int
	deleteCalls       int
	startedCh         chan struct{}
	stoppedCh         chan struct{}
	exitCh            chan int
	rawTail           []byte
	hangAt            string
	cancel            context.CancelFunc
}

func startMockDockerServer(t *testing.T, b *mockDockerBehavior) string {
	t.Helper()
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("isolated host runtime requires a non-root Unix host")
	}
	if b.imageID == "" {
		b.imageID = "sha256:testimageid"
	}
	if b.imageEntrypoint == nil {
		b.imageEntrypoint = []string{"/usr/local/bin/doppel-entrypoint"}
	}
	b.startedCh = make(chan struct{})
	b.stoppedCh = make(chan struct{})
	b.exitCh = make(chan int, 1)

	sockPath := testSocketPath(t)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b.mu.Lock()
			b.seenPaths = append(b.seenPaths, r.Method+" "+r.URL.Path)
			b.mu.Unlock()

			path := r.URL.Path
			if b.requireAPIVersion != "" {
				w.Header().Set("Api-Version", b.requireAPIVersion)
				prefix := "/v" + b.requireAPIVersion
				if !strings.HasPrefix(path, prefix+"/") {
					w.WriteHeader(http.StatusBadRequest)
					w.Write([]byte(`{"message":"client version is too old"}`))
					return
				}
				path = strings.TrimPrefix(path, prefix)
			}

			if b.hangAt != "" && strings.HasSuffix(path, "/"+b.hangAt) {
				b.cancel()
				select {
				case <-r.Context().Done():
				case <-time.After(3 * time.Second):
					t.Errorf("client did not cancel %s", path)
				}
				return
			}

			switch {
			case r.Method == http.MethodGet && strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
				if b.imageNotFound {
					w.WriteHeader(http.StatusNotFound)
					w.Write([]byte(`{"message":"No such image: missing"}`))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]any{
					"Id": b.imageID,
					"Config": map[string]any{
						"Entrypoint": b.imageEntrypoint,
					},
				})

			case r.Method == http.MethodPost && path == "/containers/create":
				var req dockerContainerCreateRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				b.mu.Lock()
				b.createdReq = &req
				b.createdName = r.URL.Query().Get("name")
				b.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				w.Write([]byte(`{"Id":"cid-test-1234"}`))

			case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/wait"):
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				select {
				case code := <-b.exitCh:
					json.NewEncoder(w).Encode(map[string]any{"StatusCode": code})
				case <-r.Context().Done():
				}

			case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/attach"):
				hj, ok := w.(http.Hijacker)
				if !ok {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				conn, rw, err := hj.Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				rw.WriteString("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.multiplexed-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
				rw.Flush()

				select {
				case <-b.startedCh:
				case <-t.Context().Done():
					return
				}
				for _, frame := range b.stdoutFrames {
					rw.Write(makeDockerFrame(1, frame))
				}
				for _, frame := range b.stderrFrames {
					rw.Write(makeDockerFrame(2, frame))
				}
				rw.Write(b.rawTail)
				rw.Flush()

				if b.blockUntilStop {
					<-b.stoppedCh
					if len(b.stopStdout) > 0 {
						rw.Write(makeDockerFrame(1, b.stopStdout))
						rw.Flush()
					}
					b.exitCh <- b.stopExitCode
					return
				}
				b.exitCh <- b.exitCode

			case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/start"):
				w.WriteHeader(http.StatusNoContent)
				select {
				case <-b.startedCh:
				default:
					close(b.startedCh)
				}

			case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/stop"):
				b.mu.Lock()
				b.stopCalls++
				b.mu.Unlock()
				select {
				case <-b.stoppedCh:
				default:
					close(b.stoppedCh)
				}
				w.WriteHeader(http.StatusNoContent)

			case r.Method == http.MethodDelete && strings.HasPrefix(path, "/containers/"):
				b.mu.Lock()
				b.deleteCalls++
				b.mu.Unlock()
				w.WriteHeader(http.StatusNoContent)

			default:
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprintf(w, `{"message":"unhandled %s %s"}`, r.Method, path)
			}
		}),
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return sockPath
}

func TestAPIPreservesImageEntrypoint(t *testing.T) {
	b := &mockDockerBehavior{
		stdoutFrames: [][]byte{[]byte(`{"ok":true}` + "\n")},
		stderrFrames: [][]byte{[]byte("diag-stderr\n")},
		exitCode:     0,
	}
	sockPath := startMockDockerServer(t, b)
	t.Setenv("DOCKER_HOST", "unix://"+sockPath)
	t.Setenv("APP_SECRET", "top-secret-val")
	t.Setenv("DOPPEL_POOL_SIZE", "4")

	dir := t.TempDir()
	store := filepath.Join(dir, "store")
	expect := filepath.Join(dir, "expect.json")
	var outBuf, errBuf bytes.Buffer

	code, err := Run(context.Background(), config.Runtime{
		Image: "doppel-runtime:local",
		Env:   []string{"APP_SECRET"},
	}, []string{"check", "--code", "."}, dir, store, nil, []string{expect}, false, &outBuf, &errBuf)
	if err != nil || code != 0 {
		t.Fatalf("Run = (%d, %v), want (0, nil)", code, err)
	}
	if outBuf.String() != "{\"ok\":true}\n" {
		t.Fatalf("stdout = %q", outBuf.String())
	}
	if errBuf.String() != "diag-stderr\n" {
		t.Fatalf("stderr = %q", errBuf.String())
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.createdReq == nil {
		t.Fatal("expected container create request")
	}
	if b.createdReq.User != "" || len(b.createdReq.Entrypoint) != 0 || slices.Contains(b.createdReq.Env, "HOME=/tmp") {
		t.Fatal("must preserve image user, entrypoint and home")
	}
	if b.createdReq.Image != b.imageID {
		t.Fatal("must use the inspected image")
	}
	if !slices.Contains(b.createdReq.Env, "APP_SECRET=top-secret-val") {
		t.Fatalf("missing forwarded APP_SECRET in Env: %q", b.createdReq.Env)
	}
	if !slices.Contains(b.createdReq.Env, "DOPPEL_POOL_SIZE=4") {
		t.Fatalf("missing forwarded DOPPEL_POOL_SIZE in Env: %q", b.createdReq.Env)
	}
	if b.createdReq.HostConfig.NetworkMode != "none" || !b.createdReq.HostConfig.AutoRemove || b.createdReq.HostConfig.Init == nil || !*b.createdReq.HostConfig.Init {
		t.Fatalf("unexpected HostConfig: %+v", b.createdReq.HostConfig)
	}
	if b.createdReq.Tty {
		t.Fatal("Tty must be false")
	}
	hasRO := slices.ContainsFunc(b.createdReq.HostConfig.Mounts, func(m dockerMount) bool {
		return m.Source == expect && m.Target == expect && m.ReadOnly
	})
	if !hasRO {
		t.Fatalf("missing read-only mount for %s: %+v", expect, b.createdReq.HostConfig.Mounts)
	}
	if b.deleteCalls != 0 {
		t.Fatalf("successful run made %d redundant DELETE calls", b.deleteCalls)
	}
}

type pausedOutput struct {
	buf bytes.Buffer
}

func (w *pausedOutput) Write(data []byte) (int, error) {
	if w.buf.Len() == 0 {
		time.Sleep(5500 * time.Millisecond)
	}
	return w.buf.Write(data)
}

func TestAPIDrainsSlowOutput(t *testing.T) {
	payload := bytes.Repeat([]byte("a"), 100000)
	b := &mockDockerBehavior{stdoutFrames: [][]byte{payload}}
	t.Setenv("DOCKER_HOST", "unix://"+startMockDockerServer(t, b))
	dir := t.TempDir()
	var out pausedOutput
	_, err := Run(t.Context(), config.Runtime{Image: "test"}, []string{"list"}, dir, filepath.Join(dir, "store"), nil, nil, false, &out, io.Discard)
	if err != nil || !bytes.Equal(out.buf.Bytes(), payload) {
		t.Fatalf("received %d of %d bytes, err=%v", out.buf.Len(), len(payload), err)
	}
}

func TestAPIOutputError(t *testing.T) {
	b := &mockDockerBehavior{stdoutFrames: [][]byte{[]byte("output")}}
	t.Setenv("DOCKER_HOST", "unix://"+startMockDockerServer(t, b))
	dir := t.TempDir()
	r, w := io.Pipe()
	r.Close()
	_, err := Run(t.Context(), config.Runtime{Image: "test"}, []string{"list"}, dir, filepath.Join(dir, "store"), nil, nil, false, w, io.Discard)
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("expected output failure, got %v", err)
	}
}

func TestAPITruncatedOutputFailsRun(t *testing.T) {
	b := &mockDockerBehavior{rawTail: makeDockerFrame(1, []byte("never-finished"))[:12]}
	t.Setenv("DOCKER_HOST", "unix://"+startMockDockerServer(t, b))
	dir := t.TempDir()
	_, err := Run(t.Context(), config.Runtime{Image: "test"}, []string{"list"}, dir, filepath.Join(dir, "store"), nil, nil, false, io.Discard, io.Discard)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected truncated output error, got %v", err)
	}
}

func TestAPIHungDaemonHonoursCancellation(t *testing.T) {
	for _, endpoint := range []string{"wait", "attach"} {
		t.Run(endpoint, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			b := &mockDockerBehavior{hangAt: endpoint, cancel: cancel}
			t.Setenv("DOCKER_HOST", "unix://"+startMockDockerServer(t, b))
			dir := t.TempDir()
			_, err := Run(ctx, config.Runtime{Image: "test"}, []string{"list"}, dir, filepath.Join(dir, "store"), nil, nil, false, io.Discard, io.Discard)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected cancellation, got %v", err)
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.deleteCalls != 1 {
				t.Fatalf("got %d container removals, want one", b.deleteCalls)
			}
		})
	}
}

func TestAPIExitCodes(t *testing.T) {
	for _, wantCode := range []int{0, 1, 2} {
		t.Run(fmt.Sprintf("exit_%d", wantCode), func(t *testing.T) {
			b := &mockDockerBehavior{exitCode: wantCode}
			sockPath := startMockDockerServer(t, b)
			t.Setenv("DOCKER_HOST", "unix://"+sockPath)

			dir := t.TempDir()
			code, err := Run(context.Background(), config.Runtime{Image: "doppel-runtime:local"}, []string{"diff"}, dir, filepath.Join(dir, "store"), nil, nil, false, io.Discard, io.Discard)
			if err != nil || code != wantCode {
				t.Fatalf("Run = (%d, %v), want (%d, nil)", code, err, wantCode)
			}
		})
	}

	t.Run("exit_125_error", func(t *testing.T) {
		b := &mockDockerBehavior{
			stderrFrames: [][]byte{[]byte("boom from container")},
			exitCode:     125,
		}
		sockPath := startMockDockerServer(t, b)
		t.Setenv("DOCKER_HOST", "unix://"+sockPath)

		dir := t.TempDir()
		_, err := Run(context.Background(), config.Runtime{Image: "doppel-runtime:local"}, []string{"diff"}, dir, filepath.Join(dir, "store"), nil, nil, false, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "boom from container") {
			t.Fatalf("expected error containing stderr diagnostic, got %v", err)
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.deleteCalls == 0 {
			t.Fatal("expected cleanup DELETE on abnormal exit")
		}
	})
}

func TestAPICancellationKeepsInnerResult(t *testing.T) {
	b := &mockDockerBehavior{
		stdoutFrames:   [][]byte{[]byte("started\n")},
		blockUntilStop: true,
		stopStdout:     []byte(`{"error":{"code":"error","message":"context canceled"}}` + "\n"),
		stopExitCode:   2,
	}
	sockPath := startMockDockerServer(t, b)
	t.Setenv("DOCKER_HOST", "unix://"+sockPath)

	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	code, err := Run(ctx, config.Runtime{Image: "doppel-runtime:local"}, []string{"run", "fork"}, dir, filepath.Join(dir, "store"), nil, nil, false, cancelWriter{cancel}, io.Discard)
	if err != nil || code != 2 {
		t.Fatalf("Run = (%d, %v), want (2, nil)", code, err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopCalls == 0 || b.deleteCalls == 0 {
		t.Fatalf("expected stop (%d) and delete (%d) on cancellation", b.stopCalls, b.deleteCalls)
	}
}

func TestAPICancellationForceRemovesOnKill(t *testing.T) {
	b := &mockDockerBehavior{
		stdoutFrames:   [][]byte{[]byte("started\n")},
		blockUntilStop: true,
		stopExitCode:   137,
	}
	sockPath := startMockDockerServer(t, b)
	t.Setenv("DOCKER_HOST", "unix://"+sockPath)

	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := Run(ctx, config.Runtime{Image: "doppel-runtime:local"}, []string{"run", "fork"}, dir, filepath.Join(dir, "store"), nil, nil, false, cancelWriter{cancel}, io.Discard)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopCalls == 0 || b.deleteCalls == 0 {
		t.Fatalf("expected stop (%d) and delete (%d) on cancellation", b.stopCalls, b.deleteCalls)
	}
}

func TestAPIVersionNegotiation(t *testing.T) {
	b := &mockDockerBehavior{
		requireAPIVersion: "1.44",
		stdoutFrames:      [][]byte{[]byte("negotiated\n")},
		exitCode:          0,
	}
	sockPath := startMockDockerServer(t, b)
	t.Setenv("DOCKER_HOST", "unix://"+sockPath)

	dir := t.TempDir()
	var outBuf bytes.Buffer
	code, err := Run(context.Background(), config.Runtime{Image: "doppel-runtime:local"}, []string{"version"}, dir, filepath.Join(dir, "store"), nil, nil, false, &outBuf, io.Discard)
	if err != nil || code != 0 {
		t.Fatalf("Run = (%d, %v)", code, err)
	}
	if outBuf.String() != "negotiated\n" {
		t.Fatalf("stdout = %q", outBuf.String())
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !slices.Contains(b.seenPaths, "POST /v1.44/containers/create") {
		t.Fatalf("expected versioned path after negotiation, saw %q", b.seenPaths)
	}
}

func TestAPIImageNotFoundReturnsError(t *testing.T) {
	b := &mockDockerBehavior{imageNotFound: true}
	sockPath := startMockDockerServer(t, b)
	t.Setenv("DOCKER_HOST", "unix://"+sockPath)

	dir := t.TempDir()
	_, err := Run(context.Background(), config.Runtime{Image: "missing:latest"}, []string{"list"}, dir, filepath.Join(dir, "store"), nil, nil, false, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "No such image") {
		t.Fatalf("expected image not found error, got %v", err)
	}
}

func TestAPIMissingSocketFallsBackToCLI(t *testing.T) {
	dir := fakeDocker(t)
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(dir, "does-not-exist.sock"))
	t.Setenv("DOPPEL_TEST_ARGS", filepath.Join(dir, "args"))

	code, err := Run(context.Background(), config.Runtime{Image: "test"}, []string{"list"}, dir, filepath.Join(dir, "store"), nil, nil, false, io.Discard, io.Discard)
	if err != nil || code != 0 {
		t.Fatalf("fallback Run = (%d, %v)", code, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "args")); err != nil {
		t.Fatalf("expected fallback to CLI docker binary, args file missing: %v", err)
	}
}

func TestResolveDockerEndpointFromConfig(t *testing.T) {
	cfgDir := t.TempDir()
	ctxName := "my-rootless-ctx"
	sum := sha256.Sum256([]byte(ctxName))
	metaDir := filepath.Join(cfgDir, "contexts", "meta", hex.EncodeToString(sum[:]))
	if err := os.MkdirAll(metaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(`{"currentContext":"my-rootless-ctx"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(metaDir, "meta.json"), []byte(`{"Name":"my-rootless-ctx","Endpoints":{"docker":{"Host":"unix:///tmp/custom-docker.sock"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_CONFIG", cfgDir)

	got, err := resolveDockerEndpoint(context.Background())
	if err != nil || got != "unix:///tmp/custom-docker.sock" {
		t.Fatalf("resolveDockerEndpoint = (%q, %v)", got, err)
	}

	ctx2 := "override-ctx"
	sum2 := sha256.Sum256([]byte(ctx2))
	metaDir2 := filepath.Join(cfgDir, "contexts", "meta", hex.EncodeToString(sum2[:]))
	if err := os.MkdirAll(metaDir2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(metaDir2, "meta.json"), []byte(`{"Name":"override-ctx","Endpoints":{"docker":{"Host":"unix:///tmp/override.sock"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_CONTEXT", ctx2)
	got, err = resolveDockerEndpoint(context.Background())
	if err != nil || got != "unix:///tmp/override.sock" {
		t.Fatalf("override resolveDockerEndpoint = (%q, %v)", got, err)
	}

	if err := os.WriteFile(filepath.Join(metaDir2, "meta.json"), []byte(`{"Name":"override-ctx","Endpoints":{"docker":{"Host":"tcp://10.0.0.1:2375"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveDockerEndpoint(context.Background()); err == nil || !strings.Contains(err.Error(), "Unix socket") {
		t.Fatalf("expected Unix socket rejection, got %v", err)
	}
}

func TestDemuxDockerStream(t *testing.T) {
	var wire bytes.Buffer
	wire.Write(makeDockerFrame(1, []byte("hello ")))
	wire.Write(makeDockerFrame(2, []byte("err1\n")))
	wire.Write(makeDockerFrame(0, []byte("ignored-stdin")))
	wire.Write(makeDockerFrame(1, nil))
	wire.Write(makeDockerFrame(1, []byte("world\n")))
	wire.Write(makeDockerFrame(2, []byte("err2")))

	var outBuf, errBuf bytes.Buffer
	if err := demuxDockerStream(&wire, &outBuf, &errBuf); err != nil {
		t.Fatalf("demuxDockerStream: %v", err)
	}
	if outBuf.String() != "hello world\n" {
		t.Fatalf("stdout = %q", outBuf.String())
	}
	if errBuf.String() != "err1\nerr2" {
		t.Fatalf("stderr = %q", errBuf.String())
	}

	bad := makeDockerFrame(1, []byte("abcdef"))
	if err := demuxDockerStream(bytes.NewReader(bad[:10]), &outBuf, &errBuf); err == nil {
		t.Fatal("expected error for truncated frame")
	}
}
