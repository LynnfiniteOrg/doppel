package diff

import (
	"slices"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

// keyGroup is the resource a call is about, such as "stripe payment_intents". It must never be finer than what
// makes two calls the same, or a lost key could go unnoticed.
func keyGroup(c record.Call) string {
	parts := strings.SplitN(c.Path, "/", 4)
	return c.Service + " " + parts[2]
}

// comparableKeys returns the sides' calls with only those idempotency keys that say something: where some calls to a
// resource had one and others didn't. If all had one, or none, it can't be a difference, and leaving it out keeps reports
// and saved --expect files short and as they were. If any side is from before keys were recorded, nobody knows.
func comparableKeys(sides ...[]record.Call) [][]record.Call {
	seen := map[string]map[string]bool{}
	for _, calls := range sides {
		for _, c := range calls {
			if c.TakesIdempotencyKey() {
				g := keyGroup(c)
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
			if g := seen[keyGroup(*c)]; g[""] || len(g) < 2 {
				c.IdempotencyKey = ""
			}
			c.Response = record.HideIdempotencyKey(c.Response)
		}
	}
	return out
}
