package shim

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/LynnfiniteOrg/doppel/internal/clock"
)

const goProgram = `package main

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"time"
	"unsafe"
)

// atRandom returns the 16 bytes AT_RANDOM points to. /proc/self/auxv is the kernel's copy of the
// vector, but the bytes are the process's own.
func atRandom() string {
	data, err := os.ReadFile("/proc/self/auxv")
	if err != nil {
		panic(err)
	}
	for i := 0; i+16 <= len(data); i += 16 {
		if binary.LittleEndian.Uint64(data[i:]) == 25 {
			p := (*[16]byte)(unsafe.Pointer(uintptr(binary.LittleEndian.Uint64(data[i+8:]))))
			return hex.EncodeToString(p[:])
		}
	}
	panic("no AT_RANDOM")
}

func main() {
	b := make([]byte, 16)
	rand.Read(b)
	start := time.Now()
	time.Sleep(20 * time.Millisecond)
	moved := time.Since(start) >= 20*time.Millisecond
	fmt.Print(hex.EncodeToString(b), " ", time.Now().UnixNano(), " ", atRandom(), " ", moved)
	if len(os.Args) == 1 {
		out, err := exec.Command(os.Args[0], "child").Output()
		if err != nil {
			panic(err)
		}
		fmt.Print(" ", string(out))
	}
	fmt.Println()
}
`

func buildStatic(t *testing.T, source string) string {
	t.Helper()
	return buildGo(t, source, "1.22")
}

func testKernel(t *testing.T) {
	t.Helper()
	requireCI(t, KernelAvailable())
}

func runKernel(t *testing.T, k Kernel, bin string) []string {
	t.Helper()
	cmd := exec.Command(bin)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = out
	stop, err := k.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("%v: %s", err, stderr.String())
	}
	data, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(string(data))
	if len(f) != 8 || f[3] != "true" || f[7] != "true" {
		t.Fatalf("want eight fields and moving monotonic clocks, got %q", data)
	}
	return f
}

func TestKernelFixesStaticGoPrograms(t *testing.T) {
	testKernel(t)
	bin := buildStatic(t, goProgram)
	k := Kernel{Clock: "2026-01-05T09:00:00.25Z", Seed: "s/app"}
	a, b := runKernel(t, k, bin), runKernel(t, k, bin)
	if strings.Join(a[:5], " ") != strings.Join(b[:5], " ") {
		t.Fatalf("the same seed should give the same output:\n%v\n%v", a, b)
	}
	want, _ := time.Parse(time.RFC3339Nano, k.Clock)
	if a[1] != strconv.FormatInt(want.UnixNano(), 10) {
		t.Errorf("clock: got %s, want %d", a[1], want.UnixNano())
	}
	if a[4] == a[0] {
		t.Errorf("the child should read its own stream, got the parent's bytes")
	}
	if a[5] != a[1] {
		t.Errorf("the child should see the fixed clock %s, got %s", a[1], a[5])
	}
	if a[6] != b[6] || a[6] == a[2] {
		t.Errorf("the child AT_RANDOM should match across runs and differ from parent: a=%v b=%v", a, b)
	}
	c := runKernel(t, Kernel{Clock: k.Clock, Seed: "s/other"}, bin)
	if c[0] == a[0] || c[2] == a[2] || c[4] == a[4] || c[6] == a[6] {
		t.Errorf("another seed should give other random values: %v %v", a, c)
	}
	d := runKernel(t, Kernel{Seed: k.Seed}, bin)
	if d[0] != a[0] || d[2] != a[2] || d[4] != a[4] || d[6] != a[6] {
		t.Errorf("randomness without a clock: got %v, want %v", d, a)
	}
	if now := time.Now().UnixNano(); abs(mustInt(t, d[1])-now) > int64(time.Minute) || abs(mustInt(t, d[5])-now) > int64(time.Minute) {
		t.Errorf("without a clock the program and child should see the real time, got %s %s", d[1], d[5])
	}
}

