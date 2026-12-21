package inputs

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/envvars"
	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/outbound"
)

const Version = 1

var Lockfiles = []string{
	"package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml", "bun.lock", "bun.lockb", "deno.lock",
	"Gemfile.lock",
	"poetry.lock", "Pipfile.lock", "uv.lock", "pdm.lock", "requirements.txt",
	"composer.lock",
	"go.sum",
	"Cargo.lock",
	"mix.lock",
	"pubspec.lock",
	"packages.lock.json",
	"gradle.lockfile",
	"Package.resolved",
	"flake.lock",
}

type Fingerprint struct {
	Version int               `json:"version"`
	Config  map[string]string `json:"config"`
	Files   map[string]string `json:"files"`
}

func Generated(c *config.Config, k string) bool {
	if k == envvars.WindowsShim {
		return runtime.GOOS == "windows"
	}
	if envvars.IsGenerated(nil, k) {
		return true
	}
	if k == envvars.AppPublicURL || k == envvars.OutboundAppHost {
		return c.App.Host != ""
	}
	if len(c.Fakes) > 0 && slices.Contains(outbound.TrustVars, k) {
		return true
	}
	return fakes.Generated(c.Fakes, k)
}

func sections(c *config.Config) map[string]any {
	lookup := func(k string) string {
		if Generated(c, k) {
			return "${" + k + "}"
		}
		return os.Getenv(k)
	}
	resolve := func(layer map[string]string, before func(string) string) map[string]string {
		out := map[string]string{}
		for k, v := range layer {
			out[k] = os.Expand(v, before)
		}
		return out
	}
	env := resolve(c.Env, lookup)
	with := func(layer map[string]string, fallback func(string) string) func(string) string {
		return func(k string) string {
			if v, ok := layer[k]; ok {
				return v
			}
			return fallback(k)
		}
	}
	top := with(env, lookup)
	appEnv := resolve(c.App.Env, top)
	expandCommands := func(cmds []config.Command, get func(string) string) []config.Command {
		var out []config.Command
		for _, cmd := range cmds {
			argv := make(config.Command, len(cmd))
			for i, arg := range cmd {
				argv[i] = os.Expand(arg, get)
			}
			out = append(out, argv)
		}
		return out
	}
	runtimeEnv := map[string]string{}
	if c.Runtime != nil {
		for _, k := range c.Runtime.Env {
			runtimeEnv[k] = os.Getenv(k)
		}
	}
	out := map[string]any{
		"state": c.State, "env": env, "runtime": c.Runtime, "runtime.env": runtimeEnv,
		"snapshot.setup":  expandCommands(c.Snapshot.Setup, top),
		"snapshot.seed":   expandCommands(c.Snapshot.Seed, top),
		"snapshot.inputs": c.Snapshot.Inputs,
		"app.command":     expandCommands([]config.Command{c.App.Command}, with(appEnv, top))[0],
		"app.env":         appEnv, "app.ready": c.App.Ready,
		"fakes": c.Fakes, "clock": c.Clock, "seed": c.Seed,
	}

	if len(c.Files.Dirs) > 0 {
		out["files.dirs"] = c.Files.Dirs
	}
	if c.App.Host != "" {
		out["app.host"] = c.App.Host
	}
	if c.Streams != "" {
		out["streams"] = c.Streams
	}
	if c.ClockStep.Duration != 0 {
		out["clock_step"] = c.ClockStep.Duration.String()
	}
	return out
}

type Budget struct {
	Entries     int
	PerDir      int
	TotalBytes  int64
	MaxFileSize int64
	Dirs        []string
	Files       []string
	Probes      []string
}

func (b *Budget) takeEntry() error {
	if b == nil {
		return nil
	}
	if b.Entries <= 0 {
		return ErrBudgetExceeded
	}
	b.Entries--
	return nil
}

var ErrBudgetExceeded = errors.New("input read budget exceeded")

func Compute(c *config.Config, skip ...string) (f *Fingerprint, warnings []string, err error) {
	return ComputeBounded(c, nil, skip...)
}

func ComputeBounded(c *config.Config, b *Budget, skip ...string) (f *Fingerprint, warnings []string, err error) {
	return (*DigestCache)(nil).compute(c, b, skip...)
}

func (cache *DigestCache) Compute(c *config.Config, skip ...string) (*Fingerprint, []string, error) {
	return cache.compute(c, nil, skip...)
}

