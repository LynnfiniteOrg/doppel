package diff

import (
	"maps"
	"slices"
	"strings"
)

type repeats [2][]*entry

func (g *repeats) mixed() bool {
	first := g[0][0]
	differs := func(e *entry) bool { return !sameUnderNoise(first, e) }
	return slices.ContainsFunc(g[0], func(x *entry) bool { return !sameUnderNoise(x, first) }) ||
		slices.ContainsFunc(g[0], differs) || slices.ContainsFunc(g[1], differs)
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
		if strings.HasPrefix(leaf, "path") || strings.HasPrefix(leaf, "query") || strings.HasPrefix(leaf, "request") {
			if out == nil {
				out = map[string]bool{}
			}
			out[leaf] = true
		}
	}
	return out
}

func numberRepeats(a, b []*entry) {
	groups, exact := map[string]*repeats{}, map[string]string{}
	masks := map[string]map[string]bool{}
	add := func(side int, key string, e *entry) {
		if groups[key] == nil {
			groups[key] = &repeats{}
		}
		groups[key][side] = append(groups[key][side], e)
	}
	for _, x := range a {
		raw := requestKey(x, nil)
		key := raw
		if noise := requestNoise(x); noise != nil {
			key = requestKey(x, noise)
			masks[noiseSignature(noise)] = noise
		}
		if _, ok := exact[raw]; !ok {
			exact[raw] = key
		}
		add(0, key, x)
	}
	sigs := sortedKeys(masks)
	for _, y := range b {
		raw := requestKey(y, nil)
		key, ok := exact[raw]
		for i := 0; !ok && i < len(sigs); i++ {
			key = requestKey(y, masks[sigs[i]])
			_, ok = groups[key]
		}
		if !ok {
			key = raw
		}
		add(1, key, y)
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