func TestKernelFixesWrappedStaticGoPrograms(t *testing.T) {
	testKernel(t)
	bin := buildStatic(t, goProgram)
	k := Kernel{Clock: "2026-01-05T09:00:00.25Z", Seed: "s/app"}
	runWrapped := func(wrapper string, args ...string) []string {
		t.Helper()
		cmd := exec.Command(wrapper, args...)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := os.CreateTemp(t.TempDir(), "out")
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stdout = out
		stop, err := k.Start(cmd)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		if err := cmd.Wait(); err != nil {
			t.Fatalf("%v: %s", err, stderr.String())
		}
		data, err := os.ReadFile(out.Name())
		if err != nil {
			t.Fatal(err)
		}
		f := strings.Fields(string(data))
		if len(f) != 8 || f[3] != "true" || f[7] != "true" {
			t.Fatalf("want eight fields and moving monotonic clocks, got %q", data)
		}
		return f
	}
	want, _ := time.Parse(time.RFC3339Nano, k.Clock)
	wantClock := strconv.FormatInt(want.UnixNano(), 10)
	for _, tc := range []struct {
		name string
		bin  string
		args []string
	}{
		{"sh", "/bin/sh", []string{"-c", `exec "$1"`, "sh", bin}},
		{"env", "/usr/bin/env", []string{bin}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := os.Stat(tc.bin); err != nil {
				t.Skip(err)
			}
			a, b := runWrapped(tc.bin, tc.args...), runWrapped(tc.bin, tc.args...)
			if strings.Join(a, " ") != strings.Join(b, " ") {
				t.Fatalf("wrapped runs diverged:\n%v\n%v", a, b)
			}
			if a[1] != wantClock || a[5] != wantClock {
				t.Fatalf("wrapped clock mismatch: parent=%s child=%s want=%s", a[1], a[5], wantClock)
			}
			if a[0] == a[4] || a[2] == a[6] {
				t.Fatalf("child collided with parent under wrapper: %v", a)
			}
		})
	}
}

func TestKernelHidesVDSOInChild(t *testing.T) {
	testKernel(t)
	_, err := compiler()
	requireCI(t, err)
	bin := filepath.Join(t.TempDir(), "auxv")
	compileC(t, `#include <sys/auxv.h>
#include <sys/random.h>
#include <stdio.h>
int main(void) {
  if (getauxval(AT_SYSINFO_EHDR)) return 1;
  for (int i = 0; i < 2; i++) {
    unsigned long long n;
    if (getrandom(&n, sizeof n, 0) != sizeof n) return 2;
    printf("%016llx\n", n);
  }
}`, "-o", bin, "-x", "c", "-")
	run := func() []string {
		cmd := exec.Command("/bin/sh", "-c", `"$1" & wait $!`, "sh", bin)
		var out strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &out
		stop, err := Kernel{Seed: "s"}.Start(cmd)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		if err := cmd.Wait(); err != nil {
			t.Fatalf("child auxv/getrandom: %v: %s", err, out.String())
		}
		return strings.Fields(out.String())
	}
	a, b := run(), run()
	if len(a) != 2 || a[0] == a[1] || !slices.Equal(a, b) {
		t.Fatalf("want two distinct repeatable child draws, got %v and %v", a, b)
	}
}

func TestKernelReportsExecErrors(t *testing.T) {
	testKernel(t)
	cmd := exec.Command(filepath.Join(t.TempDir(), "missing"))
	_, err := Kernel{Seed: "s"}.Start(cmd)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("want a not-exist error, got %v", err)
	}
	if !strings.Contains(err.Error(), "missing") {
		t.Fatalf("the error should name the command: %v", err)
	}
}

