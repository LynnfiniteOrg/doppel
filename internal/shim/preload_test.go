package shim

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/clock"
)

func testPreload(t *testing.T) Preload {
	t.Helper()
	p, err := BuildPreload(t.TempDir())
	if err != nil && runtime.GOOS == "windows" {
		t.Skip(err)
	}
	requireCI(t, err)
	return p
}

const clockProgram = `#include <stdio.h>
#include <sys/time.h>
#include <time.h>
#include <unistd.h>
int main(void) {
  struct timespec ts, m1, m2;
  struct timeval tv;
  clock_gettime(CLOCK_REALTIME, &ts);
  gettimeofday(&tv, NULL);
  clock_gettime(CLOCK_MONOTONIC, &m1);
  usleep(20000);
  clock_gettime(CLOCK_MONOTONIC, &m2);
  printf("%lld %ld %lld %ld %lld %d\n", (long long)ts.tv_sec, ts.tv_nsec, (long long)tv.tv_sec,
         (long)tv.tv_usec, (long long)time(NULL), m2.tv_nsec != m1.tv_nsec || m2.tv_sec != m1.tv_sec);
  return 0;
}
`

func TestPreloadFixesTheWallClock(t *testing.T) {
	p := testPreload(t)
	if q, err := BuildPreload(filepath.Dir(p.Path)); err != nil || q != p {
		t.Fatalf("a second build should reuse the first: %+v %v", q, err)
	}
	bin := filepath.Join(t.TempDir(), "clock")
	compileC(t, clockProgram, "-o", bin, "-x", "c", "-")
	read := func(clock string) []int64 {
		t.Helper()
		cmd := preloaded(p, bin)
		cmd.Env = append(cmd.Env, "DOPPEL_CLOCK="+clock)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		var n []int64
		for _, f := range strings.Fields(string(out)) {
			v, err := strconv.ParseInt(f, 10, 64)
			if err != nil {
				t.Fatalf("bad output %q", out)
			}
			n = append(n, v)
		}
		if len(n) != 6 || n[5] != 1 {
			t.Fatalf("want six numbers and a moving monotonic clock, got %q", out)
		}
		return n
	}
	for _, c := range []struct {
		clock     string
		sec, nsec int64
	}{
		{"2026-01-05T09:00:00Z", 1767603600, 0},
		{"2026-01-05T10:30:00.25+01:30", 1767603600, 250000000},
		{"1969-12-31T23:59:59-00:00", -1, 0},
	} {
		got := read(c.clock)
		if want := []int64{c.sec, c.nsec, c.sec, c.nsec / 1000, c.sec, 1}; !slices.Equal(got, want) {
			t.Errorf("DOPPEL_CLOCK=%s: got %v, want %v", c.clock, got, want)
		}
	}

	for _, clock := range []string{"", "tomorrow", "2026-01-05T09:00:00"} {
		got := read(clock)
		if now := time.Now().Unix(); got[0] < now-60 || got[0] > now+60 || got[4] < now-60 {
			t.Errorf("DOPPEL_CLOCK=%q: want the real time, got %v", clock, got)
		}
	}
}

func TestPreloadDeepBoundPlugin(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("RTLD_DEEPBIND is a Linux loader extension")
	}
	p := testPreload(t)
	dir := t.TempDir()
	plugin := filepath.Join(dir, "plugin.so")
	loader := filepath.Join(dir, "loader")
	compileC(t, `#include <time.h>
long long plugin_time(void) { struct timespec ts; clock_gettime(CLOCK_REALTIME, &ts); return ts.tv_sec; }`, "-shared", "-fPIC", "-o", plugin, "-x", "c", "-")
	compileC(t, `#define _GNU_SOURCE
#include <dlfcn.h>
#include <stdio.h>
int main(int argc, char **argv) {
  void *lib = dlopen(argv[1], RTLD_NOW | RTLD_DEEPBIND);
  if (!lib) { fprintf(stderr, "%s", dlerror()); return 1; }
  long long (*read_time)(void) = dlsym(lib, "plugin_time");
  printf("%lld", read_time());
}`, "-o", loader, "-x", "c", "-", "-ldl")
	for _, clock := range []string{"2026-01-05T09:00:00Z", ""} {
		cmd := preloaded(p, loader, plugin)
		cmd.Env = append(cmd.Env, "DOPPEL_CLOCK="+clock)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		got, err := strconv.ParseInt(string(out), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		if clock != "" && got != 1767603600 {
			t.Fatalf("deep-bound plugin saw real time: %s", out)
		}
		if clock == "" && (got < time.Now().Unix()-60 || got > time.Now().Unix()+60) {
			t.Fatalf("inactive shim changed plugin time: %s", out)
		}
	}
}

