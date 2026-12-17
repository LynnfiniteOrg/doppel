package shim

import (
	"encoding/binary"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const randomProgram = `#include <stdio.h>
#include <stdlib.h>
#include <sys/random.h>
#include <sys/wait.h>
#include <unistd.h>
static void hex(const unsigned char *b, int n) { for (int i = 0; i < n; i++) printf("%02x", b[i]); printf(" "); }
int main(void) {
  unsigned char b[16], e[16];
  arc4random_buf(b, sizeof b);
  if (getentropy(e, sizeof e) != 0) return 1;
  hex(b, sizeof b);
  hex(e, sizeof e);
  printf("%u %u ", arc4random(), arc4random_uniform(1000));
  fflush(stdout);
  pid_t pid = fork();
  if (pid == 0) {
    printf("%u ", arc4random());
    return 0;
  }
  waitpid(pid, NULL, 0);
  printf("%u\n", arc4random());
  return 0;
}
`

func runWith(t *testing.T, p Preload, bin string, env ...string) []string {
	t.Helper()
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), append(env, p.Variable+"="+p.Env(os.Getenv(p.Variable)))...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return strings.Fields(string(out))
}

func TestPreloadSeedsRandomness(t *testing.T) {
	p := testPreload(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "random")
	cc, err := compiler()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(cc[0], append(cc[1:], "-o", bin, "-x", "c", "-")...)
	cmd.Stdin = strings.NewReader(randomProgram)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	a := runWith(t, p, bin, "DOPPEL_SEED=s/app")
	b := runWith(t, p, bin, "DOPPEL_SEED=s/app")
	if len(a) != 6 || strings.Join(a, " ") != strings.Join(b, " ") {
		t.Fatalf("the same seed should give the same six values:\n%v\n%v", a, b)
	}
	if a[0] == a[1] || a[4] == a[5] {
		t.Errorf("sources and forked processes should each draw their own values: %v", a)
	}
	f := runWith(t, p, bin, "DOPPEL_SEED=s/app/fork.1")
	first, err := hex.DecodeString(f[0][:8])
	if err != nil {
		t.Fatal(err)
	}
	if want := strconv.FormatUint(uint64(binary.LittleEndian.Uint32(first)), 10); a[4] != want {
		t.Errorf("the forked child drew %s, want %s from the stream of s/app/fork.1", a[4], want)
	}
	if n, _ := strconv.Atoi(a[3]); n >= 1000 {
		t.Errorf("arc4random_uniform(1000) gave %d", n)
	}
	c := runWith(t, p, bin, "DOPPEL_SEED=s/other")
	for i := range a {
		if a[i] == c[i] {
			t.Errorf("another seed should give other values: %v %v", a, c)
		}
	}

	if d, e := runWith(t, p, bin), runWith(t, p, bin); d[0] == e[0] || d[1] == e[1] {
		t.Errorf("without a seed randomness should be real: %v %v", d, e)
	}
}

func TestPreloadFixesGoPrograms(t *testing.T) {
	p := testPreload(t)
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not installed")
	}
	dir := t.TempDir()
	src := `package main

import (
	"crypto/rand"
	"fmt"
	"time"
)

func main() { fmt.Println(rand.Text(), time.Now().UnixNano()) }
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module program\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "program")
	build := exec.Command(goBin, "build", "-o", bin, ".")
	build.Dir = dir
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=-mod=mod")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	env := []string{"DOPPEL_SEED=s/app", "DOPPEL_CLOCK=2026-01-05T09:00:00Z"}
	a, b := runWith(t, p, bin, env...), runWith(t, p, bin, env...)
	if len(a) != 2 || a[0] != b[0] {
		t.Fatalf("the same seed should give the same random text: %v %v", a, b)
	}
	if want := strconv.FormatInt(time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC).UnixNano(), 10); a[1] != want {
		t.Errorf("clock: got %s, want %s", a[1], want)
	}
}
