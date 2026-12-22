package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
)

var Version = "dev"

const (
	ExitOK       = 0
	ExitNegative = 1
	ExitError    = 2
)

const usage = `doppel: snapshot an app, fork it per agent, run scenarios, diff behavior.

First check: doppel init --dry-run --json previews the config without writing files.
  doppel help config    SQLite example, state variables, setup, seed and scenario inputs
  doppel help check     repeat a baseline and compare two checkouts

Usage:
  doppel init [dir] [--dry-run] [--force]      inspect repo and draft doppel.json and stubs
  doppel snapshot [name] [--replace] [--record]           build a snapshot (default name: base)
  doppel fork <snapshot> <fork>                clone a snapshot into a new fork
  doppel pool <status|warm|clear> [--snapshot s] [--size N]  manage pre-warmed fork pools
  doppel run <fork> [--scenario s] [--code d] [--format text|markdown] [--max-concurrent-runs N]
                                               run a scenario on a fork, with code from dir d
  doppel diff <a> <b> [--control c] [--expect file]  compare what two forks did
  doppel check --code d [--base b] [--snapshot s] [--scenario s|all]... [--parallel N] [--max-concurrent-runs N]
               [--keep] [--expect file] [--allow-stale] [--control[=auto|always|off]]
                                               fork twice per scenario, run base and d, diff them;
                                               --control runs base again to find noise
  doppel list                                  list snapshots, forks, and pools
  doppel rm <fork>... | rm --snapshot <name>   delete forks or a snapshot
  doppel prune --older-than 7d [--dry-run]     delete forks unused for that long
  doppel scenario --from calls.jsonl --out scenario.json   export app traffic for replay
  doppel dashboard [--listen 127.0.0.1:7845] [--root dir]  local read-only dashboard
  doppel ui [--listen 127.0.0.1:7846]                      interactive local desktop UI
  doppel version

Flags for every command:
  --format markdown  PR-ready report (run, diff and check; mutually exclusive with --json)
  --json           print JSON
  --config path    the config file (default: doppel.json in this or a parent directory)
  --store dir      the store directory (default: .doppel next to the config)

Exit codes: 0 success, 1 scenario failed or forks differ (check: behavior changed), 2 error (check: also when a scenario gave no trustworthy comparison).
`

type globals struct {
	json   bool
	config string
	store  string
}

type cmd struct {
	original []string
	g        globals
	fs       *flag.FlagSet
	stdout   io.Writer
	stderr   io.Writer
}

func Main(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	name, rest := splitCommand(args)
	if name == "" && containsJSON(args) {
		c := &cmd{g: globals{json: true}, stdout: stdout, stderr: stderr}
		return c.fail(&engine.Error{Code: engine.ErrUsage, Message: "no command given; run doppel help"})
	}
	if name == "" || name == "help" || containsAny(args, "-h", "--help", "-help") {
		if name == "help" {
			name, _ = splitCommand(rest)
		}
		switch name {
		case "init", "config", "env", "snapshot":
			fmt.Fprint(stdout, configHelp)
		case "check":
			fmt.Fprint(stdout, checkHelp)
		default:
			fmt.Fprint(stdout, usage)
		}
		return ExitOK
	}
	c := &cmd{original: args, fs: flag.NewFlagSet(name, flag.ContinueOnError), stdout: stdout, stderr: stderr}
	c.fs.SetOutput(io.Discard)
	c.fs.BoolVar(&c.g.json, "json", false, "")
	c.fs.StringVar(&c.g.config, "config", "", "")
	c.fs.StringVar(&c.g.store, "store", "", "")
	if run, ok := commands[name]; ok {
		return run(c, ctx, rest)
	}
	c.g.json = containsJSON(rest)
	return c.fail(&engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("unknown command %q; run doppel help", name)})
}

var commands = map[string]func(*cmd, context.Context, []string) int{
	"internal-http-capture": (*cmd).capture,
	"init":                  (*cmd).initCmd,
	"dashboard":             (*cmd).dashboard,
	"ui":                    (*cmd).ui,
	"scenario":              (*cmd).scenario,
	"snapshot":              (*cmd).snapshot,
	"pool":                  (*cmd).pool,
	"fork":                  (*cmd).fork,
	"run":                   (*cmd).run,
	"diff":                  (*cmd).diff,
	"check":                 (*cmd).check,
	"list":                  (*cmd).list,
	"ls":                    (*cmd).list,
	"prune":                 (*cmd).prune,
	"rm":                    (*cmd).rm,
	"version":               (*cmd).version,
}

func (c *cmd) version(_ context.Context, args []string) int {
	if _, err := c.parse(args, 0, 0); err != nil {
		return c.fail(err)
	}
	return c.print(map[string]string{"version": Version}, func(w io.Writer) { fmt.Fprintln(w, "doppel", Version) })
}

func splitCommand(args []string) (string, []string) {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--config" || a == "-config" || a == "--store" || a == "-store":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return a, append(append([]string{}, args[:i]...), args[i+1:]...)
		}
	}
	return "", args
}

func containsAny(args []string, flags ...string) bool {
	return slices.ContainsFunc(args, func(a string) bool { return slices.Contains(flags, a) })
}

func containsJSON(args []string) bool { return containsAny(args, "--json", "-json") }

func (c *cmd) parse(args []string, min, max int) ([]string, error) {
	c.g.json = containsJSON(args)
	var positional []string
	for {
		if err := c.fs.Parse(args); err != nil {
			return nil, &engine.Error{Code: engine.ErrUsage, Message: err.Error()}
		}
		args = c.fs.Args()
		if len(args) == 0 {
			break
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
	if len(positional) < min || (max >= 0 && len(positional) > max) {
		return nil, &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("wrong number of arguments to %s; run doppel help", c.fs.Name())}
	}
	return positional, nil
}

func (c *cmd) project() (*engine.Project, error) {
	path := c.g.config
	if path == "" {
		found, err := findConfig()
		if err != nil {
			return nil, err
		}
		path = found
	}
	p, err := engine.Open(path, c.g.store)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &engine.Error{Code: engine.ErrConfigNotFound, Message: err.Error()}
		}
		return nil, &engine.Error{Code: engine.ErrConfigInvalid, Message: err.Error()}
	}
	return p, nil
}

func findConfig() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		path := filepath.Join(dir, config.DefaultFile)
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", &engine.Error{Code: engine.ErrConfigNotFound, Message: "no doppel.json in this directory or any parent; pass --config or preview a draft with doppel init --dry-run"}
		}
		dir = parent
	}
}

func (c *cmd) print(v any, text func(io.Writer)) int {
	if c.g.json {
		c.encode(v)
	} else {
		text(c.stdout)
	}
	return ExitOK
}

func (c *cmd) encode(v any) {
	enc := json.NewEncoder(c.stdout)
	enc.SetIndent("", "  ")
	enc.Encode(v)
}

func (c *cmd) fail(err error) int { return c.failWith(err, nil) }

func (c *cmd) failWith(err error, extra map[string]any) int {
	var e *engine.Error
	if !errors.As(err, &e) {
		e = &engine.Error{Code: engine.ErrUnknown, Message: err.Error()}
	}
	if c.g.json {
		out := map[string]any{"error": e}
		maps.Copy(out, extra)
		c.encode(out)
	} else {
		fmt.Fprintln(c.stderr, "doppel:", e.Message)
	}
	return ExitError
}