func mustInt(t *testing.T, s string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func abs(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

func TestKernelFixesPython(t *testing.T) {
	testKernel(t)
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	run := func(seed string) string {
		t.Helper()
		cmd := exec.Command(python, "-c", `import datetime, os, random, uuid
print(random.random(), uuid.uuid4(), os.urandom(8).hex(), hash("doppel"), datetime.datetime.now(datetime.timezone.utc).isoformat())`)
		var out strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &out
		stop, err := Kernel{Clock: "2026-01-05T09:00:00Z", Seed: seed}.Start(cmd)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		if err := cmd.Wait(); err != nil {
			t.Fatalf("%v: %s", err, out.String())
		}
		return strings.TrimSpace(out.String())
	}
	a, b, c := run("s/app"), run("s/app"), run("s/other")
	if a != b {
		t.Fatalf("the same seed should give the same output:\n%s\n%s", a, b)
	}
	if !strings.HasSuffix(a, "2026-01-05T09:00:00+00:00") {
		t.Errorf("want the fixed clock: %s", a)
	}
	if strings.Fields(a)[0] == strings.Fields(c)[0] {
		t.Errorf("another seed should give other values: %s %s", a, c)
	}
}

const edgeProgram = `package main

import (
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"
)

func init() { runtime.LockOSThread() }

func main() {
	switch os.Args[1] {
	case "forward", "reverse":
		var start [4]chan struct{}
		done := make(chan []byte)
		for i := range start {
			start[i] = make(chan struct{})
			go func(i int) {
				runtime.LockOSThread()
				done <- nil
				<-start[i]
				if i >= 2 {
					if err := os.WriteFile("/proc/thread-self/comm", []byte(fmt.Sprint("worker", i)), 0); err != nil {
						panic(err)
					}
				}
				b := make([]byte, []int{16, 32, 16, 16}[i])
				rand.Read(b)
				done <- b
			}(i)
			<-done
		}
		var draws [4][]byte
		for i := range start {
			if os.Args[1] == "reverse" {
				i = len(start)-1-i
			}
			close(start[i])
			draws[i] = <-done
		}
		fmt.Printf("%x %x %x %x\n", draws[0], draws[1], draws[2], draws[3])
	case "signals":
		signal.Notify(make(chan os.Signal, 1), syscall.SIGUSR1)
		// Signal the reading thread itself: a process-wide signal usually lands on another one.
		runtime.LockOSThread()
		pid, tid := os.Getpid(), syscall.Gettid()
		go func() {
			for {
				syscall.Tgkill(pid, tid, syscall.SIGUSR1)
				time.Sleep(50 * time.Microsecond)
			}
		}()
		h := sha256.New()
		b := make([]byte, 1)
		for i := 0; i < 3000; i++ {
			rand.Read(b)
			h.Write(b)
		}
		fmt.Printf("%x\n", h.Sum(nil))
	case "undumpable":
		if _, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_DUMPABLE, 0, 0); e != 0 {
			panic(e)
		}
		b := make([]byte, 8)
		rand.Read(b)
		fmt.Println(len(b), time.Now().Year())
	}
}
`

func runEdge(t *testing.T, bin, mode string) string {
	t.Helper()
	cmd := exec.Command(bin, mode)
	out, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	cmd.Stdout, cmd.Stderr = out, out
	stop, err := Kernel{Clock: "2026-01-05T09:00:00Z", Seed: "s"}.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	err = cmd.Wait()
	data, _ := os.ReadFile(out.Name())
	if err != nil {
		t.Fatalf("%s: %v: %s", mode, err, data)
	}
	return strings.TrimSpace(string(data))
}

func TestKernelThreadDrawOrder(t *testing.T) {
	testKernel(t)
	bin := buildStatic(t, edgeProgram)
	a, b := runEdge(t, bin, "forward"), runEdge(t, bin, "reverse")
	if a != b {
		t.Fatalf("reversing goroutine draws changed their bytes:\n%s\n%s", a, b)
	}
	draws := strings.Fields(a)
	if len(draws) != 4 || draws[0] == draws[2] || draws[0] == draws[3] || draws[2] == draws[3] {
		t.Fatalf("want distinct worker draws, got %q", a)
	}
}

func TestKernelStreamSurvivesSignals(t *testing.T) {
	testKernel(t)
	bin := buildStatic(t, edgeProgram)
	first := runEdge(t, bin, "signals")
	for i := 0; i < 3; i++ {
		if got := runEdge(t, bin, "signals"); got != first {
			t.Fatalf("run %d drew other bytes: %s, want %s", i+2, got, first)
		}
	}
}

func TestKernelFallsBackForUnreachableMemory(t *testing.T) {
	testKernel(t)
	bin := buildStatic(t, edgeProgram)
	if got, want := runEdge(t, bin, "undumpable"), "8 "+strconv.Itoa(time.Now().Year()); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestKernelRunsExecuteOnlyBinaries(t *testing.T) {
	testKernel(t)
	bin := buildStatic(t, edgeProgram)
	if err := os.Chmod(bin, 0o111); err != nil {
		t.Fatal(err)
	}
	got := runEdge(t, bin, "undumpable")
	if want := "8 " + strconv.Itoa(time.Now().Year()); !strings.HasSuffix(got, want) || !strings.Contains(got, "kernel shim couldn't prepare") {
		t.Fatalf("got %q, want the real clock and a note", got)
	}
}

const treeProgram = `package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func main() {
	b := make([]byte, 16)
	rand.Read(b)
	fmt.Print(hex.EncodeToString(b))
	if len(os.Args) > 1 {
		return
	}
	got := map[string]string{}
	plain := 0
	for _, kind := range strings.Split(os.Getenv("ORDER"), ",") {
		cmd := exec.Command(os.Args[0], "child")
		name := kind
		if kind == "keyed" {
			cmd.Env = append(os.Environ(), "DOPPEL_SEED=s/app/tree.1")
		} else {
			plain++
			name = fmt.Sprint("plain", plain)
		}
		out, err := cmd.Output()
		if err != nil {
			panic(err)
		}
		got[name] = string(out)
	}
	fmt.Println("", got["plain1"], got["plain2"], got["keyed"])
}
`

func TestKernelStreamPerProcess(t *testing.T) {
	testKernel(t)
	bin := buildStatic(t, treeProgram)
	run := func(order string) []string {
		t.Helper()
		cmd := exec.Command(bin)
		cmd.Env = append(os.Environ(), "DOPPEL_SEED=s/app", "ORDER="+order)
		var out, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &stderr
		stop, err := Kernel{Seed: "s/app"}.Start(cmd)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		if err := cmd.Wait(); err != nil {
			t.Fatalf("%v: %s", err, stderr.String())
		}
		f := strings.Fields(out.String())
		if len(f) != 4 {
			t.Fatalf("want four values, got %q", out.String())
		}
		return f
	}
	a, b := run("plain,plain,keyed"), run("plain,plain,keyed")
	if strings.Join(a, " ") != strings.Join(b, " ") {
		t.Fatalf("the same programs run in turn should read the same bytes:\n%v\n%v", a, b)
	}
	seen := map[string]bool{}
	for _, v := range a {
		if seen[v] {
			t.Fatalf("two processes read the same bytes: %v", a)
		}
		seen[v] = true
	}
	c := run("keyed,plain,plain")
	if c[3] != a[3] {
		t.Errorf("a child with its own key should read the same bytes wherever it starts: %s, %s", a[3], c[3])
	}
	if c[0] != a[0] || c[1] != a[1] || c[2] != a[2] {
		t.Errorf("the parent and the children sharing its key should not depend on the keyed child: %v %v", a, c)
	}
	if single := runEdgeFirst(t, bin); single != a[0] {
		t.Errorf("the command's own process read %s, want %s", a[0], single)
	}
}

func runEdgeFirst(t *testing.T, bin string) string {
	t.Helper()
	cmd := exec.Command(bin, "alone")
	cmd.Env = append(os.Environ(), "DOPPEL_SEED=s/app")
	var out strings.Builder
	cmd.Stdout = &out
	stop, err := Kernel{Seed: "s/app"}.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out.String())
}

const requestProgram = `package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
)

func main() {
	in := bufio.NewScanner(os.Stdin)
	b := make([]byte, 16)
	for in.Scan() {
		k, _ := strconv.Atoi(in.Text())
		for i := 0; i < k; i++ {
			rand.Read(b)
		}
		fmt.Println(hex.EncodeToString(b))
	}
}
`

func TestKernelStreamPerRequest(t *testing.T) {
	testKernel(t)
	bin := buildStatic(t, requestProgram)
	run := func(follow, extra bool) []string {
		t.Helper()
		var mu sync.Mutex
		label := ""
		k := Kernel{Seed: "s/app"}
		if follow {
			k.Request = func() string {
				mu.Lock()
				defer mu.Unlock()
				return label
			}
		}
		cmd := exec.Command(bin)
		cmd.Env = append(os.Environ(), "DOPPEL_SEED=s/app")
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		stop, err := k.Start(cmd)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		lines := bufio.NewScanner(stdout)
		var out []string
		for _, step := range []struct{ label, draws string }{{"", "1"}, {"1", map[bool]string{false: "1", true: "2"}[extra]}, {"2", "1"}} {
			mu.Lock()
			label = step.label
			mu.Unlock()
			fmt.Fprintln(stdin, step.draws)
			if !lines.Scan() {
				t.Fatalf("the program stopped: %v", lines.Err())
			}
			out = append(out, lines.Text())
		}
		stdin.Close()
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	a, b := run(true, false), run(true, true)
	if a[0] != b[0] || a[2] != b[2] {
		t.Errorf("following requests, a draw more in request 1 moved startup's or request 2's bytes:\n%v\n%v", a, b)
	}
	if a[1] == b[1] {
		t.Errorf("request 1's last draw should differ when it draws twice: %v %v", a, b)
	}
	if again := run(true, false); strings.Join(again, " ") != strings.Join(a, " ") {
		t.Errorf("the same draws should repeat:\n%v\n%v", a, again)
	}
	if c, d := run(false, false), run(false, true); c[2] == d[2] {
		t.Errorf("without following requests, request 2 should have moved: %v %v", c, d)
	}
}

const clockLines = `package main

import (
	"bufio"
	"fmt"
	"os"
	"time"
)

func main() {
	fmt.Println(time.Now().UnixNano())
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		fmt.Println(time.Now().UnixNano())
	}
}
`

func TestKernelFollowsTheClockFile(t *testing.T) {
	testKernel(t)
	bin := buildStatic(t, clockLines)
	base := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	clk, err := clock.Stepped(base, time.Second, filepath.Join(t.TempDir(), clock.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer clk.Close()
	cmd := exec.Command(bin)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stop, err := Kernel{Clock: clk.Env()["DOPPEL_CLOCK"], ClockFile: clk.Env()[clock.FileVar], Seed: "s"}.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	lines := bufio.NewScanner(out)
	expect := func(n int64) {
		t.Helper()
		if !lines.Scan() {
			t.Fatalf("no output: %v", lines.Err())
		}
		if want := base.Add(time.Duration(n) * time.Second).UnixNano(); lines.Text() != strconv.FormatInt(want, 10) {
			t.Errorf("at request %d: %s, want %d", n, lines.Text(), want)
		}
	}
	expect(0)
	for _, n := range []int64{2, 5} {
		clk.At(n)
		io.WriteString(in, "go\n")
		expect(n)
	}
	in.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestKernelDoesNotLeakFDs(t *testing.T) {
	testKernel(t)
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip(err)
	}
	cmd := exec.Command("/bin/sh", "-c", `for f in /proc/self/fd/*; do if [ -e "$f" ]; then echo "${f##*/}:$(readlink "$f" || true)"; fi; done`)
	var buf strings.Builder
	cmd.Stdout, cmd.Stderr = &buf, &buf
	stop, err := Kernel{Seed: "s/fd"}.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("%v: %s", err, buf.String())
	}
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		fdText, target, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		fdNum, convErr := strconv.Atoi(fdText)
		if convErr != nil || fdNum <= 2 {
			continue
		}
		if strings.HasPrefix(target, "socket:[") || target == "/dev/null" {
			t.Fatalf("leaked fd %d -> %s in child:\n%s", fdNum, target, buf.String())
		}
	}
}

func TestKernelPreservesGroupStop(t *testing.T) {
	testKernel(t)
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip(err)
	}
	cmd := exec.Command("/bin/sh", "-c", `echo "stopped $$"; kill -STOP $$; echo resumed`)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	stop, err := Kernel{Seed: "s/stop"}.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	lines := bufio.NewScanner(stdout)
	if !lines.Scan() {
		t.Fatalf("expected stopped line: %v (%s)", lines.Err(), stderr.String())
	}
	fields := strings.Fields(lines.Text())
	if len(fields) != 2 || fields[0] != "stopped" {
		t.Fatalf("unexpected first line %q", lines.Text())
	}
	shPid, err := strconv.Atoi(fields[1])
	if err != nil {
		t.Fatalf("bad pid in %q: %v", lines.Text(), err)
	}

	nextLine := make(chan string, 1)
	go func() {
		if lines.Scan() {
			nextLine <- lines.Text()
		}
		close(nextLine)
	}()

	deadline := time.Now().Add(2 * time.Second)
	inStop := false
	for time.Now().Before(deadline) {
		stat, err := os.ReadFile("/proc/" + strconv.Itoa(shPid) + "/stat")
		if err == nil {
			if i := strings.LastIndexByte(string(stat), ')'); i >= 0 {
				rest := strings.Fields(string(stat)[i+1:])
				if len(rest) > 0 && (rest[0] == "t" || rest[0] == "T") {
					inStop = true
					break
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !inStop {
		t.Fatalf("child pid %d never entered stopped state", shPid)
	}

	select {
	case early, ok := <-nextLine:
		t.Fatalf("child pid %d resumed or exited before SIGCONT: %q (ok=%v)", shPid, early, ok)
	case <-time.After(150 * time.Millisecond):
	}

	if err := unix.Kill(shPid, unix.SIGCONT); err != nil {
		t.Fatalf("SIGCONT %d: %v", shPid, err)
	}
	select {
	case got, ok := <-nextLine:
		if !ok || got != "resumed" {
			t.Fatalf("expected resumed line after SIGCONT, got %q (ok=%v, err=%v)", got, ok, lines.Err())
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for resumed line after SIGCONT")
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("%v: %s", err, stderr.String())
	}
}

func TestKernelTracerSurvivesSIGHUP(t *testing.T) {
	testKernel(t)
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip(err)
	}
	cmd := exec.Command("/bin/sh", "-c", `trap 'echo got_hup; exit 0' HUP; echo ready; while true; do sleep 0.05; done`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	stop, err := Kernel{Seed: "s/hup"}.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	lines := bufio.NewScanner(stdout)
	if !lines.Scan() || lines.Text() != "ready" {
		t.Fatalf("expected ready line, got %q (%v, %s)", lines.Text(), lines.Err(), stderr.String())
	}
	if err := unix.Kill(-cmd.Process.Pid, unix.SIGHUP); err != nil {
		t.Fatalf("SIGHUP group %d: %v", cmd.Process.Pid, err)
	}
	if !lines.Scan() || lines.Text() != "got_hup" {
		t.Fatalf("expected got_hup after SIGHUP, got %q (%v, %s)", lines.Text(), lines.Err(), stderr.String())
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("%v: %s", err, stderr.String())
	}
}

func TestKernelCopiesLeaveBeforeSlowPackagesInitialize(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestThatDoesNotExist$")
	cmd.Env = append(os.Environ(), "GODEBUG=inittrace=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	order := map[string]int{}
	for line := range strings.SplitSeq(string(out), "\n") {
		if f := strings.Fields(line); len(f) > 2 && f[0] == "init" && f[2][0] == '@' {
			order[f[1]] = len(order) + 1
		}
	}
	const stub = "github.com/LynnfiniteOrg/doppel/internal/shim/kernelstub"
	if order[stub] == 0 || order["net/http"] == 0 {
		t.Fatalf("the trace names neither %s nor net/http:\n%s", stub, out)
	}
	for _, later := range []string{"net/http", "regexp", "crypto/tls", "github.com/LynnfiniteOrg/doppel/internal/shim"} {
		if order[later] != 0 && order[later] < order[stub] {
			t.Errorf("%s initializes before %s (%d before %d)", later, stub, order[later], order[stub])
		}
	}
}
