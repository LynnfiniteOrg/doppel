package upstash

import (
	"crypto/sha1"
	"encoding/hex"
	"math"
	"strconv"
	"strings"
)

type script struct {
	name string
	run  func(c *cmdCtx, keys, argv []string) (any, *redisError)
}

type dynamic int

const (
	noDynamic dynamic = iota
	strictDynamic
	optionalDynamic
)

var scripts = map[string]script{
	"b13943e359636db027ad280f1def143f02158c13": {"fixedWindow.limit (1.1.0-2.0.7)", fixedWindowLimit(noDynamic)},
	"472e55443b62f60d0991028456c57815a387066d": {"fixedWindow.limit (2.0.8)", fixedWindowLimit(strictDynamic)},
	"b2efc02798c8e9b471a10f9b1d5745db89923ff3": {"fixedWindow.limit (2.1.0-2.2.1)", fixedWindowLimit(optionalDynamic)},
	"8c4c341934502aee132643ffbe58ead3450e5208": {"fixedWindow.getRemaining (1.1.0-2.0.7)", valueOrZero},
	"40515c9dd0a08f8584f5f9b593935f6a87c1c1c3": {"fixedWindow.getRemaining (2.0.8)", fixedWindowRemaining(strictDynamic)},
	"823cb2a5a902d69681244f5e28e5ebb8f2a89edd": {"fixedWindow.getRemaining (2.1.0-2.2.1)", fixedWindowRemaining(optionalDynamic)},
	"e1391e429b699c780eb0480350cd5b7280fd9213": {"slidingWindow.limit (1.1.0-2.0.6)", slidingWindowLimit(slidingV1)},
	"9b7842963bd73721f1a3011650c23c0010848ee3": {"slidingWindow.limit (2.0.7)", slidingWindowLimit(slidingV2)},
	"977fb636fb5ceb7e98a96d1b3a1272ba018efdae": {"slidingWindow.limit (2.0.8)", slidingWindowLimit(slidingStrict)},
	"74740bb3d7792848093cdef586b6b6037c455fd6": {"slidingWindow.limit (2.1.0-2.2.1)", slidingWindowLimit(slidingOptional)},
	"65a73ac5a05bf9712903bc304b77268980c1c417": {"slidingWindow.getRemaining (1.1.0-2.0.7)", slidingWindowRemaining(noDynamic)},
	"ee3a3265fad822f83acad23f8a1e2f5c0b156b03": {"slidingWindow.getRemaining (2.0.8)", slidingWindowRemaining(strictDynamic)},
	"7ca36169e0fc9caedd81b4eef8e99854c157f9b5": {"slidingWindow.getRemaining (2.1.0-2.2.1)", slidingWindowRemaining(optionalDynamic)},
	"5bece90aeef8189a8cfd28995b479529e270b3c6": {"tokenBucket.limit (1.1.0-2.0.6)", tokenBucketLimit(noDynamic, rejectEmpty, true)},
	"d1f857ebbdaeca90ccd2cd4eada61d7c8e5db1ca": {"tokenBucket.limit (2.0.7)", tokenBucketLimit(noDynamic, rejectEmptyConsuming, false)},
	"b35c5bc0b7fdae7dd0573d4529911cabaf9d1d89": {"tokenBucket.limit (2.0.8)", tokenBucketLimit(strictDynamic, rejectEmptyConsuming, false)},
	"a9873a8026b509e99a49a0e5a2049756c693c384": {"tokenBucket.limit (2.1.0)", tokenBucketLimit(optionalDynamic, rejectEmptyConsuming, false)},
	"d60be5bd3d83482ae229309f1f7425424f891204": {"tokenBucket.limit (2.2.0-2.2.1)", tokenBucketLimit(optionalDynamic, rejectShort, false)},
	"67f84c3691a7a22a78a9a3761b836ea40ef9dd0d": {"tokenBucket.getRemaining (1.1.0-1.2.1)", tokenBucketRemainingV1},
	"a15be2bb1db2a15f7c82db06146f9d08983900d0": {"tokenBucket.getRemaining (2.0.0-2.0.7)", tokenBucketRemaining(noDynamic)},
	"deb03663e8af5a968deee895dd081be553d2611b": {"tokenBucket.getRemaining (2.0.8)", tokenBucketRemaining(strictDynamic)},
	"40daf4a441df736f5c99f8b77bbe176c909e5de4": {"tokenBucket.getRemaining (2.1.0-2.2.1)", tokenBucketRemaining(optionalDynamic)},
	"c26b12703dd137939b9a69a3a9b18e906a2d940f": {"cachedFixedWindow.limit (1.1.0-2.0.8)", cachedFixedWindowLimit},
	"1861a700bafe96c833a483af6b1c28a8897cfdb0": {"cachedFixedWindow.limit (2.1.0-2.2.1)", cachedFixedWindowLimit},
	"8e8f222ccae68b595ee6e3f3bf2199629a62b91a": {"cachedFixedWindow.getRemaining (1.1.0-2.0.8)", valueOrZero},
	"eb82f0e853d2fc9a236fa9bfbe704fda6ac2fc36": {"cachedFixedWindow.getRemaining (2.1.0-2.2.1)", valueOrZero},
	"8f7788c4a9c1632338c19094c0af5847bbd5a011": {"multiRegion fixedWindow.limit (1.1.0)", multiFixedWindowLimit(false)},
	"a8c14f3835aa87bd70e5e2116081b81664abcf5c": {"multiRegion fixedWindow.limit (1.1.3-2.0.8)", multiFixedWindowLimit(true)},
	"e04b753a75909b7f99aae4c04cf8869a8de02a9e": {"multiRegion fixedWindow.limit (2.1.0-2.2.1)", multiFixedWindowLimit(true)},
	"8ab8322d0ed5fe5ac8eb08f0c2e4557f1b4816fd": {"multiRegion fixedWindow.getRemaining (1.1.0-2.0.8)", hashFields},
	"e066c8ce3eaca142b0894ad1541e0a58c9924819": {"multiRegion fixedWindow.getRemaining (2.1.0-2.2.1)", hashFields},
	"cb4fdc2575056df7c6d422764df0de3a08d6753b": {"multiRegion slidingWindow.limit (1.1.0-2.0.6)", multiSlidingWindowLimit(false)},
	"1e7ca8dcd2d600a6d0124a67a57ea225ed62921b": {"multiRegion slidingWindow.limit (2.0.7-2.0.8)", multiSlidingWindowLimit(true)},
	"aeb4d8f381e8dafc8e69041baae1324d254ded44": {"multiRegion slidingWindow.limit (2.1.0-2.2.1)", multiSlidingWindowLimit(true)},
	"558c9306b7ec54abb50747fe0b17e5d44bd24868": {"multiRegion slidingWindow.getRemaining (1.1.0-2.0.8)", multiSlidingWindowRemaining},
	"87828c1088f6a8d1f512a434ea330189982a1c0a": {"multiRegion slidingWindow.getRemaining (2.1.0-2.2.1)", multiSlidingWindowRemaining},
	"54bd274ddc59fb3be0f42deee2f64322a10e2b50": {"resetUsedTokens (1.1.0-2.2.1)", resetTokens},
	"e8062088fe7e67994f617766e5d766490de1afb8": {"checkDenyList (1.2.1-2.2.1)", checkDenyList},
}

