package diff

import (
	"slices"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func resourceWithoutIDs(c record.Call) string {
	parts := strings.SplitN(c.Path, "/", 4)
	return c.Service + " " + parts[2]
}

func comparableKeys(sides ...[]record.Call) [][]record.Call {
	seen := map[string]map[string]bool{}
	for _, calls := range sides {
		for _, c := range calls {
			if c.TakesIdempotencyKey() {
				g := resourceWithoutIDs(c)
				if seen[g] == nil {
					seen[g] = map[string]bool{}
				}
				seen[g][c.IdempotencyKey] = true
			}
		}
	}
	if len(seen) == 0 {
		return sides
	}
	out := slices.Clone(sides)
	for i, calls := range sides {
		out[i] = slices.Clone(calls)
		for j := range out[i] {
			c := &out[i][j]
			if !c.TakesIdempotencyKey() {
				continue
			}
			if g := seen[resourceWithoutIDs(*c)]; g[""] || len(g) < 2 {
				c.IdempotencyKey = ""
			}
			c.Response = record.HideIdempotencyKey(c.Response)
		}
	}
	return out
}
