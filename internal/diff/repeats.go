package diff

import (
	"maps"
	"slices"
	"strings"
)

type repeats [2][]*entry

const maxNoisyRepeats = 100

func (g *repeats) mixed() bool {
	noisy := slices.ContainsFunc(g[0], func(x *entry) bool { return len(x.noise) > 0 })
	if noisy && max(len(g[0]), len(g[1])) > maxNoisyRepeats {
		return true
	}
	for i, x := range g[0] {
		others := g[1]
		if !noisy && i > 0 {
			others = g[1][:1]
		}
		if slices.ContainsFunc(others, func(y *entry) bool { return !sameUnderNoise(x, y) }) {
			return true
		}
	}
	return false
}

type aliases map[string]string

func (a aliases) find(key string) string {
	for a[key] != "" {
		key = a[key]
	}
	return key
}

func (a aliases) join(x, y string) {
	if x, y = a.find(x), a.find(y); x != y {
		a[y] = x
	}
}

func isResponseField(field string, _ any) bool {
	return field == "status" || field == "response" || field == "headers"
}

func requestKey(e *entry, noise map[string]bool) string {
	request := maps.Clone(maskedValue(e, &entry{noise: noise}))
	maps.DeleteFunc(request, isResponseField)
	return canonical(request)
}

func requestNoise(e *entry) map[string]bool {
	var out map[string]bool
	for leaf := range e.noise {
		if strings.HasPrefix(leaf, "path") || strings.HasPrefix(leaf, "query") || strings.HasPrefix(leaf, "request") || leaf == "idempotency_key" {
			if out == nil {
				out = map[string]bool{}
			}
			out[leaf] = true
		}
	}
	return out
}

func numberRepeats(a, b []*entry) {
	groups, names, known := map[string]*repeats{}, aliases{}, map[string]bool{}
	masks := map[string]map[string]bool{}
	raw := [2][]string{make([]string, len(a)), make([]string, len(b))}
	for i, x := range a {
		key := requestKey(x, nil)
		raw[0][i], known[key] = key, true
		if noise := requestNoise(x); noise != nil {
			masked := requestKey(x, noise)
			known[masked] = true
			names.join(key, masked)
			masks[noiseSignature(noise)] = noise
		}
	}
	sigs := sortedKeys(masks)
	for i, y := range b {
		key := requestKey(y, nil)
		raw[1][i] = key
		for _, sig := range sigs {
			if masked := requestKey(y, masks[sig]); known[masked] {
				names.join(key, masked)
			}
		}
	}
	for side, entries := range [2][]*entry{a, b} {
		for i, e := range entries {
			key := names.find(raw[side][i])
			if groups[key] == nil {
				groups[key] = &repeats{}
			}
			groups[key][side] = append(groups[key][side], e)
		}
	}
	for _, g := range groups {
		numbered := len(g[0]) > 0 && len(g[1]) > 0 && slices.ContainsFunc(g[:], anyOverlap) && g.mixed()
		for _, entries := range g {
			for i, e := range entries {
				e.turn = 0
				if numbered {
					e.turn = i + 1
				}
			}
		}
	}
}