func scriptHash(text string) string {
	sum := sha1.Sum([]byte(text))
	return hex.EncodeToString(sum[:])
}

func unknownScript(sha string) *redisError {
	return rerr("ERR doppel's fake Upstash does not interpret Lua scripts: script " + sha +
		" is not one it knows. It runs @upstash/ratelimit's scripts (1.1.0 to 2.2.1) natively by their SHA-1; see docs/fakes/upstash.md")
}

func cmdEval(c *cmdCtx, a []string) any {
	if c.script != "" {
		return rerr("ERR This Redis command is not allowed from script")
	}
	name := strings.ToUpper(a[0])
	var sha string
	if strings.HasPrefix(name, "EVALSHA") {
		sha = strings.ToLower(a[1])
		if !c.db.scripts[sha] {
			return rerr("NOSCRIPT No matching script. Please use EVAL.")
		}
	} else {
		sha = scriptHash(a[1])
		if _, known := scripts[sha]; !known {
			return unknownScript(sha)
		}
		c.db.scripts[sha] = true
	}
	n, ok := parseInt(a[2])
	if !ok {
		return errNotInt
	}
	if n < 0 {
		return rerr("ERR Number of keys can't be negative")
	}
	if n > int64(len(a)-3) {
		return rerr("ERR Number of keys can't be greater than number of args")
	}
	keys, argv := a[3:3+n], a[3+n:]
	c.script = sha
	defer func() { c.script = "" }()
	v, err := scripts[sha].run(c, keys, argv)
	if err != nil {
		return rerr(err.msg + " script: " + sha + ", on @user_script")
	}
	return luaReply(v)
}

