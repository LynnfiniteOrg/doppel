package diff

import (
	"fmt"
	"maps"
	"slices"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const keyField = "idempotency_key"

func resourceWithoutIDs(c record.Call) string {
	return c.Service + " " + c.PathParts()[1]
}

type statedKeys map[string]map[string]bool

func (s statedKeys) add(calls []record.Call) {
	for _, c := range calls {
		if c.TakesIdempotencyKey() {
			g := resourceWithoutIDs(c)
			if s[g] == nil {
				s[g] = map[string]bool{}
			}
			s[g][c.IdempotencyKey] = true
		}
	}
}

func (s statedKeys) unknown(resource string) bool { return s[resource][""] }

type callKey struct{ compared, stated string }

type sideKeys []callKey

func (keys sideKeys) of(calls []int) sideKeys {
	if keys == nil {
		return nil
	}
	out := make(sideKeys, len(calls))
	for i, call := range calls {
		out[i] = keys[call]
	}
	return out
}

func (keys sideKeys) comparedAt(i int) string {
	if keys == nil {
		return ""
	}
	return keys[i].compared
}

func sameKeys(a, b sideKeys, n int) bool {
	for i := range n {
		if a.comparedAt(i) != b.comparedAt(i) {
			return false
		}
	}
	return true
}

func setKeys(es []*entry, keys sideKeys) {
	for i, k := range keys {
		e := es[i]
		e.statedKey = k.stated
		if k.compared != "" {
			e.value[keyField], e.leaves[keyField] = k.compared, k.compared
			e.canon, e.paths = nil, nil
		}
	}
}

func (e *entry) unpaired(shown map[string]any) map[string]any {
	if e.statedKey == "" || shown[keyField] != nil {
		return shown
	}
	shown = maps.Clone(shown)
	shown[keyField] = e.statedKey
	return shown
}

func isStripe(c record.Call) bool { return c.Service == "stripe" }

func takeKeysOff(a, b, control []record.Call) (sides [3][]record.Call, keysA, keysB sideKeys) {
	sides = [3][]record.Call{a, b, control}
	if !slices.ContainsFunc(sides[:], func(calls []record.Call) bool { return slices.ContainsFunc(calls, isStripe) }) {
		return sides, nil, nil
	}
	stated := statedKeys{}
	stated.add(a)
	stated.add(b)
	for i, calls := range sides {
		sides[i] = slices.Clone(calls)
		for j := range sides[i] {
			c := &sides[i][j]
			c.IdempotencyKey = ""
			if isStripe(*c) {
				c.Response = record.HideIdempotencyKey(c.Response)
			}
		}
	}
	return sides, stated.keysOf(a), stated.keysOf(b)
}

func (s statedKeys) keysOf(calls []record.Call) sideKeys {
	keys, sent := make(sideKeys, len(calls)), map[string]string{}
	bothWays := map[string]bool{}
	identity := func(c record.Call) string { return requestIdentity(c.Method, c.Path, c.Query, c.Request, c.Headers) }
	ownOnly := func(c record.Call) bool { return c.TakesIdempotencyKey() && s.unknown(resourceWithoutIDs(c)) }
	for _, c := range calls {
		if ownOnly(c) {
			request := identity(c)
			if key, seen := sent[request]; seen && key != c.IdempotencyKey {
				bothWays[request] = true
			}
			sent[request] = c.IdempotencyKey
		}
	}
	for i, c := range calls {
		switch {
		case !c.TakesIdempotencyKey():
		case !ownOnly(c):
			keys[i].stated = c.IdempotencyKey
			if len(s[resourceWithoutIDs(c)]) > 1 {
				keys[i].compared = c.IdempotencyKey
			}
		case !bothWays[identity(c)]:
			keys[i].stated = c.IdempotencyKey
		}
	}
	return keys
}

func requestIdentity(method, path, query, request, headers any) string {
	return canonical([]any{method, path, query, request, headers})
}

func itemCall(item map[string]any) record.Call {
	var c record.Call
	c.Service, _ = item["service"].(string)
	c.Kind, _ = item["kind"].(string)
	c.Method, _ = item["method"].(string)
	c.Path, _ = item["path"].(string)
	c.IdempotencyKey, _ = item[keyField].(string)
	return c
}

func withoutKey(item map[string]any) map[string]any {
	item = maps.Clone(item)
	delete(item, keyField)
	return item
}

type approval struct {
	key, keyless string
	statesKey    bool
}

func (saved approval) covers(found approval) bool {
	return saved.key == found.key || saved.keyless == found.keyless && !(saved.statesKey && found.statesKey)
}

func approvalOf(f Finding) approval {
	key := approvalKey(f)
	exact := approval{key: key, keyless: key, statesKey: true}
	if f.Section != "calls" {
		return exact
	}
	stripe, statesKey := false, false
	f.Difference = maps.Clone(f.Difference)
	for _, side := range []string{"a", "b"} {
		item := object(f.Difference[side])
		if !isStripe(itemCall(item)) {
			continue
		}
		stripe, statesKey = true, statesKey || item[keyField] != nil
		item = withoutKey(item)
		if item["response"] != nil {
			item["response"] = record.HideIdempotencyKey(item["response"])
		}
		f.Difference[side] = item
	}
	if !stripe {
		return exact
	}
	return approval{key: key, keyless: approvalKey(f), statesKey: statesKey}
}

func withoutQuotedKeys(section string, match map[string]any) map[string]any {
	if section != "calls" {
		return match
	}
	return hideQuotedKeys(match).(map[string]any)
}

func hideQuotedKeys(v any) any {
	switch v := v.(type) {
	case string:
		return record.HideQuotedKey(v)
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, member := range v {
			if lines, ok := member.(string); ok && k == "text" {
				out[k] = record.HideQuotedKeyInLines(lines)
				continue
			}
			out[k] = hideQuotedKeys(member)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = hideQuotedKeys(item)
		}
		return out
	}
	return v
}

func validKeyStatement(item map[string]any) error {
	stated, ok := item[keyField]
	if !ok {
		return nil
	}
	if !itemCall(item).TakesIdempotencyKey() {
		return fmt.Errorf("%s applies only to Stripe requests that can have one: POST, and DELETE on /v2", keyField)
	}
	if stated != record.KeySent && stated != record.KeyNotSent {
		return fmt.Errorf("%s must be %q or %q", keyField, record.KeySent, record.KeyNotSent)
	}
	return nil
}
