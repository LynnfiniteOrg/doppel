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

func TestMovedQueueOrderAndExpiry(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, dir)
	h.expect(
		[2]any{a("LPUSH", "ready", "a", "b", "c", "d", "e", "f"), "6"},
		[2]any{a("EXPIRE", "ready", 90), "1"},
		[2]any{a("RPUSH", "busy", "z"), "1"},
		[2]any{a("EXPIRE", "busy", 30), "1"},
		[2]any{a("RPOPLPUSH", "ready", "busy"), `"a"`},
		[2]any{a("LMOVE", "ready", "busy", "LEFT", "LEFT"), `"f"`},
		[2]any{a("RPOPLPUSH", "busy", "busy"), `"z"`},
		[2]any{a("LMOVE", "busy", "busy", "LEFT", "RIGHT"), `"z"`},
		[2]any{a("RPOPLPUSH", "ready", "busy"), `"b"`},
		[2]any{a("LINSERT", "busy", "AFTER", "f", "x"), "5"},
		[2]any{a("LSET", "busy", -1, "y"), `"OK"`},
		[2]any{a("LPOS", "busy", "x"), "2"},
		[2]any{a("LRANGE", "busy", 0, -1), `["b","f","x","a","y"]`},
	)
	h.close()
	h = newHarness(t, dir)
	h.expect(
		[2]any{a("TTL", "ready"), "90"},
		[2]any{a("TTL", "busy"), "30"},
		[2]any{a("LRANGE", "ready", 0, -1), `["e","d","c"]`},
		[2]any{a("LRANGE", "busy", 0, -1), `["b","f","x","a","y"]`},
		[2]any{a("LPUSH", "busy", "x"), "6"},
		[2]any{a("LREM", "busy", -1, "x"), "1"},
		[2]any{a("LPUSH", "busy", "w"), "6"},
		[2]any{a("LTRIM", "busy", 1, -2), `"OK"`},
		[2]any{a("LPOP", "busy", 4), `["x","b","f","a"]`},
		[2]any{a("TTL", "busy"), "-2"},
	)
}