func cmdScript(c *cmdCtx, a []string) any {
	switch strings.ToUpper(a[1]) {
	case "LOAD":
		if len(a) != 3 {
			return arityError("script|load")
		}
		sha := scriptHash(a[2])
		if _, known := scripts[sha]; !known {
			return unknownScript(sha)
		}
		c.db.scripts[sha] = true
		return sha
	case "EXISTS":
		if len(a) < 3 {
			return arityError("script|exists")
		}
		out := []any{}
		for _, sha := range a[2:] {
			out = append(out, b2i(c.db.scripts[strings.ToLower(sha)]))
		}
		return out
	case "FLUSH":
		if len(a) > 3 || (len(a) == 3 && strings.ToUpper(a[2]) != "ASYNC" && strings.ToUpper(a[2]) != "SYNC") {
			return errSyntax
		}
		clear(c.db.scripts)
		return ok
	}
	return rerr("ERR unknown subcommand '" + a[1] + "'. Try SCRIPT HELP.")
}

func luaReply(v any) any {
	switch v := v.(type) {
	case float64:
		return int64(v)
	case bool:
		if v {
			return int64(1)
		}
		return nil
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = luaReply(x)
		}
		return out
	}
	return v
}

func (c *cmdCtx) call(args ...string) (any, *redisError) {
	v := c.exec(args)
	if err, isErr := v.(*redisError); isErr {
		return nil, err
	}
	return v, nil
}

func luaNumber(v any) (float64, bool) {
	switch v := v.(type) {
	case float64:
		return v, true
	case int64:
		return float64(v), true
	case string:
		s := strings.TrimSpace(v)
		if h, ok := strings.CutPrefix(strings.ToLower(s), "0x"); ok {
			n, err := strconv.ParseUint(h, 16, 64)
			return float64(n), err == nil
		}
		f, err := strconv.ParseFloat(s, 64)
		return f, err == nil
	}
	return 0, false
}

func num(v any) (float64, *redisError) {
	f, ok := luaNumber(v)
	if !ok {
		what := "nil"
		if _, isStr := v.(string); isStr {
			what = "string"
		}
		return 0, rerr("ERR user_script: attempt to perform arithmetic on a " + what + " value")
	}
	return f, nil
}

func luaString(f float64) string {
	if f == math.Trunc(f) && math.Abs(f) < 1e17 {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'g', 17, 64)
}

func luaMod(a, b float64) float64 { return a - math.Floor(a/b)*b }

func arg(list []string, i int) any {
	if i < len(list) {
		return list[i]
	}
	return nil
}

func argNum(list []string, i int) (float64, *redisError) { return num(arg(list, i)) }