func (cache *DigestCache) compute(c *config.Config, b *Budget, skip ...string) (f *Fingerprint, warnings []string, err error) {
	f = &Fingerprint{Version: Version, Config: map[string]string{}, Files: map[string]string{}}
	resolved := sections(c)
	for name, v := range resolved {
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, nil, fmt.Errorf("fingerprint %s: %w", name, err)
		}

		if s := string(raw); s == "[]" || s == "{}" {
			raw = []byte("null")
		}
		sum := sha256.Sum256(raw)
		f.Config[name] = hex.EncodeToString(sum[:])
	}
	files := map[string]bool{}
	var seenDirs, seenProbes map[string]bool
	if b != nil {
		seenDirs = map[string]bool{c.Dir: true}
		seenProbes = map[string]bool{}
	}
	commands := append(append([]config.Command{}, resolved["snapshot.setup"].([]config.Command)...), resolved["snapshot.seed"].([]config.Command)...)
	commands = append(commands, resolved["app.command"].(config.Command))
	for _, cmd := range commands {
		for _, arg := range cmd {
			cand, ok := argumentCandidate(c.Dir, arg)
			if !ok {
				continue
			}
			if err := b.takeEntry(); err != nil {
				return nil, warnings, err
			}
			if seenDirs != nil {
				parent := filepath.Dir(cand)
				if _, serr := os.Stat(parent); serr == nil || errors.Is(serr, os.ErrNotExist) {
					seenDirs[parent] = true
				}
			}
			if info, lerr := os.Lstat(cand); lerr == nil {
				if info.Mode()&os.ModeSymlink != 0 {
					if seenProbes != nil {
						seenProbes[cand] = true
					}
					if isFile(cand) {
						files[cand] = true
					}
				} else if info.Mode().IsRegular() {
					files[cand] = true
				}
			}
		}
	}
	for _, name := range Lockfiles {
		if err := b.takeEntry(); err != nil {
			return nil, warnings, err
		}
		p := filepath.Join(c.Dir, name)
		if info, lerr := os.Lstat(p); lerr == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				if seenProbes != nil {
					seenProbes[p] = true
				}
				if isFile(p) {
					files[p] = true
				}
			} else if info.Mode().IsRegular() {
				files[p] = true
			}
		}
	}
	g := &globber{skip: map[string]bool{}, files: files, budget: b, seenDirs: seenDirs, seenProbes: seenProbes}
	for _, dir := range skip {
		if abs, err := filepath.Abs(dir); err == nil {
			g.skip[abs] = true
		}
	}
	for _, pattern := range c.Snapshot.Inputs {
		if g.err != nil {
			break
		}
		before := g.matched
		g.walk(c.Dir, strings.Split(path.Clean(pattern), "/"))
		if g.err == nil && g.matched == before {
			warnings = append(warnings, fmt.Sprintf("snapshot.inputs %q matches no files", pattern))
		}
	}
	if g.err != nil {
		return nil, warnings, g.err
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	if b == nil && len(paths) >= parallelHashThreshold {
		warnings, err = cache.hashPathsParallel(c.Dir, paths, f.Files, warnings)
		if err != nil {
			return nil, warnings, err
		}
	} else {
		for _, p := range paths {
			rel, err := filepath.Rel(c.Dir, p)
			if err != nil {
				return nil, nil, err
			}
			sum, err := cache.hashFileBounded(p, b)
			if errors.Is(err, fs.ErrPermission) {
				info, serr := os.Stat(p)
				if serr != nil {
					return nil, warnings, fmt.Errorf("fingerprint input %s: %w", filepath.ToSlash(rel), serr)
				}
				meta := sha256.Sum256(fmt.Appendf(nil, "unreadable %d %s %d", info.Size(), info.Mode(), info.ModTime().UnixNano()))
				sum, err = hex.EncodeToString(meta[:]), nil
				warnings = append(warnings, fmt.Sprintf("input %s can't be read, so changes to it are detected by its size, mode and modification time", filepath.ToSlash(rel)))
			}
			if err != nil {
				return nil, warnings, fmt.Errorf("fingerprint input %s: %w", filepath.ToSlash(rel), err)
			}
			f.Files[filepath.ToSlash(rel)] = sum
		}
	}
	if b != nil {
		b.Files = append([]string(nil), paths...)
		b.Dirs = make([]string, 0, len(seenDirs))
		for d := range seenDirs {
			b.Dirs = append(b.Dirs, d)
		}
		sort.Strings(b.Dirs)
		b.Probes = make([]string, 0, len(seenProbes))
		for p := range seenProbes {
			b.Probes = append(b.Probes, p)
		}
		sort.Strings(b.Probes)
	}
	return f, warnings, nil
}

