package shim

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

//go:embed preload/native.c
var nativeSource []byte

type Preload struct {
	Variable string

	Path string
}

func (p Preload) Env(current string) string {
	if current == "" {
		return p.Path
	}
	return p.Path + ":" + current
}

var (
	builtMu sync.Mutex
	built   = map[string]result{}
)

type result struct {
	p   Preload
	err error
}

func BuildPreload(dir string) (Preload, error) {
	builtMu.Lock()
	defer builtMu.Unlock()
	if r, ok := built[dir]; ok {
		return r.p, r.err
	}
	p, err := buildPreload(dir)
	built[dir] = result{p, err}
	return p, err
}

func buildPreload(dir string) (Preload, error) {
	var p Preload
	var ext string
	switch runtime.GOOS {
	case "linux":
		p.Variable, ext = "LD_PRELOAD", ".so"
	case "darwin":
		p.Variable, ext = "DYLD_INSERT_LIBRARIES", ".dylib"
	default:
		return p, fmt.Errorf("no preload mechanism on %s", runtime.GOOS)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return p, err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return p, err
	}
	sum := sha256.Sum256(append(append([]byte{}, nativeSource...), runtime.GOOS+"/"+runtime.GOARCH...))
	p.Path = filepath.Join(abs, "native-"+hex.EncodeToString(sum[:6])+ext)
	if strings.ContainsAny(p.Path, ": \t\n") {
		return p, fmt.Errorf("the store path %q has a space or colon, which %s can't hold", abs, p.Variable)
	}
	if _, err := os.Stat(p.Path); err == nil {
		return p, nil
	}
	cc, err := compiler()
	if err != nil {
		return p, err
	}

	return p, replaceFile(p.Path, ".native-*"+ext, func(tmp string) error {
		attempts := [][]string{{"-shared", "-fPIC", "-O2", "-o", tmp, "-x", "c", "-", "-ldl"}}
		if runtime.GOOS == "darwin" {
			attempts = [][]string{
				{"-dynamiclib", "-O2", "-arch", "arm64e", "-arch", "arm64", "-arch", "x86_64", "-o", tmp, "-x", "c", "-"},
				{"-dynamiclib", "-O2", "-arch", "arm64", "-arch", "x86_64", "-o", tmp, "-x", "c", "-"},
				{"-dynamiclib", "-O2", "-o", tmp, "-x", "c", "-"},
			}
		}
		var err error
		for _, args := range attempts {
			if err = run(append(cc, args...), nativeSource); err == nil {
				return nil
			}
		}
		return fmt.Errorf("build the native shim: %w", err)
	})
}

func compiler() ([]string, error) {
	if cc := strings.Fields(os.Getenv("CC")); len(cc) > 0 {
		return cc, nil
	}
	path, err := exec.LookPath("cc")
	if err != nil {
		return nil, errors.New("no C compiler: install one (cc) or set CC")
	}

	if runtime.GOOS == "darwin" && path == "/usr/bin/cc" {
		if err := exec.Command("xcode-select", "-p").Run(); err != nil {
			return nil, errors.New("no C compiler: install the Xcode command line tools (xcode-select --install) or set CC")
		}
	}
	return []string{path}, nil
}

func run(argv []string, stdin []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var out bytes.Buffer
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w: %s", strings.Join(argv, " "), err, bytes.TrimSpace(out.Bytes()))
	}
	return nil
}
