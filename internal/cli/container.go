package cli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	isolated "github.com/LynnfiniteOrg/doppel/internal/container"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
)

func (c *cmd) container(ctx context.Context, p *engine.Project, alternates map[string]string) (bool, int) {
	if p.Config.Runtime == nil || (runtime.GOOS == "linux" && os.Getenv("DOPPEL_INTERNAL_CONTAINER") == "1") {
		return false, 0
	}
	if runtime.GOOS == "windows" {
		return true, c.fail(&engine.Error{Code: engine.ErrRuntimeUnavailable, Message: "the isolated runtime currently supports macOS and Linux hosts"})
	}
	abs, dirs, readOnly, err := containerPaths(alternates, c.flagValue("expect"))
	if err != nil {
		return true, c.fail(err)
	}
	args := containerArgs(c.original, filepath.Join(p.Config.Dir, p.ConfigFile), p.Store, abs)
	online := c.fs.Name() == "snapshot" && c.flagValue("record") == "true"
	needsPasswd := p.Config.State.Type == "postgres"
	code, err := isolated.Run(ctx, *p.Config.Runtime, args, p.Config.Dir, p.Store, dirs, readOnly, online, needsPasswd, c.stdout, c.stderr)
	if err != nil {
		return true, c.fail(&engine.Error{Code: engine.ErrRuntimeUnavailable, Message: err.Error()})
	}
	return true, code
}

func (c *cmd) flagValue(name string) string {
	if flag := c.fs.Lookup(name); flag != nil {
		return flag.Value.String()
	}
	return ""
}

func containerPaths(alternates map[string]string, expect string) (abs map[string]string, dirs, readOnly []string, err error) {
	abs = map[string]string{}
	for flag, dir := range alternates {
		if dir == "" {
			continue
		}
		a, err := filepath.Abs(dir)
		if err != nil {
			return nil, nil, nil, err
		}
		abs[flag] = a
		dirs = append(dirs, a)
	}
	if expect != "" {
		a, err := filepath.Abs(expect)
		if err == nil {
			a, err = filepath.EvalSymlinks(a)
		}
		if err != nil {
			return nil, nil, nil, err
		}
		abs["expect"] = a
		readOnly = append(readOnly, a)
	}
	return abs, dirs, readOnly, nil
}

func containerArgs(original []string, config, store string, abs map[string]string) []string {
	var args []string
	for i := 0; i < len(original); i++ {
		arg := original[i]
		key, _, equals := strings.Cut(arg, "=")
		switch key {
		case "--config", "-config", "--store", "-store", "--code", "-code", "--base", "-base", "--expect", "-expect":
			if !equals {
				i++
			}
		default:
			args = append(args, arg)
		}
	}
	args = append(args, "--config", config, "--store", store)
	for _, flag := range []string{"code", "base", "expect"} {
		if a, ok := abs[flag]; ok {
			args = append(args, "--"+flag, a)
		}
	}
	return args
}