func getOrZero(c *cmdCtx, key any) (any, *redisError) {
	k, isStr := key.(string)
	if !isStr {
		return nil, rerr("ERR Lua redis lib command arguments must be strings or integers")
	}
	v, err := c.call("GET", k)
	if err != nil || v == nil {
		return float64(0), err
	}
	return v, nil
}

func effectiveLimit(c *cmdCtx, mode dynamic, keys []string, i int, limit float64) (float64, *redisError) {
	if mode == noDynamic {
		return limit, nil
	}
	key := arg(keys, i)
	if mode == optionalDynamic && (key == nil || key == "") {
		return limit, nil
	}
	if key == "" {
		return limit, nil
	}
	k, isStr := key.(string)
	if !isStr {
		return 0, rerr("ERR Lua redis lib command arguments must be strings or integers")
	}
	v, err := c.call("GET", k)
	if err != nil || v == nil {
		return limit, err
	}
	return num(v)
}

func fixedWindowLimit(mode dynamic) func(*cmdCtx, []string, []string) (any, *redisError) {
	return func(c *cmdCtx, keys, argv []string) (any, *redisError) {
		key := arg(keys, 0)
		var limit float64
		window, inc := arg(argv, 0), arg(argv, 1)
		if mode != noDynamic {
			var err *redisError
			if limit, err = argNum(argv, 0); err != nil {
				return nil, err
			}
			window, inc = arg(argv, 1), arg(argv, 2)
			if limit, err = effectiveLimit(c, mode, keys, 1, limit); err != nil {
				return nil, err
			}
		}
		k, ks := key.(string)
		incS, is := inc.(string)
		winS, ws := window.(string)
		if !ks || !is || !ws {
			return nil, rerr("ERR Lua redis lib command arguments must be strings or integers")
		}
		r, err := c.call("INCRBY", k, incS)
		if err != nil {
			return nil, err
		}
		if n, ok := luaNumber(incS); ok && float64(r.(int64)) == n {
			if _, err := c.call("PEXPIRE", k, winS); err != nil {
				return nil, err
			}
		}
		if mode == noDynamic {
			return float64(r.(int64)), nil
		}
		return []any{float64(r.(int64)), limit}, nil
	}
}

func valueOrZero(c *cmdCtx, keys, argv []string) (any, *redisError) {
	return getOrZero(c, arg(keys, 0))
}

func fixedWindowRemaining(mode dynamic) func(*cmdCtx, []string, []string) (any, *redisError) {
	return func(c *cmdCtx, keys, argv []string) (any, *redisError) {
		limit, err := argNum(argv, 0)
		if err != nil {
			return nil, err
		}
		if limit, err = effectiveLimit(c, mode, keys, 1, limit); err != nil {
			return nil, err
		}
		v, err := getOrZero(c, arg(keys, 0))
		if err != nil {
			return nil, err
		}
		used, err := num(v)
		if err != nil {
			return nil, err
		}
		return []any{limit - used, limit}, nil
	}
}

type slidingVersion int

const (
	slidingV1 slidingVersion = iota
	slidingV2
	slidingStrict
	slidingOptional
)

func previousWeighted(c *cmdCtx, keys, argv []string, nowAt int) (cur, prev float64, err *redisError) {
	cv, err := getOrZero(c, arg(keys, 0))
	if err != nil {
		return 0, 0, err
	}
	pv, err := getOrZero(c, arg(keys, 1))
	if err != nil {
		return 0, 0, err
	}
	now, err := argNum(argv, nowAt)
	if err != nil {
		return 0, 0, err
	}
	window, err := argNum(argv, nowAt+1)
	if err != nil {
		return 0, 0, err
	}
	if cur, err = num(cv); err != nil {
		return 0, 0, err
	}
	if prev, err = num(pv); err != nil {
		return 0, 0, err
	}
	pct := luaMod(now, window) / window
	return cur, math.Floor((1 - pct) * prev), nil
}

