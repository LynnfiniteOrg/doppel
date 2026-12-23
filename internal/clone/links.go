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

// LinkError reports a link that would make a copy share data with something else.
type LinkError struct {
	Link   string // slash-separated, relative to the folder being copied
	Target string // as stored in the link
	Final  string // where it ends up after following every link on the way
	Inside bool   // it ends up inside the folder, but can't be moved along with it
}

func (e *LinkError) Error() string {
	if e.Inside {
		return fmt.Sprintf("%s is a junction to %s, and a junction can't be moved with the folder it is in", e.Link, e.Target)
	}
	return e.Describe() + ", outside the folder being copied"
}

// Describe names the link and where it leads.
func (e *LinkError) Describe() string {
	if filepath.Clean(e.Target) == e.Final {
		return fmt.Sprintf("%s links to %s", e.Link, e.Final)
	}
	return fmt.Sprintf("%s links to %s, which leads to %s", e.Link, e.Target, e.Final)
}

// IsLink reports a symbolic link or, on Windows, a junction.
func IsLink(t fs.FileMode) bool {
	return t&fs.ModeSymlink != 0 || runtime.GOOS == "windows" && t&fs.ModeIrregular != 0
}

// Links resolves the links inside one folder.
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

// Text returns what the link at rel has to say in a copy of the folder, so
// that it leads to the same place inside that copy. It is empty for something
// that turns out not to be a link. A link that leads out is a *LinkError.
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

// Resolve returns where the path rel ends up, relative to the folder, or a
// *LinkError when that is outside it.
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

// resolve follows target, as stored in the link at rel. stayed means no step
// left the folder. Otherwise inside says whether it came back, and then final
// is relative to the folder.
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

// within also recognises the folder under another spelling: a different case, a
// short Windows name, or a second mount.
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

// linkStart splits a target into the folder it starts from, empty when that is
// the folder of the link, and the rest.
func linkStart(cur, target string) (start, rest string) {
	if runtime.GOOS != "windows" {
		if strings.HasPrefix(target, "/") {
			return "/", target
		}
		return "", target
	}
	target = filepath.Clean(target) // Windows drops ".." before it follows links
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

// FindLinks lists the links in a folder without following any. What disappears
// while it looks is left out, so a running database is fine.
func FindLinks(root string) ([]string, error) {
	links, _, err := look(root, false)
	return links, err
}

// FindLinksAndFiles also lists the regular files.
func FindLinksAndFiles(root string) (links, files []string, err error) { return look(root, true) }

func look(root string, wantFiles bool) (links, files []string, err error) {
	var visit func(rel string) error
	visit = func(rel string) error {
		dir, err := os.Open(filepath.Join(root, rel))
		if err != nil {
			return ignoreMissing(err)
		}
		entries, err := dir.ReadDir(-1)
		dir.Close()
		if err := ignoreMissing(err); err != nil {
			return err
		}
		for _, d := range entries {
			child := filepath.Join(rel, d.Name())
			if IsLink(d.Type()) {
				links = append(links, child)
			} else if d.IsDir() {
				if err := visit(child); err != nil {
					return err
				}
			} else if wantFiles && d.Type().IsRegular() {
				files = append(files, child)
			}
		}
		return nil
	}
	err = visit(".")
	slices.Sort(links)
	return links, files, err
}

func ignoreMissing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// SettleLinks makes a folder ready to be moved and copied: a link that names a
// place inside the folder by its full path becomes a relative one. It fails on
// a link that leads out, before changing anything.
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
