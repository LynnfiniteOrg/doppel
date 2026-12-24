package llm

import (
	"fmt"
	"io"
	"net/http"
	"regexp"
	"regexp/syntax"
)

const (
	maxBody  = 16 << 20
	maxParts = 1_000_000
	maxMade  = 1_000_000
	maxSteps = 2_000_000
)

type budget struct {
	steps, made int
	patterns    map[string]*pattern
}

type limitError string

func (e limitError) Error() string { return string(e) }

func guard(err *error) {
	if r := recover(); r != nil {
		l, ok := r.(limitError)
		if !ok {
			panic(r)
		}
		*err = l
	}
}

func (b *budget) work(n int) {
	if n > maxSteps-b.steps {
		b.steps = maxSteps
		panic(limitError(fmt.Sprintf("the schema takes more than the %d steps doppel spends on one request", maxSteps)))
	}
	b.steps += n
}

func (b *budget) make(n int) {
	if n > maxMade-b.made {
		b.made = maxMade
		panic(limitError(fmt.Sprintf("the answer would be longer than the %d bytes doppel makes for one request", maxMade)))
	}
	b.made += n
}

type pattern struct {
	re   *regexp.Regexp
	size int
}

func (b *budget) match(p, s string) (bool, error) {
	c, ok := b.patterns[p]
	if !ok {
		tree, err := b.parse(p)
		if err != nil {
			return false, err
		}
		size := patternSize(tree)
		b.work(4 * size)
		re, err := regexp.Compile(p)
		if err != nil {
			return false, fmt.Errorf("pattern %q is not supported (%v)", p, err)
		}
		c = &pattern{re: re, size: size}
		if b.patterns == nil {
			b.patterns = map[string]*pattern{}
		}
		b.patterns[p] = c
	}
	b.work(1 + len(s)/10*c.size)
	return c.re.MatchString(s), nil
}

func (b *budget) parse(p string) (*syntax.Regexp, error) {
	b.work(1 + len(p)/16)
	tree, err := syntax.Parse(p, syntax.Perl)
	if err != nil {
		return nil, fmt.Errorf("pattern %q is not supported (%v)", p, err)
	}
	return tree, nil
}

func patternSize(r *syntax.Regexp) int {
	n := 1 + len(r.Rune)
	for _, sub := range r.Sub {
		n = min(n+patternSize(sub), maxSteps)
	}
	if r.Op == syntax.OpRepeat {
		n = min(n*max(r.Min, r.Max, 1), maxSteps)
	}
	return n
}

var TooLarge = fmt.Sprintf("request bodies over %d MB or with more than %d values", maxBody>>20, maxParts)

func ReadBody(r *http.Request) (raw []byte, tooLarge bool) {
	raw, _ = io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if len(raw) > maxBody || parts(raw) > maxParts {
		return nil, true
	}
	return raw, false
}

func parts(raw []byte) int {
	n, quoted := 0, false
	for i := 0; i < len(raw); i++ {
		switch c := raw[i]; {
		case quoted && c == '\\':
			i++
		case c == '"':
			quoted = !quoted
		case !quoted && (c == ',' || c == '[' || c == '{'):
			n++
		}
	}
	return n
}