func slidingWindowLimit(v slidingVersion) func(*cmdCtx, []string, []string) (any, *redisError) {
	return func(c *cmdCtx, keys, argv []string) (any, *redisError) {
		limit, err := argNum(argv, 0)
		if err != nil {
			return nil, err
		}
		reply := func(n float64) any {
			if v >= slidingStrict {
				return []any{n, limit}
			}
			return n
		}
		switch v {
		case slidingStrict:
			limit, err = effectiveLimit(c, strictDynamic, keys, 2, limit)
		case slidingOptional:
			limit, err = effectiveLimit(c, optionalDynamic, keys, 2, limit)
		}
		if err != nil {
			return nil, err
		}
		cur, prev, err := previousWeighted(c, keys, argv, 1)
		if err != nil {
			return nil, err
		}
		inc, err := argNum(argv, 3)
		if err != nil {
			return nil, err
		}
		if (v == slidingV1 || inc > 0) && prev+cur >= limit {
			return reply(-1), nil
		}
		incArg := luaString(inc)
		if v == slidingV1 {
			incArg, _ = arg(argv, 3).(string)
		}
		key, _ := arg(keys, 0).(string)
		r, err := c.call("INCRBY", key, incArg)
		if err != nil {
			return nil, err
		}
		newValue := float64(r.(int64))
		if newValue == inc {
			window, err := argNum(argv, 2)
			if err != nil {
				return nil, err
			}
			if _, err := c.call("PEXPIRE", key, luaString(window*2+1000)); err != nil {
				return nil, err
			}
		}
		return reply(limit - (newValue + prev)), nil
	}
}

func slidingWindowRemaining(mode dynamic) func(*cmdCtx, []string, []string) (any, *redisError) {
	return func(c *cmdCtx, keys, argv []string) (any, *redisError) {
		if mode == noDynamic {
			cur, prev, err := previousWeighted(c, keys, argv, 0)
			if err != nil {
				return nil, err
			}
			return prev + cur, nil
		}
		limit, err := argNum(argv, 0)
		if err != nil {
			return nil, err
		}
		if limit, err = effectiveLimit(c, mode, keys, 2, limit); err != nil {
			return nil, err
		}
		cur, prev, err := previousWeighted(c, keys, argv, 1)
		if err != nil {
			return nil, err
		}
		return []any{limit - (prev + cur), limit}, nil
	}
}

type rejectRule int

const (
	rejectEmpty rejectRule = iota
	rejectEmptyConsuming
	rejectShort
)

func tokenBucketLimit(mode dynamic, rule rejectRule, alwaysExpire bool) func(*cmdCtx, []string, []string) (any, *redisError) {
	return func(c *cmdCtx, keys, argv []string) (any, *redisError) {
		var vals [5]float64
		for i := range vals {
			f, err := argNum(argv, i)
			if err != nil {
				return nil, err
			}
			vals[i] = f
		}
		maxTokens, interval, refillRate, now, inc := vals[0], vals[1], vals[2], vals[3], vals[4]
		limit, err := effectiveLimit(c, mode, keys, 1, maxTokens)
		if err != nil {
			return nil, err
		}
		key, _ := arg(keys, 0).(string)
		bucket, err := c.call("HMGET", key, "refilledAt", "tokens")
		if err != nil {
			return nil, err
		}
		fields := bucket.([]any)
		refilledAt, tokens := now, limit
		if fields[0] != nil {
			if refilledAt, err = num(fields[0]); err != nil {
				return nil, err
			}
			if tokens, err = num(fields[1]); err != nil {
				return nil, err
			}
		}
		if now >= refilledAt+interval {
			refills := math.Floor((now - refilledAt) / interval)
			tokens = math.Min(limit, tokens+refills*refillRate)
			refilledAt += refills * interval
		}
		reply := func(remaining float64) any {
			if mode == noDynamic {
				return []any{remaining, refilledAt + interval}
			}
			return []any{remaining, refilledAt + interval, limit}
		}
		rejected := false
		switch rule {
		case rejectEmpty:
			rejected = tokens == 0
		case rejectEmptyConsuming:
			rejected = tokens == 0 && inc > 0
		case rejectShort:
			rejected = inc > 0 && tokens < inc
		}
		if rejected {
			return reply(-1), nil
		}
		remaining := tokens - inc
		expireAt := math.Ceil((limit-remaining)/refillRate) * interval
		if _, err := c.call("HSET", key, "refilledAt", luaString(refilledAt), "tokens", luaString(remaining)); err != nil {
			return nil, err
		}
		if alwaysExpire || expireAt > 0 {
			if _, err := c.call("PEXPIRE", key, luaString(expireAt)); err != nil {
				return nil, err
			}
		}
		return reply(remaining), nil
	}
}

