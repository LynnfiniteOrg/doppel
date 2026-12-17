package diff

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/files"
)

type FileDiff struct {
	Path string    `json:"path"`
	A    *FileView `json:"a"`
	B    *FileView `json:"b"`
	Text string    `json:"text,omitempty"`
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
	for _, p := range sortedKeys(paths) {
		x, y := ca[p], cb[p]
		if sameChange(x, y) {
			continue
		}
		if noisy[p] && y != nil && x.Change == y.Change && sameKind(x, y) && attributesExplained(x, y, cc[p]) && fileNoiseExplains(a, b, control, p, x) {
			continue
		}
		r.Files = append(r.Files, FileDiff{Path: p, A: x, B: y, Text: textDiff(a, b, p)})
	}
}

func fileNoiseExplains(a, b, control *Side, p string, x *FileView) bool {
	if x.Change == "removed" {
		return true
	}
	if !comparableText(a, p) || !comparableText(control, p) {
		return true
	}
	at, aErr := contentText(a, p)
	ct, cErr := contentText(control, p)
	bt, bErr := contentText(b, p)
	if aErr != nil || cErr != nil || bErr != nil {
		return false
	}
	structured := json.Valid([]byte(at)) && json.Valid([]byte(ct))
	t := templateFromTokens(fileTokens(at, structured), fileTokens(ct, structured), structured)
	return t.accepts(bt)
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
	for _, r := range s {
		if !(unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || isWildChars(string(r))) {
			return false
		}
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
	type op struct {
		kind byte
		line string
	}
	var ops []op
	for _, p := range alignTokensWithin(splitLines(a), splitLines(b)) {
		if !p.gap {
			ops = append(ops, op{' ', p.lit})
			continue
		}
		for _, l := range p.x {
			ops = append(ops, op{'-', l})
		}
		for _, l := range p.y {
			ops = append(ops, op{'+', l})
		}
	}
	aAt, bAt := make([]int, len(ops)+1), make([]int, len(ops)+1)
	for i, o := range ops {
		aAt[i+1], bAt[i+1] = aAt[i], bAt[i]
		if o.kind != '+' {
			aAt[i+1]++
		}
		if o.kind != '-' {
			bAt[i+1]++
		}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- %s\n+++ %s\n", aName, bName)
	for i := 0; i < len(ops); {
		if ops[i].kind == ' ' {
			i++
			continue
		}
		end := i
		for {
			for end < len(ops) && ops[end].kind != ' ' {
				end++
			}
			next := end
			for next < len(ops) && ops[next].kind == ' ' {
				next++
			}
			if next == len(ops) || next-end > 2*context {
				break
			}
			end = next
		}
		start, stop := max(0, i-context), min(len(ops), end+context)
		fmt.Fprintf(&out, "@@ -%s +%s @@\n", hunkRange(aAt[start], aAt[stop]-aAt[start]), hunkRange(bAt[start], bAt[stop]-bAt[start]))
		for _, o := range ops[start:stop] {
			out.WriteByte(o.kind)
			out.WriteString(o.line)
			if !strings.HasSuffix(o.line, "\n") {
				out.WriteString("\n\\ No newline at end of file\n")
			}
		}
		i = stop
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
	var out []string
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
