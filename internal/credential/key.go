package credential

import (
	"regexp"
	"strings"
)

const (
	lineBreak = `(?:\s|\\+[rn])`
	keyHeader = `(?:Proc-Type|DEK-Info|Version|Comment):[^\r\n\\]*`
	privateID = `[A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`
)

var (
	keyBegin = regexp.MustCompile(`-----BEGIN ` + privateID)
	keyEnd   = regexp.MustCompile(`-----END ` + privateID)
	anyBegin = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]+-----`)
	anyEnd   = regexp.MustCompile(`-----END [A-Z0-9 ]+-----`)
	cutKey   = regexp.MustCompile(`^(?:` + lineBreak + `*(?:` + keyHeader + `|[A-Za-z0-9+/=]{16,}))*(?:` + lineBreak + `+[A-Za-z0-9+/=]{1,15}(?:\.\.\.)?$)?`)
	headTail = regexp.MustCompile(`(?:^[A-Za-z0-9+/=]+|[A-Za-z0-9+/=]{16,})(?:` + lineBreak + `+[A-Za-z0-9+/=]+)*` + lineBreak + `*$`)
	edge     = regexp.MustCompile(`^` + lineBreak + `+|` + lineBreak + `+$`)
	fullLine = regexp.MustCompile(`^[A-Za-z0-9+/]{60,76}$`)
	keyLine  = regexp.MustCompile(`^[A-Za-z0-9+/]+={0,2}$`)
	hexLine  = regexp.MustCompile(`^[0-9a-fA-F]+$`)
)

func inKeys(s string) []span {
	var out []span
	add := func(start, end int) {
		for loc := edge.FindStringIndex(s[start:end]); loc != nil && start < end; loc = edge.FindStringIndex(s[start:end]) {
			if loc[0] == 0 {
				start += loc[1]
			} else {
				end = start + loc[0]
			}
		}
		if start < end {
			out = append(out, span{start: start, end: end, kind: secret})
		}
	}
	at := 0
	for {
		begin, end := keyBegin.FindStringIndex(s[at:]), keyEnd.FindStringIndex(s[at:])
		switch {
		case begin == nil && end == nil:
			return out
		case begin == nil || end != nil && end[0] < begin[0]:
			if m := headTail.FindStringIndex(s[at : at+end[0]]); m != nil {
				start := at + m[0]
				if start > 0 && s[start-1] == '\\' && strings.IndexByte("rn", s[start]) >= 0 {
					start++
				}
				add(start, at+end[0])
			}
			at += end[1]
		default:
			start := at + begin[1]
			end := keyEnd.FindStringIndex(s[start:])
			if next := keyBegin.FindStringIndex(s[start:]); end != nil && (next == nil || end[0] < next[0]) {
				add(start, start+end[0])
				at = start + end[1]
				continue
			}
			at = start + len(cutKey.FindString(s[start:]))
			add(start, at)
		}
	}
}

func isDiff(s string) bool {
	return strings.HasPrefix(s, "--- ") && strings.Contains(s, "\n+++ ") && strings.Contains(s, "\n@@ -")
}

type diffLine struct {
	start, end int
	prefix     byte
}

func inDiff(s, kind string, whole bool) []span {
	var lines []diffLine
	hidden := map[int]bool{}
	hunk := 0
	finish := func() {
		for _, side := range []byte{'-', '+'} {
			var at []int
			for i := hunk; i < len(lines); i++ {
				if lines[i].prefix == ' ' || lines[i].prefix == side {
					at = append(at, i)
				}
			}
			markKeyLines(s, lines, at, whole, hidden)
		}
		hunk = len(lines)
	}
	for i, at := 0, 0; at < len(s); i++ {
		end := lineEnd(s, at)
		if n := strings.IndexByte(s[at:], '\n'); n >= 0 {
			end = at + n
		} else {
			end = len(s)
		}
		switch {
		case i < 2:
		case strings.HasPrefix(s[at:end], "@@ -"):
			finish()
			lines = append(lines, diffLine{prefix: '@'})
			hunk = len(lines)
		case end > at && strings.IndexByte(" -+", s[at]) >= 0:
			content := s[at+1 : end]
			start := at + 1 + len(content) - len(strings.TrimLeft(content, " \t"))
			lines = append(lines, diffLine{start, max(start, at+1+len(strings.TrimRight(content, " \t\r"))), s[at]})
		}
		at = end + 1
	}
	finish()
	var out []span
	for i := 0; i < len(lines); i++ {
		if !hidden[i] {
			continue
		}
		last, value := i, []string{s[lines[i].start:lines[i].end]}
		for hidden[last+1] && lines[last+1].prefix == lines[i].prefix {
			last++
			value = append(value, s[lines[last].start:lines[last].end])
		}
		out = append(out, span{start: lines[i].start, end: lines[last].end, kind: kind, value: strings.Join(value, "\n")})
		i = last
	}
	return out
}

func markKeyLines(s string, lines []diffLine, at []int, whole bool, hidden map[int]bool) {
	const unknown, private, public = 0, 1, 2
	state := unknown
	var loose []int
	content := func(i int) string { return s[lines[i].start:lines[i].end] }
	for _, i := range at {
		text := content(i)
		begin, end := anyBegin.FindString(text), anyEnd.FindString(text)
		switch {
		case begin != "" && end != "":
			state = public
		case end != "":
			if state == unknown && keyEnd.MatchString(end) {
				for _, j := range loose {
					hidden[j] = true
				}
			}
			state, loose = public, nil
		case begin != "":
			state, loose = public, nil
			if keyBegin.MatchString(begin) {
				state = private
			}
		case text == "":
		case whole || state == private:
			hidden[i] = true
		case state == unknown && keyLine.MatchString(text) && !hexLine.MatchString(text):
			loose = append(loose, i)
			continue
		}
		if state == unknown && !whole {
			markLoose(content, loose, hidden)
			loose = nil
		}
	}
	markLoose(content, loose, hidden)
}

func markLoose(content func(int) string, loose []int, hidden map[int]bool) {
	for i := 0; i < len(loose); {
		n := i
		for n < len(loose) && fullLine.MatchString(content(loose[n])) {
			n++
		}
		if n-i >= 2 {
			if n < len(loose) {
				n++
			}
			for _, j := range loose[i:n] {
				hidden[j] = true
			}
		}
		i = max(n, i+1)
	}
}
