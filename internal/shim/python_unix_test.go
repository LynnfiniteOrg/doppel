//go:build !windows

package shim

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func dialTestAppSocket(ctx context.Context, path string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", path)
}

func TestPythonShimUnixBindLockBeforeListen(t *testing.T) {
	python := findPython(t)
	dir := t.TempDir()
	sockPath := appSocketPath(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	portStr := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()

	env := pythonEnv(t, "DOPPEL_APP_SOCKET="+sockPath, "DOPPEL_PORT="+portStr)

	const holderScript = `
import os, socket, sys
port = int(os.environ["DOPPEL_PORT"])
s = socket.socket()
s.bind(("127.0.0.1", port))
print("BOUND", flush=True)
sys.stdin.readline()
s.listen(1)
print("LISTENING", flush=True)
conn, _ = s.accept()
conn.sendall(b"OK")
conn.close()
s.close()
`
	cmd1 := exec.Command(python, "-c", holderScript)
	cmd1.Dir = dir
	cmd1.Env = env
	cmd1.Stderr = os.Stderr
	inPipe, err := cmd1.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	outPipe, err := cmd1.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd1.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd1.Process != nil {
			_ = cmd1.Process.Kill()
			_ = cmd1.Wait()
		}
	})

	rdr := bufio.NewReader(outPipe)
	line, err := rdr.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "BOUND" {
		t.Fatalf("holder failed to bind: %q (%v)", line, err)
	}

	const contenderScript = `
import errno, os, socket
s = socket.socket()
try:
    s.bind(("127.0.0.1", int(os.environ["DOPPEL_PORT"])))
    raise AssertionError("second bind before listen succeeded unexpectedly")
except OSError as exc:
    assert exc.errno == errno.EADDRINUSE, f"unexpected errno: {exc}"
finally:
    s.close()
`
	cmd2 := exec.Command(python, "-c", contenderScript)
	cmd2.Dir = dir
	cmd2.Env = env
	if out, err := cmd2.CombinedOutput(); err != nil {
		t.Fatalf("contender bind check failed: %v\n%s", err, out)
	}

	if _, err := io.WriteString(inPipe, "\n"); err != nil {
		t.Fatal(err)
	}
	inPipe.Close()
	line, err = rdr.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "LISTENING" {
		t.Fatalf("holder failed to listen: %q (%v)", line, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := dialTestAppSocket(ctx, sockPath)
	if err != nil {
		t.Fatalf("dial bound unix socket: %v", err)
	}
	got, err := io.ReadAll(conn)
	conn.Close()
	if err != nil || string(got) != "OK" {
		t.Fatalf("socket stolen or bad response: %q (%v)", got, err)
	}
	if err := cmd1.Wait(); err != nil {
		t.Fatalf("holder wait: %v", err)
	}

	const rebindScript = `
import os, socket
s = socket.socket()
s.bind(("127.0.0.1", int(os.environ["DOPPEL_PORT"])))
s.close()
`
	cmd3 := exec.Command(python, "-c", rebindScript)
	cmd3.Dir = dir
	cmd3.Env = env
	if out, err := cmd3.CombinedOutput(); err != nil {
		t.Fatalf("rebind after holder exit failed: %v\n%s", err, out)
	}

	const handoffHolderScript = `
import os, socket, sys
port = int(os.environ["DOPPEL_PORT"])
s = socket.socket()
s.bind(("127.0.0.1", port))
fd = s.detach()
s2 = socket.socket(fileno=fd)
print("BOUND", flush=True)
sys.stdin.readline()
s2.listen(1)
print("LISTENING", flush=True)
conn, _ = s2.accept()
conn.sendall(b"HANDOFF_OK")
conn.close()
s2.close()
`
	cmdH := exec.Command(python, "-c", handoffHolderScript)
	cmdH.Dir = dir
	cmdH.Env = env
	cmdH.Stderr = os.Stderr
	inPipeH, err := cmdH.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	outPipeH, err := cmdH.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmdH.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmdH.Process != nil {
			_ = cmdH.Process.Kill()
			_ = cmdH.Wait()
		}
	})
	rdrH := bufio.NewReader(outPipeH)
	if lineH, err := rdrH.ReadString('\n'); err != nil || strings.TrimSpace(lineH) != "BOUND" {
		t.Fatalf("handoff holder failed to bind: %q (%v)", lineH, err)
	}
	cmdContenderH := exec.Command(python, "-c", contenderScript)
	cmdContenderH.Dir = dir
	cmdContenderH.Env = env
	if out, err := cmdContenderH.CombinedOutput(); err != nil {
		t.Fatalf("contender bind check after pre-listen detach failed: %v\n%s", err, out)
	}
	if _, err := io.WriteString(inPipeH, "\n"); err != nil {
		t.Fatal(err)
	}
	inPipeH.Close()
	if lineH, err := rdrH.ReadString('\n'); err != nil || strings.TrimSpace(lineH) != "LISTENING" {
		t.Fatalf("handoff holder failed to listen: %q (%v)", lineH, err)
	}
	ctxH, cancelH := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelH()
	connH, err := dialTestAppSocket(ctxH, sockPath)
	if err != nil {
		t.Fatalf("dial handoff unix socket: %v", err)
	}
	gotH, err := io.ReadAll(connH)
	connH.Close()
	if err != nil || string(gotH) != "HANDOFF_OK" {
		t.Fatalf("handoff socket mismatch: %q (%v)", gotH, err)
	}
	if err := cmdH.Wait(); err != nil {
		t.Fatalf("handoff holder wait: %v", err)
	}

	const detachCloseHolderScript = `
import os, socket, sys
port = int(os.environ["DOPPEL_PORT"])
s = socket.socket()
s.bind(("127.0.0.1", port))
fd = s.detach()
os.close(fd)
print("CLOSED", flush=True)
sys.stdin.readline()
`
	cmdC := exec.Command(python, "-c", detachCloseHolderScript)
	cmdC.Dir = dir
	cmdC.Env = env
	cmdC.Stderr = os.Stderr
	inPipeC, err := cmdC.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	outPipeC, err := cmdC.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmdC.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmdC.Process != nil {
			_ = cmdC.Process.Kill()
			_ = cmdC.Wait()
		}
	})
	if lineC, err := bufio.NewReader(outPipeC).ReadString('\n'); err != nil || strings.TrimSpace(lineC) != "CLOSED" {
		t.Fatalf("detach-close holder failed: %q (%v)", lineC, err)
	}
	cmdRebindC := exec.Command(python, "-c", rebindScript)
	cmdRebindC.Dir = dir
	cmdRebindC.Env = env
	if out, err := cmdRebindC.CombinedOutput(); err != nil {
		t.Fatalf("rebind while detach-close holder alive failed: %v\n%s", err, out)
	}
	inPipeC.Close()
	if err := cmdC.Wait(); err != nil {
		t.Fatalf("detach-close holder wait: %v", err)
	}

	const detachSocketCloseHolderScript = `
import os, socket, sys
port = int(os.environ["DOPPEL_PORT"])
s = socket.socket()
s.bind(("127.0.0.1", port))
fd = s.detach()
socket.close(fd)
print("CLOSED", flush=True)
sys.stdin.readline()
`
	cmdSC := exec.Command(python, "-c", detachSocketCloseHolderScript)
	cmdSC.Dir = dir
	cmdSC.Env = env
	cmdSC.Stderr = os.Stderr
	inPipeSC, err := cmdSC.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	outPipeSC, err := cmdSC.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmdSC.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmdSC.Process != nil {
			_ = cmdSC.Process.Kill()
			_ = cmdSC.Wait()
		}
	})
	if lineSC, err := bufio.NewReader(outPipeSC).ReadString('\n'); err != nil || strings.TrimSpace(lineSC) != "CLOSED" {
		t.Fatalf("detach-socket-close holder failed: %q (%v)", lineSC, err)
	}
	cmdRebindSC := exec.Command(python, "-c", rebindScript)
	cmdRebindSC.Dir = dir
	cmdRebindSC.Env = env
	if out, err := cmdRebindSC.CombinedOutput(); err != nil {
		t.Fatalf("rebind while detach-socket-close holder alive failed: %v\n%s", err, out)
	}
	inPipeSC.Close()
	if err := cmdSC.Wait(); err != nil {
		t.Fatalf("detach-socket-close holder wait: %v", err)
	}
}