const urandomProgram = `#include <fcntl.h>
#include <stdio.h>
#include <unistd.h>
static volatile int rdonly = O_RDONLY;
static volatile size_t want = 16;
static int show(const char *path) {
  unsigned char b[16];
  int fd = open(path, rdonly);
  if (fd < 0 || read(fd, b, want) != 16) return -1;
  for (int i = 0; i < 16; i++) printf("%02x", b[i]);
  printf(" ");
  return fd;
}
int main(int argc, char **argv) {
  int fd = show("/dev/urandom");
  if (fd < 0 || show("/dev/random") < 0) return 1;
  close(fd);
  char text[6] = {0};
  int f = open(argv[1], O_RDONLY);
  if (f != fd || read(f, text, 5) != 5) return 2;
  printf("%s\n", text);
  return 0;
}
`

func TestPreloadSeedsURandom(t *testing.T) {
	p := testPreload(t)
	if runtime.GOOS == "linux" {
		requireCI(t, KernelAvailable())
	}
	dir := t.TempDir()
	bin, file := filepath.Join(dir, "urandom"), filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	compileC(t, urandomProgram, "-O2", "-U_FORTIFY_SOURCE", "-D_FORTIFY_SOURCE=2", "-o", bin, "-x", "c", "-")
	var err error
	run := func(seed string) []string {
		t.Helper()
		cmd := preloaded(p, bin, file)
		var out strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &out
		if seed == "" {
			err = cmd.Run()
		} else {
			cmd.Env = append(cmd.Env, "DOPPEL_SEED="+seed)
			if runtime.GOOS != "linux" {
				err = cmd.Run()
			} else if stop, startErr := (Kernel{Seed: seed}).Start(cmd); startErr != nil {
				t.Fatal(startErr)
			} else {
				err = cmd.Wait()
				stop()
			}
		}
		f := strings.Fields(out.String())
		if err != nil || len(f) != 3 || f[2] != "hello" {
			t.Fatalf("want two devices' bytes and the file through the reused descriptor: %v: %s", err, out.String())
		}
		return f
	}
	a, b := run("s/app"), run("s/app")
	if !slices.Equal(a, b) {
		t.Fatalf("the same seed should give the same bytes:\n%v\n%v", a, b)
	}
	if a[0] == a[1] {
		t.Errorf("each read should draw further along the stream: %v", a)
	}
	if c := run("s/other"); c[0] == a[0] || c[1] == a[1] {
		t.Errorf("another seed should give other bytes: %v %v", a, c)
	}
	if d, e := run(""), run(""); d[0] == e[0] {
		t.Errorf("without a seed the bytes should be real: %v %v", d, e)
	}
}

const steppedProgram = `#include <stdio.h>
#include <sys/time.h>
#include <sys/wait.h>
#include <time.h>
#include <unistd.h>
static void show(const char *who) {
  struct timespec ts;
  struct timeval tv;
  clock_gettime(CLOCK_REALTIME, &ts);
  gettimeofday(&tv, NULL);
  printf("%s %lld %ld %lld %ld %lld\n", who, (long long)ts.tv_sec, ts.tv_nsec, (long long)tv.tv_sec, (long)tv.tv_usec, (long long)time(NULL));
  fflush(stdout);
}
int main(void) {
  char line[16];
  int p[2];
  pipe(p);
  pid_t child = fork();
  if (child == 0) {
    close(p[1]);
    char c;
    while (read(p[0], &c, 1) == 1) show("child");
    return 0;
  }
  close(p[0]);
  show("parent");
  while (fgets(line, sizeof line, stdin)) {
    show("parent");
    write(p[1], "x", 1);
    usleep(100000);
  }
  close(p[1]);
  waitpid(child, NULL, 0);
  return 0;
}
`