func tokenBucketRemainingV1(c *cmdCtx, keys, argv []string) (any, *redisError) {
	maxTokens, err := argNum(argv, 0)
	if err != nil {
		return nil, err
	}
	key, _ := arg(keys, 0).(string)
	bucket, err := c.call("HMGET", key, "tokens")
	if err != nil {
		return nil, err
	}
	if v := bucket.([]any)[0]; v != nil {
		f, _ := luaNumber(v)
		return f, nil
	}
	return maxTokens, nil
}

func tokenBucketRemaining(mode dynamic) func(*cmdCtx, []string, []string) (any, *redisError) {
	return func(c *cmdCtx, keys, argv []string) (any, *redisError) {
		maxTokens, err := argNum(argv, 0)
		if err != nil {
			return nil, err
		}
		limit, err := effectiveLimit(c, mode, keys, 1, maxTokens)
		if err != nil {
			return nil, err
		}
		key, _ := arg(keys, 0).(string)
		bucket, err := c.call("HMGET", key, "refilledAt", "tokens")
		if err != nil {
			return nil, err
		}
		fields := bucket.([]any)
		if fields[0] == nil {
			if mode == noDynamic {
				return []any{limit, float64(-1)}, nil
			}
			return []any{limit, float64(-1), limit}, nil
		}
		tokens, _ := luaNumber(fields[1])
		refilledAt, _ := luaNumber(fields[0])
		if mode == noDynamic {
			return []any{tokens, refilledAt}, nil
		}
		return []any{tokens, refilledAt, limit}, nil
	}
}

func cachedFixedWindowLimit(c *cmdCtx, keys, argv []string) (any, *redisError) {
	key, _ := arg(keys, 0).(string)
	inc, _ := arg(argv, 1).(string)
	r, err := c.call("INCRBY", key, inc)
	if err != nil {
		return nil, err
	}
	return float64(r.(int64)), nil
}

func multiFixedWindowLimit(expires bool) func(*cmdCtx, []string, []string) (any, *redisError) {
	return func(c *cmdCtx, keys, argv []string) (any, *redisError) {
		key, _ := arg(keys, 0).(string)
		id, _ := arg(argv, 0).(string)
		window, _ := arg(argv, 1).(string)
		inc, err := argNum(argv, 2)
		if err != nil {
			return nil, err
		}
		if _, err := c.call("HSET", key, id, luaString(inc)); err != nil {
			return nil, err
		}
		v, err := c.call("HGETALL", key)
		if err != nil {
			return nil, err
		}
		fields := v.([]any)
		if expires && len(fields) == 2 {
			if f, ok := luaNumber(fields[1]); ok && f == inc {
				if _, err := c.call("PEXPIRE", key, window); err != nil {
					return nil, err
				}
			}
		}
		return fields, nil
	}
}

func hashFields(c *cmdCtx, keys, argv []string) (any, *redisError) {
	key, _ := arg(keys, 0).(string)
	return c.call("HGETALL", key)
}

func sumFields(fields []any) (float64, *redisError) {
	var sum float64
	for i := 1; i < len(fields); i += 2 {
		f, err := num(fields[i])
		if err != nil {
			return 0, err
		}
		sum += f
	}
	return sum, nil
}

