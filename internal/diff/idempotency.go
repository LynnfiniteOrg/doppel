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

type knownKeys struct{ shared, own map[string]string }

func isStripe(c record.Call) bool { return c.Service == "stripe" }

func comparableKeys(a, b, control []record.Call) (sides [3][]record.Call, known knownKeys) {
	sides = [3][]record.Call{a, b, control}
	compared, controls := statedKeys{}, statedKeys{}
	compared.add(a)
	compared.add(b)
	controls.add(control)
	if !slices.ContainsFunc(sides[:], func(calls []record.Call) bool { return slices.ContainsFunc(calls, isStripe) }) {
		return sides, known
	}
	known = knownKeys{shared: map[string]string{}, own: map[string]string{}}
	differing := map[string]bool{}
	for resource, stated := range compared {
		if compared.unknown(resource) {
			continue
		}
		all := maps.Clone(stated)
		if !controls.unknown(resource) {
			maps.Copy(all, controls[resource])
		}
		if len(all) > 1 {
			differing[resource] = true
			continue
		}
		for key := range all {
			known.shared[resource] = key
		}
	}
	for change, calls := range map[string][]record.Call{"only_in_a": a, "only_in_b": b} {
		for _, c := range calls {
			if !c.TakesIdempotencyKey() || !compared.unknown(resourceWithoutIDs(c)) {
				continue
			}
			request := change + requestIdentity(c.Method, c.Path, c.Query, c.Request, c.Headers)
			if key, seen := known.own[request]; seen && key != c.IdempotencyKey {
				known.own[request] = ""
			} else {
				known.own[request] = c.IdempotencyKey
			}
		}
	}
	for i, calls := range sides {
		sides[i] = slices.Clone(calls)
		for j := range sides[i] {
			c := &sides[i][j]
			if c.TakesIdempotencyKey() && !differing[resourceWithoutIDs(*c)] {
				c.IdempotencyKey = ""
			}
			if isStripe(*c) {
				c.Response = record.HideIdempotencyKey(c.Response)
			}
		}
	}
	return sides, known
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

func (known knownKeys) stateOnUnpaired(items []ItemDiff) {
	state := func(change string, v any) any {
		item, _ := v.(map[string]any)
		c := itemCall(item)
		if item[keyField] != nil || !c.TakesIdempotencyKey() {
			return v
		}
		key := known.shared[resourceWithoutIDs(c)]
		if key == "" {
			key = known.own[change+requestIdentity(c.Method, c.Path, item["query"], item["request"], item["headers"])]
		}
		if key == "" {
			return v
		}
		item = maps.Clone(item)
		item[keyField] = key
		return item
	}
	for i := range items {
		switch items[i].Change {
		case "only_in_a":
			items[i].A = state(items[i].Change, items[i].A)
		case "only_in_b":
			items[i].B = state(items[i].Change, items[i].B)
		}
	}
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
