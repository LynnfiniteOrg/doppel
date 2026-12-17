package upstash

import "testing"

func TestPushBatchOrder(t *testing.T) {
	h := newHarness(t, t.TempDir())
	h.expect(
		[2]any{a("LPUSHX", "todo", "a", "b"), "0"},
		[2]any{a("LPUSH", "todo", "a", "b", "c"), "3"},
		[2]any{a("LPUSHX", "todo", "d", "e"), "5"},
		[2]any{a("RPUSH", "todo", "f", "g"), "7"},
		[2]any{a("RPUSHX", "todo", "h", "i"), "9"},
		[2]any{a("LRANGE", "todo", 0, -1), `["e","d","c","b","a","f","g","h","i"]`},
		[2]any{a("LPOP", "todo", 3), `["e","d","c"]`},
		[2]any{a("LPUSH", "todo", "x", "y"), "8"},
		[2]any{a("LRANGE", "todo", 0, -1), `["y","x","b","a","f","g","h","i"]`},
	)
}