func TestPreloadFollowsTheClockFile(t *testing.T) {
	p := testPreload(t)
	dir := t.TempDir()
	src, bin := filepath.Join(dir, "stepped.c"), filepath.Join(dir, "stepped")
	if err := os.WriteFile(src, []byte(steppedProgram), 0o644); err != nil {
		t.Fatal(err)
	}
	cc, err := compiler()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(cc[0], append(cc[1:], "-o", bin, src)...).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	base := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	clk, err := clock.Stepped(base, 1500*time.Millisecond, filepath.Join(dir, clock.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer clk.Close()
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), p.Variable+"="+p.Env(os.Getenv(p.Variable)))
	for k, v := range clk.Env() {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	lines := bufio.NewScanner(out)
	expect := func(who string, n int64) {
		t.Helper()
		if !lines.Scan() {
			t.Fatalf("no output: %v", lines.Err())
		}
		at := base.Add(time.Duration(n) * 1500 * time.Millisecond)
		want := fmt.Sprintf("%s %d %d %d %d %d", who, at.Unix(), at.Nanosecond(), at.Unix(), at.Nanosecond()/1000, at.Unix())
		if got := lines.Text(); got != want {
			t.Errorf("at request %d: %q, want %q", n, got, want)
		}
	}
	expect("parent", 0)
	for _, n := range []int64{1, 3} {
		clk.At(n)
		io.WriteString(in, "go\n")
		expect("parent", n)
		expect("child", n)
	}
	in.Close()

	early := filepath.Join(dir, "early")
	if err := os.WriteFile(early, make([]byte, 8), 0o644); err != nil {
		t.Fatal(err)
	}
	run := exec.Command(bin)
	run.Env = append(os.Environ(), p.Variable+"="+p.Env(os.Getenv(p.Variable)), "DOPPEL_CLOCK=2026-01-05T09:00:00Z", clock.FileVar+"="+early)
	got, err := run.Output()
	if err != nil {
		t.Fatal(err)
	}
	if want := "parent 1767603600 0 1767603600 0 1767603600\n"; string(got) != want {
		t.Errorf("early file: %q, want %q", got, want)
	}
}

const urandomVariantProgram = `#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <unistd.h>
static volatile int rdonly = O_RDONLY;
static volatile size_t want = 16;
static void hex(const unsigned char *b, int n) {
  for (int i = 0; i < n; i++) printf("%02x", b[i]);
  printf(" ");
}
int main(int argc, char **argv) {
  unsigned char b[16];
  int fd1 = openat(AT_FDCWD, "/dev/urandom", rdonly);
  if (fd1 < 0 || read(fd1, b, want) != 16) return 1;
  hex(b, 16);
  close(fd1);

  int devfd = open("/dev", O_RDONLY);
  if (devfd < 0) return 2;
  int fd2 = openat(devfd, "urandom", rdonly);
  close(devfd);
  if (fd2 < 0 || read(fd2, b, want) != 16) return 3;
  hex(b, 16);
  close(fd2);

  FILE *fp = fopen("/dev/urandom", "rb");
  if (!fp) return 4;
  if (fread(b, 1, 16, fp) != 16) return 5;
  hex(b, 16);
  if (ungetc('Q', fp) != 'Q') return 6;
  if (getenv("DOPPEL_SEED") && ungetc('R', fp) != EOF) return 11;
  int pushed_ch = fgetc(fp);
  if (pushed_ch != 'Q') return 7;
  int ch = fgetc(fp);
  if (ch < 0) return 8;
  printf("%c:%02x ", pushed_ch, ch);
  fclose(fp);

  FILE *norm = fopen(argv[1], "rb");
  if (!norm) return 9;
  char text[6] = {0};
  if (fread(text, 1, 5, norm) != 5) return 10;
  fclose(norm);
  printf("%s\n", text);
  return 0;
}
`

func TestPreloadSeedsURandomVariants(t *testing.T) {
	p := testPreload(t)
	if runtime.GOOS == "linux" {
		requireCI(t, KernelAvailable())
	}
	dir := t.TempDir()
	bin, file := filepath.Join(dir, "urandom-variants"), filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	compileC(t, urandomVariantProgram, "-O2", "-U_FORTIFY_SOURCE", "-D_FORTIFY_SOURCE=2", "-o", bin, "-x", "c", "-")
	run := func(seed string) []string {
		t.Helper()
		cmd := preloaded(p, bin, file)
		var out strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &out
		var err error
		if seed == "" {
			err = cmd.Run()
		} else {
			cmd.Env = append(cmd.Env, "DOPPEL_SEED="+seed)
			if runtime.GOOS != "linux" {
				err = cmd.Run()
			} else if stop, startErr := (Kernel{Seed: seed}).Start(cmd); startErr != nil {
				t.Fatal(startErr)
			} else {
				err = cmd.Wait()
				stop()
			}
		}
		f := strings.Fields(out.String())
		if err != nil || len(f) != 5 || f[4] != "hello" {
			t.Fatalf("want four seeded reads and normal file: %v: %s", err, out.String())
		}
		return f
	}
	a, b := run("s/app"), run("s/app")
	if !slices.Equal(a, b) {
		t.Fatalf("the same seed should give the same bytes:\n%v\n%v", a, b)
	}
	if a[0] == a[1] || a[1] == a[2] {
		t.Errorf("each variant should draw along the stream: %v", a)
	}
	if !strings.HasPrefix(a[3], "Q:") {
		t.Errorf("ungetc did not push Q before next byte: %v", a)
	}
	if c := run("s/other"); c[0] == a[0] || c[2] == a[2] {
		t.Errorf("another seed should give other bytes: %v %v", a, c)
	}
	if d, e := run(""), run(""); d[0] == e[0] || d[2] == e[2] {
		t.Errorf("without a seed the bytes should be real: %v %v", d, e)
	}
}

const timespecProgram = `#include <stdio.h>
#include <time.h>
int main(void) {
#ifdef TIME_UTC
  struct timespec ts;
  if (timespec_get(&ts, TIME_UTC) != TIME_UTC) return 1;
  printf("%lld %ld\n", (long long)ts.tv_sec, ts.tv_nsec);
#else
  printf("unsupported\n");
#endif
  return 0;
}
`

func TestPreloadFixesTimespecGet(t *testing.T) {
	p := testPreload(t)
	bin := filepath.Join(t.TempDir(), "timespec")
	compileC(t, timespecProgram, "-o", bin, "-x", "c", "-")
	cmd := preloaded(p, bin)
	cmd.Env = append(cmd.Env, "DOPPEL_CLOCK=2026-01-05T09:00:00.25Z")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	s := strings.TrimSpace(string(out))
	if s == "unsupported" {
		t.Skip("TIME_UTC not defined on this libc")
	}
	if s != "1767603600 250000000" {
		t.Fatalf("timespec_get = %q, want 1767603600 250000000", s)
	}
}

const urandomExtendedProgram = `#define _GNU_SOURCE
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <sys/uio.h>
#include <unistd.h>
static void hex(const unsigned char *b, int n) {
  for (int i = 0; i < n; i++) printf("%02x", b[i]);
  printf(" ");
}
int main(int argc, char **argv) {
  unsigned char b[16];
  if (read(0, b, 8) != 8) return 1;
  hex(b, 8);
  int gc = getchar();
  if (gc < 0) return 2;
  printf("%02x ", gc);

  int fd = open("/dev/urandom", O_RDONLY);
  if (fd < 0) return 3;
  int dupfd = dup(fd);
  if (dupfd < 0) return 4;
  if (pread(dupfd, b, 8, 0) != 8) return 5;
  hex(b, 8);
  unsigned char v1[4], v2[4];
  struct iovec iov[2] = {{v1, sizeof v1}, {v2, sizeof v2}};
  if (readv(dupfd, iov, 2) != 8) return 6;
  hex(v1, 4);
  hex(v2, 4);

  int normfd = open(argv[1], O_RDONLY);
  if (normfd < 0 || dup2(normfd, dupfd) != dupfd) return 7;
  close(normfd);
  char text[6] = {0};
  if (read(dupfd, text, 5) != 5) return 8;
  close(dupfd);
  close(fd);

  FILE *fp = fopen(argv[1], "rb");
  if (!fp) return 9;
  fp = freopen("/dev/urandom", "rb", fp);
  if (!fp) return 10;
  int c1 = getc(fp);
  if (c1 < 0) return 11;
  char line[5] = {0};
  if (!fgets(line, sizeof line, fp)) return 12;
  printf("%02x:%02x ", c1, (unsigned char)line[0]);
#ifndef __APPLE__
  unsigned char ub[4];
  if (fread_unlocked(ub, 1, sizeof ub, fp) != sizeof ub) return 13;
  int uc = fgetc_unlocked(fp);
  if (uc < 0) return 14;
  hex(ub, 4);
  printf("%02x ", uc);
#endif
  fp = freopen(argv[1], "rb", fp);
  if (!fp) return 15;
  char text2[6] = {0};
  if (fread(text2, 1, 5, fp) != 5) return 16;
  fclose(fp);

  if (chdir("/dev") != 0) return 17;
  int relfd = open("urandom", O_RDONLY);
  if (relfd < 0 || read(relfd, b, 8) != 8) return 18;
  close(relfd);
  hex(b, 8);

  printf("%s %s\n", text, text2);
  return 0;
}
`

func TestPreloadSeedsURandomInheritedDupAndStdio(t *testing.T) {
	p := testPreload(t)
	if runtime.GOOS == "linux" {
		requireCI(t, KernelAvailable())
	}
	dir := t.TempDir()
	bin, file := filepath.Join(dir, "urandom-ext"), filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	compileC(t, urandomExtendedProgram, "-O2", "-U_FORTIFY_SOURCE", "-D_FORTIFY_SOURCE=2", "-o", bin, "-x", "c", "-")
	wantFields := 9
	if runtime.GOOS != "darwin" {
		wantFields = 11
	}
	run := func(seed string) []string {
		t.Helper()
		stdin, err := os.Open("/dev/urandom")
		if err != nil {
			t.Fatal(err)
		}
		defer stdin.Close()
		cmd := preloaded(p, bin, file)
		cmd.Stdin = stdin
		var out strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &out
		if seed == "" {
			err = cmd.Run()
		} else {
			cmd.Env = append(cmd.Env, "DOPPEL_SEED="+seed)
			if runtime.GOOS != "linux" {
				err = cmd.Run()
			} else if stop, startErr := (Kernel{Seed: seed}).Start(cmd); startErr != nil {
				t.Fatal(startErr)
			} else {
				err = cmd.Wait()
				stop()
			}
		}
		f := strings.Fields(out.String())
		if err != nil || len(f) != wantFields || f[len(f)-2] != "hello" || f[len(f)-1] != "hello" {
			t.Fatalf("want %d fields ending in hello hello: %v: %s", wantFields, err, out.String())
		}
		return f
	}
	a, b := run("s/app"), run("s/app")
	if !slices.Equal(a, b) {
		t.Fatalf("the same seed should give the same bytes:\n%v\n%v", a, b)
	}
	if a[0] == a[2] || a[3] == a[4] {
		t.Errorf("each read should draw further along the stream: %v", a)
	}
	if c := run("s/other"); c[0] == a[0] || c[2] == a[2] || c[len(c)-3] == a[len(a)-3] {
		t.Errorf("another seed should give other bytes: %v %v", a, c)
	}
	if d, e := run(""), run(""); d[0] == e[0] || d[2] == e[2] {
		t.Errorf("without a seed the bytes should be real: %v %v", d, e)
	}
}