func argumentCandidate(dir, arg string) (string, bool) {
	if strings.HasPrefix(arg, "-") {
		_, value, ok := strings.Cut(arg, "=")
		if !ok {
			return "", false
		}
		arg = value
	}
	if arg == "" || strings.Contains(arg, "$") || filepath.IsAbs(arg) || filepath.VolumeName(arg) != "" {
		return "", false
	}
	return filepath.Join(dir, arg), true
}

func isFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

func (cache *DigestCache) hashFileBounded(p string, b *Budget) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if cache != nil && b == nil {
		if sum := cache.sum(f); sum != "" {
			return sum, nil
		}
	}
	var r io.Reader = f
	var limit int64 = -1
	if b != nil {
		info, serr := f.Stat()
		if serr != nil {
			return "", serr
		}
		limit = b.TotalBytes
		if b.MaxFileSize > 0 && b.MaxFileSize < limit {
			limit = b.MaxFileSize
		}
		if limit < 0 || info.Size() > limit {
			return "", ErrBudgetExceeded
		}
		r = io.LimitReader(f, limit+1)
	}
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return "", err
	}
	if b != nil {
		if n > limit {
			b.TotalBytes = max(0, b.TotalBytes-limit)
			return "", ErrBudgetExceeded
		}
		b.TotalBytes -= n
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type globber struct {
	skip       map[string]bool
	files      map[string]bool
	budget     *Budget
	seenDirs   map[string]bool
	seenProbes map[string]bool
	matched    int
	err        error
}

func (g *globber) add(p string) {
	g.files[p] = true
	g.matched++
}

func (g *globber) walk(dir string, segments []string) {
	if g.err != nil {
		return
	}
	if len(segments) == 0 || (len(segments) == 1 && segments[0] == "**") {
		g.tree(dir)
		return
	}
	segment, rest := segments[0], segments[1:]
	if segment == "**" {
		g.walk(dir, rest)
		for _, e := range g.entries(dir) {
			if e.IsDir() {
				g.walk(filepath.Join(dir, e.Name()), segments)
			}
		}
		return
	}
	if !strings.ContainsAny(segment, `*?[\`) {
		if g.seenDirs != nil {
			g.seenDirs[dir] = true
		}
		g.visit(filepath.Join(dir, segment), rest)
		return
	}
	for _, e := range g.entries(dir) {
		if ok, _ := path.Match(segment, e.Name()); ok {
			g.visit(filepath.Join(dir, e.Name()), rest)
		}
	}
}

func (g *globber) visit(p string, rest []string) {
	if g.err != nil || g.skip[p] {
		return
	}
	if err := g.budget.takeEntry(); err != nil {
		g.err = err
		return
	}
	info, err := os.Lstat(p)
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		if g.seenProbes != nil {
			g.seenProbes[p] = true
		}
		if isFile(p) && len(rest) == 0 {
			g.add(p)
		}
		return
	}
	switch {
	case err != nil:
		if !errors.Is(err, os.ErrNotExist) {
			g.err = err
		}
	case info.Mode().IsRegular():
		if len(rest) == 0 {
			g.add(p)
		}
	case info.IsDir():
		g.walk(p, rest)
	}
}

func (g *globber) tree(dir string) {
	if g.err != nil || g.skip[dir] {
		return
	}
	if err := g.budget.takeEntry(); err != nil {
		g.err = err
		return
	}
	if info, err := os.Lstat(dir); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			g.err = err
		}
		return
	} else if info.Mode()&os.ModeSymlink != 0 {
		if g.seenProbes != nil {
			g.seenProbes[dir] = true
		}
		if isFile(dir) {
			g.add(dir)
		}
		return
	} else if info.Mode().IsRegular() {
		g.add(dir)
		return
	} else if g.seenDirs != nil {
		g.seenDirs[dir] = true
	}
	for _, e := range g.entries(dir) {
		p := filepath.Join(dir, e.Name())
		if e.Type()&os.ModeSymlink != 0 && g.seenProbes != nil {
			g.seenProbes[p] = true
		}
		if e.IsDir() {
			g.tree(p)
		} else if isFile(p) {
			g.add(p)
		}
	}
}

func (g *globber) entries(dir string) []os.DirEntry {
	if g.err != nil {
		return nil
	}
	if g.seenDirs != nil {
		g.seenDirs[dir] = true
	}
	var all []os.DirEntry
	if g.budget != nil {
		if g.budget.Entries <= 0 {
			g.err = ErrBudgetExceeded
			return nil
		}
		f, err := os.Open(dir)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				g.err = err
			}
			return nil
		}
		defer f.Close()
		limit := g.budget.Entries
		if g.budget.PerDir > 0 && g.budget.PerDir < limit {
			limit = g.budget.PerDir
		}
		var rerr error
		all, rerr = f.ReadDir(limit + 1)
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			g.err = rerr
			return nil
		}
		if len(all) > limit {
			g.budget.Entries -= limit
			g.err = ErrBudgetExceeded
			return nil
		}
		g.budget.Entries -= len(all)
	} else {
		var err error
		all, err = os.ReadDir(dir)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				g.err = err
			}
			return nil
		}
	}
	var out []os.DirEntry
	for _, e := range all {
		if !strings.HasPrefix(e.Name(), ".") && !g.skip[filepath.Join(dir, e.Name())] {
			out = append(out, e)
		}
	}
	return out
}

type Change struct {
	Kind string `json:"kind"`

	Name string `json:"name"`

	Change string `json:"change"`
}

func (c Change) String() string {
	if c.Kind == "config" {
		return "config " + c.Name + " " + c.Change
	}
	return c.Name + " " + c.Change
}

func Compare(snapshot, project *Fingerprint) []Change {
	var out []Change
	for _, kind := range []string{"config", "file"} {
		a, b := snapshot.Config, project.Config
		if kind == "file" {
			a, b = snapshot.Files, project.Files
		}
		names := map[string]bool{}
		for n := range a {
			names[n] = true
		}
		for n := range b {
			names[n] = true
		}
		sorted := make([]string, 0, len(names))
		for n := range names {
			sorted = append(sorted, n)
		}
		sort.Strings(sorted)
		for _, n := range sorted {
			was, inSnapshot := a[n]
			is, inProject := b[n]
			switch {
			case !inSnapshot:
				out = append(out, Change{kind, n, "added"})
			case !inProject:
				out = append(out, Change{kind, n, "removed"})
			case was != is:
				out = append(out, Change{kind, n, "changed"})
			}
		}
	}
	return out
}

type Staleness string

const (
	Fresh   Staleness = "fresh"
	Stale   Staleness = "stale"
	Unknown Staleness = "unknown"
)

func Check(snapshot, project *Fingerprint) (Staleness, []Change) {
	if snapshot == nil || project == nil || snapshot.Version != Version {
		return Unknown, nil
	}
	if project.Version != Version || snapshot.Config == nil || snapshot.Files == nil {
		return Unknown, nil
	}
	if changes := Compare(snapshot, project); len(changes) > 0 {
		return Stale, changes
	}
	return Fresh, nil
}

func Worse(a, b Staleness) Staleness {
	rank := map[Staleness]int{Fresh: 1, Unknown: 2, Stale: 3}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

func (s Staleness) MarshalJSON() ([]byte, error) {
	switch s {
	case Fresh:
		return []byte("false"), nil
	case Stale:
		return []byte("true"), nil
	}
	return []byte(`"unknown"`), nil
}

func (s *Staleness) UnmarshalJSON(b []byte) error {
	switch string(b) {
	case "true":
		*s = Stale
	case "false":
		*s = Fresh
	case `"unknown"`:
		*s = Unknown
	case "null":
		*s = ""
	default:
		return fmt.Errorf("stale must be true, false or \"unknown\", not %s", b)
	}
	return nil
}

func Summary(changes []Change) string {
	const shown = 8
	parts := make([]string, 0, min(len(changes), shown)+1)
	for i, c := range changes {
		if i == shown {
			parts = append(parts, fmt.Sprintf("and %d more", len(changes)-shown))
			break
		}
		parts = append(parts, c.String())
	}
	return strings.Join(parts, ", ")
}
