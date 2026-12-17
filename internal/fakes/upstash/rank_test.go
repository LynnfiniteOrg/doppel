package upstash

import "testing"

func TestSortedSetRepeatedReadsAndMutations(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, dir)
	h.expect(
		[2]any{a("ZADD", "z", 2, "b", 2, "a", "+inf", "top", "-inf", "last"), "4"},
		[2]any{a("ZRANK", "z", "a"), "1"},
		[2]any{a("ZREVRANK", "z", "b", "WITHSCORE"), `[1,"2"]`},
		[2]any{a("ZREVRANGE", "z", -3, -2), `["b","a"]`},
		[2]any{a("ZREVRANGEBYSCORE", "z", "+inf", "-inf", "LIMIT", 1, 2), `["b","a"]`},
		[2]any{a("ZRANGE", "z", 0, -1), `["last","a","b","top"]`},
		[2]any{a("ZINCRBY", "z", 4, "a"), `"6"`},
		[2]any{a("ZRANK", "z", "b"), "1"},
		[2]any{a("ZADD", "z", "CH", 0, "a"), "1"},
		[2]any{a("ZRANK", "z", "b"), "2"},
		[2]any{a("ZREM", "z", "a"), "1"},
		[2]any{a("ZRANK", "z", "a"), "null"},
		[2]any{a("ZREVRANK", "z", "last"), "2"},
		[2]any{a("ZPOPMAX", "z"), `["top","inf"]`},
		[2]any{a("ZREVRANK", "z", "b"), "0"},
		[2]any{a("ZREMRANGEBYRANK", "z", 0, 0), "1"},
		[2]any{a("ZRANK", "z", "b"), "0"},
		[2]any{a("ZADD", "z", 2, "c", 3, "d"), "2"},
		[2]any{a("ZREVRANGE", "z", 0, 2), `["d","c","b"]`},
	)
	h.close()
	reloaded := newHarness(t, dir)
	reloaded.expect(
		[2]any{a("ZRANK", "z", "c", "WITHSCORE"), `[1,"2"]`},
		[2]any{a("ZSCAN", "z", 0, "COUNT", 2), `["2",["b","2","c","2"]]`},
		[2]any{a("ZREMRANGEBYSCORE", "z", 3, "+inf"), "1"},
		[2]any{a("ZREVRANGEBYLEX", "z", "+", "-", "LIMIT", 1, -1), `["b"]`},
		[2]any{a("ZPOPMIN", "z"), `["b","2"]`},
		[2]any{a("ZRANK", "z", "c"), "0"},
	)
}