func multiSlidingWindowLimit(consumingOnly bool) func(*cmdCtx, []string, []string) (any, *redisError) {
	return func(c *cmdCtx, keys, argv []string) (any, *redisError) {
		limit, err := argNum(argv, 0)
		if err != nil {
			return nil, err
		}
		now, err := argNum(argv, 1)
		if err != nil {
			return nil, err
		}
		window, err := argNum(argv, 2)
		if err != nil {
			return nil, err
		}
		requestID, _ := arg(argv, 3).(string)
		inc, err := argNum(argv, 4)
		if err != nil {
			return nil, err
		}
		currentKey, _ := arg(keys, 0).(string)
		previousKey, _ := arg(keys, 1).(string)
		cv, err := c.call("HGETALL", currentKey)
		if err != nil {
			return nil, err
		}
		pv, err := c.call("HGETALL", previousKey)
		if err != nil {
			return nil, err
		}
		current, previous := cv.([]any), pv.([]any)
		cur, err := sumFields(current)
		if err != nil {
			return nil, err
		}
		prev, err := sumFields(previous)
		if err != nil {
			return nil, err
		}
		pct := luaMod(now, window) / window
		var over bool
		if consumingOnly {
			over = inc > 0 && prev*(1-pct)+cur+inc > limit
		} else {
			over = prev*(1-pct)+cur >= limit
		}
		if over {
			return []any{current, previous, false}, nil
		}
		if _, err := c.call("HSET", currentKey, requestID, luaString(inc)); err != nil {
			return nil, err
		}
		if cur == 0 {
			if _, err := c.call("PEXPIRE", currentKey, luaString(window*2+1000)); err != nil {
				return nil, err
			}
		}
		return []any{current, previous, true}, nil
	}
}

func multiSlidingWindowRemaining(c *cmdCtx, keys, argv []string) (any, *redisError) {
	now, err := argNum(argv, 0)
	if err != nil {
		return nil, err
	}
	window, err := argNum(argv, 1)
	if err != nil {
		return nil, err
	}
	currentKey, _ := arg(keys, 0).(string)
	previousKey, _ := arg(keys, 1).(string)
	cv, err := c.call("HGETALL", currentKey)
	if err != nil {
		return nil, err
	}
	pv, err := c.call("HGETALL", previousKey)
	if err != nil {
		return nil, err
	}
	cur, err := sumFields(cv.([]any))
	if err != nil {
		return nil, err
	}
	prev, err := sumFields(pv.([]any))
	if err != nil {
		return nil, err
	}
	pct := luaMod(now, window) / window
	return cur + math.Floor((1-pct)*prev), nil
}

func resetTokens(c *cmdCtx, keys, argv []string) (any, *redisError) {
	pattern, _ := arg(keys, 0).(string)
	cursor := "0"
	for {
		v, err := c.call("SCAN", cursor, "MATCH", pattern)
		if err != nil {
			return nil, err
		}
		page := v.([]any)
		cursor = page[0].(string)
		for _, k := range page[1].([]any) {
			if _, err := c.call("DEL", k.(string)); err != nil {
				return nil, err
			}
		}
		if cursor == "0" {
			return nil, nil
		}
	}
}

func checkDenyList(c *cmdCtx, keys, argv []string) (any, *redisError) {
	all, _ := arg(keys, 0).(string)
	status, _ := arg(keys, 1).(string)
	results, err := c.call(append([]string{"SMISMEMBER", all}, argv...)...)
	if err != nil {
		return nil, err
	}
	ttl, err := c.call("TTL", status)
	if err != nil {
		return nil, err
	}
	if ttl.(int64) == -2 {
		if _, err := c.call("SETEX", status, "30", "pending"); err != nil {
			return nil, err
		}
	}
	return []any{results, float64(ttl.(int64))}, nil
}
