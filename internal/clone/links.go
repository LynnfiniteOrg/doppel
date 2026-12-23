package clone

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
)

const maxLinkHops = 255

type LinkError struct {
	Link   string
	Target string
	Final  string
	Inside bool
}

func (e *LinkError) Error() string {
	if e.Inside {
		return fmt.Sprintf("%s is a junction to %s, and a junction can't be moved with the folder it is in", e.Link, e.Target)
	}
	return e.Describe() + ", outside the folder being copied"
}

func (e *LinkError) Describe() string {
	if filepath.Clean(e.Target) == e.Final {
		return fmt.Sprintf("%s links to %s", e.Link, e.Final)
	}
	return fmt.Sprintf("%s links to %s, which leads to %s", e.Link, e.Target, e.Final)
}

func IsLink(t fs.FileMode) bool {
	return t&fs.ModeSymlink != 0 || runtime.GOOS == "windows" && t&fs.ModeIrregular != 0
}

type Links struct {
	root string
	real func() (string, os.FileInfo, error)
}

func NewLinks(root string) *Links {
	l := &Links{root: root}
	var once sync.Once
	var path string
	var info os.FileInfo
	var err error
	l.real = func() (string, os.FileInfo, error) {
		once.Do(func() {
			if path, err = filepath.EvalSymlinks(root); err == nil {
				if path, err = filepath.Abs(path); err == nil {
					info, err = os.Stat(path)
				}
			}
		})
		return path, info, err
	}
	return l
}

func (l *Links) Text(rel string) (string, error) {
	path := filepath.Join(l.root, rel)
	target, err := os.Readlink(path)
	if err != nil {
		if info, serr := os.Lstat(path); serr == nil && info.Mode()&fs.ModeSymlink == 0 {
			return "", nil
		}
		return "", err
	}
	final, inside, stayed, err := l.resolve(rel, target)
	if err != nil {
		return "", err
	}
	if stayed {
		return target, nil
	}
	fail := &LinkError{Link: filepath.ToSlash(rel), Target: target, Final: final, Inside: inside}
	if !inside {
		return "", fail
	}
	if info, err := os.Lstat(path); err != nil {
		return "", err
	} else if info.Mode()&fs.ModeSymlink == 0 {
		return "", fail
	}
	return filepath.Rel(filepath.Dir(rel), final)
}

func (l *Links) Resolve(rel string) (string, error) {
	final, inside, stayed, err := l.resolve(".", rel)
	if err != nil {
		return "", err
	}
	if !stayed && !inside {
		return "", &LinkError{Link: filepath.ToSlash(rel), Target: final, Final: final}
	}
	if stayed {
		real, _, err := l.real()
		if err != nil {
			return "", err
		}
		return filepath.Rel(real, final)
	}
	return final, nil
}

func (l *Links) resolve(rel, target string) (final string, inside, stayed bool, err error) {
	root, rootInfo, err := l.real()
	if err != nil {
		return "", false, false, err
	}
	cur, stayed := filepath.Join(root, filepath.Dir(rel)), true
	var pending []string
	follow := func(target string) {
		start, rest := linkStart(cur, target)
		if start != "" {
			cur, stayed = start, false
		}
		pending = append(splitPath(rest), pending...)
	}
	follow(target)
	for hops := 0; len(pending) > 0; {
		part := pending[0]
		pending = pending[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if cur == root {
				stayed = false
			}
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, part)
		if info, serr := os.Lstat(next); serr == nil && IsLink(info.Mode()) && hops < maxLinkHops {
			if link, rerr := os.Readlink(next); rerr == nil {
				hops++
				follow(link)
				continue
			}
		}
		cur = next
	}
	if stayed {
		return cur, true, true, nil
	}
	if back, ok := within(root, rootInfo, cur); ok {
		return back, true, false, nil
	}
	return cur, false, false, nil
}

func within(root string, rootInfo os.FileInfo, path string) (string, bool) {
	if rel, err := filepath.Rel(root, path); err == nil && filepath.IsLocal(rel) {
		return rel, true
	}
	rest := "."
	for dir := path; ; {
		if info, err := os.Stat(dir); err == nil && os.SameFile(info, rootInfo) {
			return rest, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
}

func linkStart(cur, target string) (start, rest string) {
	if runtime.GOOS != "windows" {
		if strings.HasPrefix(target, "/") {
			return "/", target
		}
		return "", target
	}
	target = filepath.Clean(target)
	if after, ok := strings.CutPrefix(target, `\\?\`); ok && len(after) > 1 && after[1] == ':' {
		target = after
	}
	vol := filepath.VolumeName(target)
	rest = target[len(vol):]
	if vol == "" && !strings.HasPrefix(rest, `\`) {
		return "", rest
	}
	if vol == "" {
		vol = filepath.VolumeName(cur)
	}
	return vol + `\`, rest
}

func splitPath(path string) []string {
	return strings.FieldsFunc(path, func(r rune) bool { return r < 0x80 && os.IsPathSeparator(uint8(r)) })
}

type Contents struct {
	Links, Files, Unlisted []string
}

func (c *Contents) CantList(root, rel string, err error) {
	if !errors.Is(err, fs.ErrNotExist) && reachable(filepath.Join(root, rel)) {
		c.Unlisted = append(c.Unlisted, rel)
	}
}

func Look(root string) Contents {
	var c Contents
	var visit func(rel string)
	visit = func(rel string) {
		dir, err := os.Open(filepath.Join(root, rel))
		var entries []fs.DirEntry
		if err == nil {
			entries, err = dir.ReadDir(-1)
			dir.Close()
		}
		if err != nil {
			c.CantList(root, rel, err)
		}
		for _, d := range entries {
			child := filepath.Join(rel, d.Name())
			switch {
			case IsLink(d.Type()):
				c.Links = append(c.Links, child)
			case d.IsDir():
				visit(child)
			case d.Type().IsRegular():
				c.Files = append(c.Files, child)
			}
		}
	}
	visit(".")
	slices.Sort(c.Links)
	return c
}

func SettleLinks(root string, links []string) error {
	l := NewLinks(root)
	type change struct{ path, text string }
	var changes []change
	for _, rel := range links {
		text, err := l.Text(rel)
		if errors.Is(err, fs.ErrNotExist) || err == nil && text == "" {
			continue
		}
		if err != nil {
			return err
		}
		path := filepath.Join(root, rel)
		if now, err := os.Readlink(path); err == nil && now != text {
			changes = append(changes, change{path, text})
		}
	}
	for _, c := range changes {
		if err := replaceLink(c.path, c.text); err != nil {
			return err
		}
	}
	return nil
}

func replaceLink(path, text string) error {
	if err := os.Remove(path); err != nil {
		return err
	}
	return os.Symlink(text, path)
}

func (o Options) linkText(rel string) (string, error) {
	text, err := o.links.Text(rel)
	var out *LinkError
	if o.AllowOutsideLinks && errors.As(err, &out) {
		if out.Inside {
			return "", nil
		}
		if info, err := os.Lstat(filepath.Join(o.links.root, rel)); err != nil || info.Mode()&fs.ModeSymlink == 0 {
			return "", err
		}
		return out.Target, nil
	}
	return text, err
}

func (o Options) copyLink(rel, dst string) error {
	text, err := o.linkText(rel)
	if err != nil || text == "" {
		return err
	}
	return os.Symlink(text, dst)
}
