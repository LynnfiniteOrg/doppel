package diff

import (
	"fmt"
	"io/fs"
	"maps"
	"runtime"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/files"
)

type FileDiff struct {
	Path string    `json:"path"`
	A    *FileView `json:"a"`
	B    *FileView `json:"b"`
	Text string    `json:"text,omitempty"`

	Clock string `json:"clock,omitempty"`
}

type FileView struct {
	Change      string            `json:"change"`
	Size        int64             `json:"size"`
	SHA256      string            `json:"sha256"`
	Symlink     string            `json:"symlink,omitempty"`
	ContentType string            `json:"content_type,omitempty"`
	ETag        string            `json:"etag,omitempty"`
	Checksum    string            `json:"checksum,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
}

func viewOf(change string, f files.File) *FileView {
	return &FileView{Change: change, Size: f.Size, SHA256: f.SHA256, Symlink: f.Symlink, ContentType: f.ContentType, ETag: f.ETag, Checksum: f.Checksum, Metadata: f.Metadata}
}

func fileChanges(s *Side) map[string]*FileView {
	var base, fork map[string]files.File
	if s.BaseFiles != nil {
		base = s.BaseFiles.Files
	}
	if s.Files != nil {
		fork = s.Files.Files
	}
	out := map[string]*FileView{}
	for p, after := range fork {
		before, ok := base[p]
		switch {
		case !ok:
			out[p] = viewOf("added", after)
		case !before.Same(after):
			out[p] = viewOf("changed", after)
		}
	}
	for p, before := range base {
		if _, ok := fork[p]; !ok {
			out[p] = viewOf("removed", before)
		}
	}
	return out
}

func sameChange(x, y *FileView) bool {
	if x == nil || y == nil {
		return x == y
	}
	return x.Change == y.Change && sameKind(x, y) && x.Size == y.Size && x.SHA256 == y.SHA256 && sameAttributes(x, y)
}

func attributesExplained(x, y, z *FileView) bool {
	if x.ContentType != y.ContentType && x.ContentType == z.ContentType {
		return false
	}
	if x.ETag != y.ETag && x.ETag == z.ETag {
		return false
	}
	if x.Checksum != y.Checksum && x.Checksum == z.Checksum {
		return false
	}
	keys := maps.Clone(x.Metadata)
	if keys == nil {
		keys = map[string]string{}
	}
	maps.Copy(keys, y.Metadata)
	for k := range keys {
		xv, xok := x.Metadata[k]
		yv, yok := y.Metadata[k]
		zv, zok := z.Metadata[k]
		if xok != yok && xok == zok {
			return false
		}
		if xok && yok && xv != yv && zok && xv == zv {
			return false
		}
	}
	return true
}

func sameAttributes(x, y *FileView) bool {
	return x.ContentType == y.ContentType && x.ETag == y.ETag && x.Checksum == y.Checksum && maps.Equal(x.Metadata, y.Metadata)
}

func sameKind(x, y *FileView) bool { return (x.Symlink != "") == (y.Symlink != "") }

func (r *Report) compareFiles(a, b, control *Side) {
	ca, cb := fileChanges(a), fileChanges(b)
	noisy := map[string]bool{}
	var cc map[string]*FileView
	if control != nil {
		cc = fileChanges(control)
		unpaired, unclear := 0, 0
		var whole []string
		for _, p := range sortedKeys(ca) {
			x, y := ca[p], cc[p]
			switch {
			case y == nil:
				unpaired++
			case x.Change != y.Change || !sameKind(x, y):
				unclear++
			case !sameChange(x, y):
				noisy[p] = true
				r.Noise = append(r.Noise, "files: "+p)
				if x.Change != "removed" && (!comparableText(a, p) || !comparableText(control, p)) {
					whole = append(whole, p)
				}
			}
		}
		if len(whole) > 0 {
			r.Warnings = append(r.Warnings, fmt.Sprintf("files: %d of %s's vary from the control fork and aren't text of at most %d KiB, so their whole content is ignored: %s", len(whole), r.A, files.NoiseLimit>>10, strings.Join(whole, ", ")))
		}
		if len(ca) != len(cc) {
			r.Warnings = append(r.Warnings, fmt.Sprintf("files: the control fork has %d and %s has %d", len(cc), r.A, len(ca)))
		}
		if unpaired > 0 {
			r.Warnings = append(r.Warnings, fmt.Sprintf("files: %d of %s's had no counterpart in the control fork, so nothing is ignored for them", unpaired, r.A))
		}
		if unclear > 0 {
			r.Warnings = append(r.Warnings, fmt.Sprintf("files: for %d of %s's the control fork did something different, so nothing is ignored for them", unclear, r.A))
		}
	}
	paths := map[string]bool{}
	for p := range ca {
		paths[p] = true
	}
	for p := range cb {
		paths[p] = true
	}
	sortedPaths := sortedKeys(paths)
	type fileWork struct {
		p    string
		x, y *FileView
	}
	var work []fileWork
	for _, p := range sortedPaths {
		x, y := ca[p], cb[p]
		if sameChange(x, y) {
			continue
		}
		work = append(work, fileWork{p: p, x: x, y: y})
	}
	evalFile := func(w fileWork) (FileDiff, bool) {
		var cachedA, cachedB string
		var haveCached bool
		if noisy[w.p] && w.y != nil && w.x.Change == w.y.Change && sameKind(w.x, w.y) && attributesExplained(w.x, w.y, cc[w.p]) {
			explained, at, bt, cached := fileNoiseExplainsCached(a, b, control, w.p, w.x)
			if explained {
				return FileDiff{}, false
			}
			cachedA, cachedB, haveCached = at, bt, cached
		}
		var text string
		if haveCached {
			if cachedA != cachedB {
				text = unified("a/"+w.p, "b/"+w.p, cachedA, cachedB)
			}
		} else {
			text = textDiff(a, b, w.p)
		}
		return FileDiff{Path: w.p, A: w.x, B: w.y, Text: text}, true
	}
	if len(work) < 4 {
		for _, w := range work {
			if fd, ok := evalFile(w); ok {
				r.Files = append(r.Files, fd)
			}
		}
		return
	}
	results := make([]FileDiff, len(work))
	keep := make([]bool, len(work))
	workers := min(runtime.GOMAXPROCS(0), len(work))
	ch := make(chan int, len(work))
	for i := range work {
		ch <- i
	}
	close(ch)
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for i := range ch {
				results[i], keep[i] = evalFile(work[i])
			}
		}()
	}
	wg.Wait()
	for i := range work {
		if keep[i] {
			r.Files = append(r.Files, results[i])
		}
	}
}

func fileNoiseExplains(a, b, control *Side, p string, x *FileView) bool {
	explained, _, _, _ := fileNoiseExplainsCached(a, b, control, p, x)
	return explained
}

func fileNoiseExplainsCached(a, b, control *Side, p string, x *FileView) (explained bool, at, bt string, cachedText bool) {
	if x.Change == "removed" {
		return true, "", "", false
	}
	if !comparableText(a, p) || !comparableText(control, p) {
		return true, "", "", false
	}
	var aErr, cErr, bErr error
	var ct string
	at, aErr = contentText(a, p)
	ct, cErr = contentText(control, p)
	bt, bErr = contentText(b, p)
	if aErr != nil || cErr != nil || bErr != nil {
		return false, "", "", false
	}
	t := newFileTemplate(at, ct)
	if t.accepts(bt) {
		return true, "", "", false
	}
	isSymlink := x.Symlink != ""
	return false, at, bt, !isSymlink && files.NoiseLimit <= files.TextLimit
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func fileTokens(s string, structured bool) []string {
	if isASCII(s) {
		return stringTokens(s, structured)
	}
	var out []string
	for _, token := range stringTokens(s, structured) {
		start := 0
		for i, r := range token {
			if r < utf8.RuneSelf {
				continue
			}
			if start < i {
				out = append(out, stringTokens(token[start:i], false)...)
			}
			_, w := utf8.DecodeRuneInString(token[i:])
			out = append(out, token[i:i+w])
			start = i + w
		}
		if start == 0 {
			out = append(out, token)
		} else if start < len(token) {
			out = append(out, stringTokens(token[start:], false)...)
		}
	}
	return out
}

func fileWildChars(s string) bool {
	return fileWildCharsAllowSpace(s, false)
}

func fileWildCharsAllowSpace(s string, allowSpace bool) bool {
	for i := 0; i < len(s); {
		if b := s[i]; b < utf8.RuneSelf {
			if !(isWildByte(b) || (allowSpace && b == ' ')) {
				return false
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if !(unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r)) {
			return false
		}
		i += size
	}
	return true
}

func comparableText(s *Side, p string) bool {
	if s.Files == nil {
		return false
	}
	f, ok := s.Files.Files[p]
	return ok && (f.Symlink != "" || (f.Text && f.Size <= files.NoiseLimit))
}

func contentText(s *Side, p string) (string, error) {
	if s.Files == nil {
		return "", fs.ErrNotExist
	}
	f, ok := s.Files.Files[p]
	if !ok {
		return "", fs.ErrNotExist
	}
	if f.Symlink != "" {
		return f.Symlink, nil
	}
	return s.Files.ReadText(p, files.NoiseLimit)
}

func textDiff(a, b *Side, p string) string {
	at, aName, aok := finalText(a, p, "a/")
	bt, bName, bok := finalText(b, p, "b/")
	if !aok || !bok || at == bt {
		return ""
	}
	return unified(aName, bName, at, bt)
}

func finalText(s *Side, p, prefix string) (string, string, bool) {
	if s.Files == nil {
		return "", "/dev/null", true
	}
	f, ok := s.Files.Files[p]
	switch {
	case !ok:
		return "", "/dev/null", true
	case f.Symlink != "":
		return "", "", false
	}
	text, err := s.Files.ReadText(p, files.TextLimit)
	return text, prefix + p, err == nil
}

func unified(aName, bName, a, b string) string {
	const context = 3
	aLines, bLines := splitLines(a), splitLines(b)
	chunks := alignChunksWithin(aLines, bLines)
	est := len(aName) + len(bName) + 16
	for _, c := range chunks {
		if c.gap {
			for _, l := range aLines[c.a0:c.a1] {
				est += len(l) + 1
			}
			for _, l := range bLines[c.b0:c.b1] {
				est += len(l) + 1
			}
			est += 64
		}
	}
	var out strings.Builder
	out.Grow(est)
	fmt.Fprintf(&out, "--- %s\n+++ %s\n", aName, bName)
	writeLine := func(kind byte, line string) {
		out.WriteByte(kind)
		out.WriteString(line)
		if !strings.HasSuffix(line, "\n") {
			out.WriteString("\n\\ No newline at end of file\n")
		}
	}
	for g := 0; g < len(chunks); {
		if !chunks[g].gap {
			g++
			continue
		}
		end := g
		for end+2 < len(chunks) && chunks[end+1].a1-chunks[end+1].a0 <= 2*context {
			end += 2
		}
		lead := 0
		if g > 0 {
			lead = min(context, chunks[g-1].a1-chunks[g-1].a0)
		}
		trail := 0
		if end+1 < len(chunks) {
			trail = min(context, chunks[end+1].a1-chunks[end+1].a0)
		}
		aStart := chunks[g].a0 - lead
		aStop := chunks[end].a1 + trail
		bStart := chunks[g].b0 - lead
		bStop := chunks[end].b1 + trail
		fmt.Fprintf(&out, "@@ -%s +%s @@\n", hunkRange(aStart, aStop-aStart), hunkRange(bStart, bStop-bStart))
		if lead > 0 {
			for _, l := range aLines[aStart:chunks[g].a0] {
				writeLine(' ', l)
			}
		}
		for k := g; k <= end; k++ {
			c := chunks[k]
			if !c.gap {
				for _, l := range aLines[c.a0:c.a1] {
					writeLine(' ', l)
				}
				continue
			}
			for _, l := range aLines[c.a0:c.a1] {
				writeLine('-', l)
			}
			for _, l := range bLines[c.b0:c.b1] {
				writeLine('+', l)
			}
		}
		if trail > 0 {
			for _, l := range aLines[chunks[end].a1:aStop] {
				writeLine(' ', l)
			}
		}
		g = end + 2
	}
	return out.String()
}

func hunkRange(before, count int) string {
	switch count {
	case 0:
		return fmt.Sprintf("%d,0", before)
	case 1:
		return fmt.Sprint(before + 1)
	}
	return fmt.Sprintf("%d,%d", before+1, count)
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	out := make([]string, 0, strings.Count(s, "\n")+1)
	for s != "" {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			return append(out, s)
		}
		out = append(out, s[:i+1])
		s = s[i+1:]
	}
	return out
}
