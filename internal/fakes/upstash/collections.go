package upstash

import (
	"math"
	"slices"
	"strconv"
	"strings"
)

var collectionCommands = map[string]command{
	"HSET":             {-4, true, cmdHSet},
	"HMSET":            {-4, true, cmdHSet},
	"HSETNX":           {4, true, cmdHSetNX},
	"HGET":             {3, false, cmdHGet},
	"HMGET":            {-3, false, cmdHMGet},
	"HGETALL":          {2, false, cmdHGetAll},
	"HDEL":             {-3, true, cmdHDel},
	"HEXISTS":          {3, false, cmdHExists},
	"HKEYS":            {2, false, cmdHGetAll},
	"HVALS":            {2, false, cmdHGetAll},
	"HLEN":             {2, false, cmdHLen},
	"HSTRLEN":          {3, false, cmdHStrlen},
	"HINCRBY":          {4, true, cmdHIncrBy},
	"HINCRBYFLOAT":     {4, true, cmdHIncrByFloat},
	"HSCAN":            {-3, false, cmdHScan},
	"LPUSH":            {-3, true, cmdPush},
	"RPUSH":            {-3, true, cmdPush},
	"LPUSHX":           {-3, true, cmdPush},
	"RPUSHX":           {-3, true, cmdPush},
	"LPOP":             {-2, false, cmdPop},
	"RPOP":             {-2, false, cmdPop},
	"LRANGE":           {4, false, cmdLRange},
	"LLEN":             {2, false, cmdLLen},
	"LINDEX":           {3, false, cmdLIndex},
	"LSET":             {4, true, cmdLSet},
	"LREM":             {4, true, cmdLRem},
	"LTRIM":            {4, true, cmdLTrim},
	"LINSERT":          {5, true, cmdLInsert},
	"LPOS":             {-3, false, cmdLPos},
	"LMOVE":            {5, false, cmdLMove},
	"RPOPLPUSH":        {3, false, cmdLMove},
	"SADD":             {-3, true, cmdSAdd},
	"SREM":             {-3, true, cmdSRem},
	"SMEMBERS":         {2, false, cmdSMembers},
	"SISMEMBER":        {3, false, cmdSIsMember},
	"SMISMEMBER":       {-3, false, cmdSIsMember},
	"SCARD":            {2, false, cmdSCard},
	"SPOP":             {-2, false, cmdSPop},
	"SRANDMEMBER":      {-2, false, cmdSPop},
	"SUNION":           {-2, false, cmdSetOp},
	"SINTER":           {-2, false, cmdSetOp},
	"SDIFF":            {-2, false, cmdSetOp},
	"SUNIONSTORE":      {-3, true, cmdSetOp},
	"SINTERSTORE":      {-3, true, cmdSetOp},
	"SDIFFSTORE":       {-3, true, cmdSetOp},
	"SMOVE":            {4, true, cmdSMove},
	"SSCAN":            {-3, false, cmdSScan},
	"ZADD":             {-4, true, cmdZAdd},
	"ZINCRBY":          {4, true, cmdZIncrBy},
	"ZREM":             {-3, true, cmdZRem},
	"ZSCORE":           {3, false, cmdZScore},
	"ZMSCORE":          {-3, false, cmdZMScore},
	"ZCARD":            {2, false, cmdZCard},
	"ZCOUNT":           {4, false, cmdZCount},
	"ZLEXCOUNT":        {4, false, cmdZCount},
	"ZRANK":            {-3, false, cmdZRank},
	"ZREVRANK":         {-3, false, cmdZRank},
	"ZRANGE":           {-4, false, cmdZRange},
	"ZREVRANGE":        {-4, false, cmdZRange},
	"ZRANGEBYSCORE":    {-4, false, cmdZRange},
	"ZREVRANGEBYSCORE": {-4, false, cmdZRange},
	"ZRANGEBYLEX":      {-4, false, cmdZRange},
	"ZREVRANGEBYLEX":   {-4, false, cmdZRange},
	"ZREMRANGEBYSCORE": {4, true, cmdZRemRange},
	"ZREMRANGEBYRANK":  {4, true, cmdZRemRange},
	"ZREMRANGEBYLEX":   {4, true, cmdZRemRange},
	"ZPOPMIN":          {-2, false, cmdZPop},
	"ZPOPMAX":          {-2, false, cmdZPop},
	"ZSCAN":            {-3, false, cmdZScan},
}

func cmdHSet(c *cmdCtx, a []string) any {
	if len(a)%2 != 0 {
		return arityError(a[0])
	}
	e, err := c.create(a[1], typeHash)
	if err != nil {
		return err
	}
	var added int64
	for i := 2; i < len(a); i += 2 {
		if e.hash.set(a[i], a[i+1]) {
			added++
		}
	}
	if strings.ToUpper(a[0]) == "HMSET" {
		return ok
	}
	return added
}

func cmdHSetNX(c *cmdCtx, a []string) any {
	e, err := c.create(a[1], typeHash)
	if err != nil {
		return err
	}
	if _, ok := e.hash.get(a[2]); ok {
		return int64(0)
	}
	e.hash.set(a[2], a[3])
	return int64(1)
}

func cmdHGet(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeHash)
	if err != nil {
		return err
	}
	if e == nil {
		return nil
	}
	if v, ok := e.hash.get(a[2]); ok {
		return v
	}
	return nil
}

func cmdHMGet(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeHash)
	if err != nil {
		return err
	}
	out := make([]any, 0, len(a)-2)
	for _, f := range a[2:] {
		if e == nil {
			out = append(out, nil)
		} else if v, ok := e.hash.get(f); ok {
			out = append(out, v)
		} else {
			out = append(out, nil)
		}
	}
	return out
}

func cmdHGetAll(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeHash)
	if err != nil {
		return err
	}
	out := []any{}
	if e == nil {
		return out
	}
	name := strings.ToUpper(a[0])
	for _, f := range e.hash.keys {
		if name != "HVALS" {
			out = append(out, f)
		}
		if name != "HKEYS" {
			out = append(out, e.hash.values[f])
		}
	}
	return out
}

func cmdHDel(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeHash)
	if err != nil {
		return err
	}
	if e == nil {
		return int64(0)
	}
	var n int64
	for _, f := range a[2:] {
		if e.hash.del(f) {
			n++
		}
	}
	c.tidy(a[1], e)
	return n
}

func cmdHExists(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeHash)
	if err != nil {
		return err
	}
	if e == nil {
		return int64(0)
	}
	_, ok := e.hash.get(a[2])
	return b2i(ok)
}

func cmdHLen(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeHash)
	if err != nil {
		return err
	}
	if e == nil {
		return int64(0)
	}
	return int64(e.hash.len())
}

func cmdHStrlen(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeHash)
	if err != nil {
		return err
	}
	if e == nil {
		return int64(0)
	}
	v, _ := e.hash.get(a[2])
	return int64(len(v))
}

func cmdHIncrBy(c *cmdCtx, a []string) any {
	by, ierr := intArg(a[3])
	if ierr != nil {
		return ierr
	}
	e, err := c.get(a[1], typeHash)
	if err != nil {
		return err
	}
	var cur int64
	if e != nil {
		if v, ok := e.hash.get(a[2]); ok {
			n, ok := parseInt(v)
			if !ok {
				return rerr("ERR hash value is not an integer")
			}
			cur = n
		}
	}
	if (by > 0 && cur > math.MaxInt64-by) || (by < 0 && cur < math.MinInt64-by) {
		return errOverflow
	}
	e, _ = c.create(a[1], typeHash)
	cur += by
	e.hash.set(a[2], strconv.FormatInt(cur, 10))
	return cur
}

func cmdHIncrByFloat(c *cmdCtx, a []string) any {
	by, ferr := floatArg(a[3])
	if ferr != nil {
		return ferr
	}
	e, err := c.get(a[1], typeHash)
	if err != nil {
		return err
	}
	var cur float64
	if e != nil {
		if v, ok := e.hash.get(a[2]); ok {
			f, ok := parseScore(v)
			if !ok {
				return rerr("ERR hash value is not a float")
			}
			cur = f
		}
	}
	cur += by
	if math.IsNaN(cur) || math.IsInf(cur, 0) {
		return rerr("ERR increment would produce NaN or Infinity")
	}
	e, _ = c.create(a[1], typeHash)
	s := formatIncrFloat(cur)
	e.hash.set(a[2], s)
	return s
}

func cmdHScan(c *cmdCtx, a []string) any {
	cursor, match, count, _, err := scanArgs(a, 2, false)
	if err != nil {
		return err
	}
	e, terr := c.get(a[1], typeHash)
	if terr != nil {
		return terr
	}
	out := []any{}
	if e == nil {
		return []any{"0", out}
	}
	page, next := scanPage(e.hash.keys, cursor, count)
	for _, f := range page {
		if match == "" || globMatch(match, f) {
			out = append(out, f, e.hash.values[f])
		}
	}
	return []any{strconv.Itoa(next), out}
}

func cmdPush(c *cmdCtx, a []string) any {
	name := strings.ToUpper(a[0])
	var e *entry
	var err *redisError
	if strings.HasSuffix(name, "X") {
		e, err = c.get(a[1], typeList)
		if err != nil {
			return err
		}
		if e == nil {
			return int64(0)
		}
	} else if e, err = c.create(a[1], typeList); err != nil {
		return err
	}
	values := a[2:]
	if name[0] == 'L' {
		e.list = slices.Insert(e.list, 0, values...)
		slices.Reverse(e.list[:len(values)])
	} else {
		e.list = append(e.list, values...)
	}
	return int64(len(e.list))
}

func cmdPop(c *cmdCtx, a []string) any {
	if len(a) > 3 {
		return arityError(a[0])
	}
	count, withCount := int64(1), len(a) == 3
	if withCount {
		n, ok := parseInt(a[2])
		if !ok || n < 0 {
			return rerr("ERR value is out of range, must be positive")
		}
		count = n
	}
	e, err := c.get(a[1], typeList)
	if err != nil {
		return err
	}
	if e == nil {
		return nil
	}
	var out []any
	for i := int64(0); i < count && len(e.list) > 0; i++ {
		if strings.ToUpper(a[0]) == "LPOP" {
			out = append(out, e.list[0])
			e.list = e.list[1:]
		} else {
			out = append(out, e.list[len(e.list)-1])
			e.list = e.list[:len(e.list)-1]
		}
	}
	c.tidy(a[1], e)
	if !withCount {
		return out[0]
	}
	if out == nil {
		out = []any{}
	}
	return out
}

func cmdLRange(c *cmdCtx, a []string) any {
	start, err1 := intArg(a[2])
	stop, err2 := intArg(a[3])
	if err1 != nil || err2 != nil {
		return errNotInt
	}
	e, err := c.get(a[1], typeList)
	if err != nil {
		return err
	}
	out := []any{}
	if e == nil {
		return out
	}
	if i, j, ok := span(start, stop, len(e.list)); ok {
		for _, v := range e.list[i:j] {
			out = append(out, v)
		}
	}
	return out
}

func cmdLLen(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeList)
	if err != nil {
		return err
	}
	if e == nil {
		return int64(0)
	}
	return int64(len(e.list))
}

func listIndex(i int64, n int) (int, bool) {
	if i < 0 {
		i += int64(n)
	}
	return int(i), i >= 0 && i < int64(n)
}

func cmdLIndex(c *cmdCtx, a []string) any {
	i, ierr := intArg(a[2])
	if ierr != nil {
		return ierr
	}
	e, err := c.get(a[1], typeList)
	if err != nil {
		return err
	}
	if e == nil {
		return nil
	}
	if j, ok := listIndex(i, len(e.list)); ok {
		return e.list[j]
	}
	return nil
}

func cmdLSet(c *cmdCtx, a []string) any {
	i, ierr := intArg(a[2])
	if ierr != nil {
		return ierr
	}
	e, err := c.get(a[1], typeList)
	if err != nil {
		return err
	}
	if e == nil {
		return errNoKey
	}
	j, ok := listIndex(i, len(e.list))
	if !ok {
		return rerr("ERR index out of range")
	}
	e.list[j] = a[3]
	return status("OK")
}

func cmdLRem(c *cmdCtx, a []string) any {
	count, ierr := intArg(a[2])
	if ierr != nil {
		return ierr
	}
	e, err := c.get(a[1], typeList)
	if err != nil {
		return err
	}
	if e == nil {
		return int64(0)
	}
	var removed int64
	limit := count
	if limit < 0 {
		limit = -limit
	}
	keep := make([]string, 0, len(e.list))
	if count >= 0 {
		for _, v := range e.list {
			if v == a[3] && (count == 0 || removed < limit) {
				removed++
				continue
			}
			keep = append(keep, v)
		}
	} else {
		for i := len(e.list) - 1; i >= 0; i-- {
			if e.list[i] == a[3] && removed < limit {
				removed++
				continue
			}
			keep = append(keep, e.list[i])
		}
		slices.Reverse(keep)
	}
	e.list = keep
	c.tidy(a[1], e)
	return removed
}

func cmdLTrim(c *cmdCtx, a []string) any {
	start, err1 := intArg(a[2])
	stop, err2 := intArg(a[3])
	if err1 != nil || err2 != nil {
		return errNotInt
	}
	e, err := c.get(a[1], typeList)
	if err != nil {
		return err
	}
	if e == nil {
		return ok
	}
	if i, j, ok := span(start, stop, len(e.list)); ok {
		e.list = slices.Clone(e.list[i:j])
	} else {
		e.list = nil
	}
	c.tidy(a[1], e)
	return ok
}

func cmdLInsert(c *cmdCtx, a []string) any {
	where := strings.ToUpper(a[2])
	if where != "BEFORE" && where != "AFTER" {
		return errSyntax
	}
	e, err := c.get(a[1], typeList)
	if err != nil {
		return err
	}
	if e == nil {
		return int64(0)
	}
	i := slices.Index(e.list, a[3])
	if i < 0 {
		return int64(-1)
	}
	if where == "AFTER" {
		i++
	}
	e.list = slices.Insert(e.list, i, a[4])
	return int64(len(e.list))
}

func cmdLPos(c *cmdCtx, a []string) any {
	rank, count, maxlen, withCount := int64(1), int64(0), int64(0), false
	for i := 3; i < len(a); i += 2 {
		if i+1 >= len(a) {
			return errSyntax
		}
		n, ok := parseInt(a[i+1])
		if !ok {
			return errNotInt
		}
		switch strings.ToUpper(a[i]) {
		case "RANK":
			if n == 0 || n == math.MinInt64 {
				return rerr("ERR RANK can't be zero: use 1 to start from the first match, 2 from the second ... or use negative to start from the end of the list")
			}
			rank = n
		case "COUNT":
			if n < 0 {
				return rerr("ERR COUNT can't be negative")
			}
			count, withCount = n, true
		case "MAXLEN":
			if n < 0 {
				return rerr("ERR MAXLEN can't be negative")
			}
			maxlen = n
		default:
			return errSyntax
		}
	}
	e, err := c.get(a[1], typeList)
	if err != nil {
		return err
	}
	var found []any
	if e != nil {
		skip := rank - 1
		step, start := 1, 0
		if rank < 0 {
			skip, step, start = -rank-1, -1, len(e.list)-1
		}
		for i, seen := start, int64(0); i >= 0 && i < len(e.list); i += step {
			if maxlen > 0 && seen >= maxlen {
				break
			}
			seen++
			if e.list[i] != a[2] {
				continue
			}
			if skip > 0 {
				skip--
				continue
			}
			found = append(found, int64(i))
			if !withCount || (count > 0 && int64(len(found)) >= count) {
				break
			}
		}
	}
	if !withCount {
		if len(found) == 0 {
			return nil
		}
		return found[0]
	}
	if found == nil {
		return []any{}
	}
	return found
}

func cmdLMove(c *cmdCtx, a []string) any {
	from, to := "RIGHT", "LEFT"
	if strings.ToUpper(a[0]) == "LMOVE" {
		from, to = strings.ToUpper(a[3]), strings.ToUpper(a[4])
		if (from != "LEFT" && from != "RIGHT") || (to != "LEFT" && to != "RIGHT") {
			return errSyntax
		}
	}
	src, err := c.get(a[1], typeList)
	if err != nil {
		return err
	}
	if _, err := c.get(a[2], typeList); err != nil {
		return err
	}
	if src == nil {
		return nil
	}
	var v string
	if from == "LEFT" {
		v, src.list = src.list[0], src.list[1:]
	} else {
		v, src.list = src.list[len(src.list)-1], src.list[:len(src.list)-1]
	}
	c.tidy(a[1], src)
	dst, _ := c.create(a[2], typeList)
	if to == "LEFT" {
		dst.list = append([]string{v}, dst.list...)
	} else {
		dst.list = append(dst.list, v)
	}
	return v
}

func cmdSAdd(c *cmdCtx, a []string) any {
	e, err := c.create(a[1], typeSet)
	if err != nil {
		return err
	}
	var n int64
	for _, m := range a[2:] {
		if _, ok := e.set[m]; !ok {
			e.set[m] = struct{}{}
			n++
		}
	}
	return n
}

func cmdSRem(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeSet)
	if err != nil {
		return err
	}
	if e == nil {
		return int64(0)
	}
	var n int64
	for _, m := range a[2:] {
		if _, ok := e.set[m]; ok {
			delete(e.set, m)
			n++
		}
	}
	c.tidy(a[1], e)
	return n
}

func members(list []string) []any {
	out := make([]any, 0, len(list))
	for _, m := range list {
		out = append(out, m)
	}
	return out
}

func cmdSMembers(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeSet)
	if err != nil {
		return err
	}
	if e == nil {
		return []any{}
	}
	return members(e.sortedSet())
}

func cmdSIsMember(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeSet)
	if err != nil {
		return err
	}
	in := func(m string) int64 {
		if e == nil {
			return 0
		}
		_, ok := e.set[m]
		return b2i(ok)
	}
	if strings.ToUpper(a[0]) == "SISMEMBER" {
		return in(a[2])
	}
	out := []any{}
	for _, m := range a[2:] {
		out = append(out, in(m))
	}
	return out
}

func cmdSCard(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeSet)
	if err != nil {
		return err
	}
	if e == nil {
		return int64(0)
	}
	return int64(len(e.set))
}

func cmdSPop(c *cmdCtx, a []string) any {
	pop := strings.ToUpper(a[0]) == "SPOP"
	if len(a) > 3 {
		return arityError(a[0])
	}
	withCount := len(a) == 3
	var count int64 = 1
	if withCount {
		n, ok := parseInt(a[2])
		if !ok {
			return errNotInt
		}
		if pop && n < 0 {
			return rerr("ERR value is out of range, must be positive")
		}
		count = n
	}
	e, err := c.get(a[1], typeSet)
	if err != nil {
		return err
	}
	if e == nil {
		if withCount {
			return []any{}
		}
		return nil
	}
	sorted := e.sortedSet()
	var picked []string
	if count < 0 {
		for i := int64(0); i < -count; i++ {
			picked = append(picked, sorted[int(i)%len(sorted)])
		}
	} else {
		picked = sorted[:min(int(count), len(sorted))]
	}
	if pop {
		for _, m := range picked {
			delete(e.set, m)
		}
		c.tidy(a[1], e)
	}
	if !withCount {
		return picked[0]
	}
	return members(picked)
}

func cmdSetOp(c *cmdCtx, a []string) any {
	name := strings.ToUpper(a[0])
	store := strings.HasSuffix(name, "STORE")
	keys := a[1:]
	if store {
		keys = a[2:]
	}
	var sets []map[string]struct{}
	for _, k := range keys {
		e, err := c.get(k, typeSet)
		if err != nil {
			return err
		}
		if e == nil {
			sets = append(sets, map[string]struct{}{})
		} else {
			sets = append(sets, e.set)
		}
	}
	result := map[string]struct{}{}
	switch strings.TrimSuffix(name, "STORE") {
	case "SUNION":
		for _, s := range sets {
			for m := range s {
				result[m] = struct{}{}
			}
		}
	case "SINTER":
		for m := range sets[0] {
			in := true
			for _, s := range sets[1:] {
				if _, ok := s[m]; !ok {
					in = false
					break
				}
			}
			if in {
				result[m] = struct{}{}
			}
		}
	case "SDIFF":
		for m := range sets[0] {
			in := false
			for _, s := range sets[1:] {
				if _, ok := s[m]; ok {
					in = true
					break
				}
			}
			if !in {
				result[m] = struct{}{}
			}
		}
	}
	e := &entry{typ: typeSet, set: result}
	if store {
		delete(c.db.keys, a[1])
		if len(result) > 0 {
			c.db.keys[a[1]] = e
		}
		return int64(len(result))
	}
	return members(e.sortedSet())
}

func cmdSMove(c *cmdCtx, a []string) any {
	src, err := c.get(a[1], typeSet)
	if err != nil {
		return err
	}
	if _, err := c.get(a[2], typeSet); err != nil {
		return err
	}
	if src == nil {
		return int64(0)
	}
	if _, ok := src.set[a[3]]; !ok {
		return int64(0)
	}
	delete(src.set, a[3])
	c.tidy(a[1], src)
	dst, _ := c.create(a[2], typeSet)
	dst.set[a[3]] = struct{}{}
	return int64(1)
}

func cmdSScan(c *cmdCtx, a []string) any {
	cursor, match, count, _, err := scanArgs(a, 2, false)
	if err != nil {
		return err
	}
	e, terr := c.get(a[1], typeSet)
	if terr != nil {
		return terr
	}
	out := []any{}
	if e == nil {
		return []any{"0", out}
	}
	page, next := scanPage(e.sortedSet(), cursor, count)
	for _, m := range page {
		if match == "" || globMatch(match, m) {
			out = append(out, m)
		}
	}
	return []any{strconv.Itoa(next), out}
}

func cmdZAdd(c *cmdCtx, a []string) any {
	var nx, xx, gt, lt, ch, incr bool
	i := 2
options:
	for ; i < len(a); i++ {
		switch strings.ToUpper(a[i]) {
		case "NX":
			nx = true
		case "XX":
			xx = true
		case "GT":
			gt = true
		case "LT":
			lt = true
		case "CH":
			ch = true
		case "INCR":
			incr = true
		default:
			break options
		}
	}
	pairs := a[i:]
	if len(pairs) == 0 || len(pairs)%2 != 0 {
		return errSyntax
	}
	if nx && xx {
		return rerr("ERR XX and NX options at the same time are not compatible")
	}
	if (gt && nx) || (lt && nx) || (gt && lt) {
		return rerr("ERR GT, LT, and/or NX options at the same time are not compatible")
	}
	if incr && len(pairs) > 2 {
		return rerr("ERR INCR option supports a single increment-element pair")
	}
	scores := make([]float64, 0, len(pairs)/2)
	for j := 0; j < len(pairs); j += 2 {
		f, err := floatArg(pairs[j])
		if err != nil {
			return err
		}
		scores = append(scores, f)
	}
	e, err := c.get(a[1], typeZSet)
	if err != nil {
		return err
	}
	if e == nil && xx {
		if incr {
			return nil
		}
		return int64(0)
	}
	e, _ = c.create(a[1], typeZSet)
	var added, changed int64
	var result any
	for j := 0; j < len(pairs); j += 2 {
		m, score := pairs[j+1], scores[j/2]
		old, exists := e.zset[m]
		if (nx && exists) || (xx && !exists) {
			continue
		}
		if incr {
			if exists {
				score += old
			}
			if math.IsNaN(score) {
				c.tidy(a[1], e)
				return rerr("ERR resulting score is not a number (NaN)")
			}
		}
		if exists && ((gt && score <= old) || (lt && score >= old)) {
			continue
		}
		if !exists {
			added++
		} else if old != score {
			changed++
		}
		e.setScore(m, score)
		result = formatScore(score)
	}
	c.tidy(a[1], e)
	if incr {
		return result
	}
	if ch {
		return added + changed
	}
	return added
}

func cmdZIncrBy(c *cmdCtx, a []string) any {
	by, ferr := floatArg(a[2])
	if ferr != nil {
		return ferr
	}
	e, err := c.create(a[1], typeZSet)
	if err != nil {
		return err
	}
	score := e.zset[a[3]] + by
	if math.IsNaN(score) {
		c.tidy(a[1], e)
		return rerr("ERR resulting score is not a number (NaN)")
	}
	e.setScore(a[3], score)
	return formatScore(score)
}

func cmdZRem(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeZSet)
	if err != nil {
		return err
	}
	if e == nil {
		return int64(0)
	}
	var n int64
	for _, m := range a[2:] {
		if _, ok := e.zset[m]; ok {
			e.removeMember(m)
			n++
		}
	}
	c.tidy(a[1], e)
	return n
}

func cmdZScore(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeZSet)
	if err != nil {
		return err
	}
	if e == nil {
		return nil
	}
	if s, ok := e.zset[a[2]]; ok {
		return formatScore(s)
	}
	return nil
}

func cmdZMScore(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeZSet)
	if err != nil {
		return err
	}
	out := []any{}
	for _, m := range a[2:] {
		if e == nil {
			out = append(out, nil)
		} else if s, ok := e.zset[m]; ok {
			out = append(out, formatScore(s))
		} else {
			out = append(out, nil)
		}
	}
	return out
}

func cmdZCard(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeZSet)
	if err != nil {
		return err
	}
	if e == nil {
		return int64(0)
	}
	return int64(len(e.zset))
}

type scoreBound struct {
	v    float64
	excl bool
}

func parseScoreBound(s string) (scoreBound, bool) {
	excl := strings.HasPrefix(s, "(")
	if excl {
		s = s[1:]
	}
	f, ok := parseScore(s)
	return scoreBound{f, excl}, ok
}

func (b scoreBound) below(f float64) bool {
	if b.excl {
		return b.v < f
	}
	return b.v <= f
}

func (b scoreBound) above(f float64) bool {
	if b.excl {
		return b.v > f
	}
	return b.v >= f
}

type lexBound struct {
	v        string
	excl     bool
	min, max bool
}

func parseLexBound(s string) (lexBound, bool) {
	switch {
	case s == "-":
		return lexBound{min: true}, true
	case s == "+":
		return lexBound{max: true}, true
	case strings.HasPrefix(s, "["):
		return lexBound{v: s[1:]}, true
	case strings.HasPrefix(s, "("):
		return lexBound{v: s[1:], excl: true}, true
	}
	return lexBound{}, false
}

func (b lexBound) below(m string) bool {
	switch {
	case b.min:
		return true
	case b.max:
		return false
	case b.excl:
		return b.v < m
	}
	return b.v <= m
}

func (b lexBound) above(m string) bool {
	switch {
	case b.max:
		return true
	case b.min:
		return false
	case b.excl:
		return b.v > m
	}
	return b.v >= m
}

var (
	errScoreRange = rerr("ERR min or max is not a float")
	errLexRange   = rerr("ERR min or max not valid string range item")
)

func cmdZCount(c *cmdCtx, a []string) any {
	lex := strings.ToUpper(a[0]) == "ZLEXCOUNT"
	match, err := rangeFilter(lex, a[2], a[3])
	if err != nil {
		return err
	}
	e, terr := c.get(a[1], typeZSet)
	if terr != nil {
		return terr
	}
	if e == nil {
		return int64(0)
	}
	var n int64
	for _, m := range e.sortedZ() {
		if match(m) {
			n++
		}
	}
	return n
}

func rangeFilter(lex bool, lo, hi string) (func(zmember) bool, *redisError) {
	if lex {
		l, ok1 := parseLexBound(lo)
		h, ok2 := parseLexBound(hi)
		if !ok1 || !ok2 {
			return nil, errLexRange
		}
		return func(m zmember) bool { return l.below(m.member) && h.above(m.member) }, nil
	}
	l, ok1 := parseScoreBound(lo)
	h, ok2 := parseScoreBound(hi)
	if !ok1 || !ok2 {
		return nil, errScoreRange
	}
	return func(m zmember) bool { return l.below(m.score) && h.above(m.score) }, nil
}

func cmdZRank(c *cmdCtx, a []string) any {
	withScore := false
	if len(a) == 4 {
		if strings.ToUpper(a[3]) != "WITHSCORE" {
			return errSyntax
		}
		withScore = true
	} else if len(a) > 4 {
		return errSyntax
	}
	e, err := c.get(a[1], typeZSet)
	if err != nil {
		return err
	}
	if e == nil {
		return nil
	}
	score, exists := e.zset[a[2]]
	if !exists {
		return nil
	}
	sorted := e.sortedZ()
	i, _ := slices.BinarySearchFunc(sorted, zmember{a[2], score}, compareMembers)
	if strings.ToUpper(a[0]) == "ZREVRANK" {
		i = len(sorted) - 1 - i
	}
	if withScore {
		return []any{int64(i), formatScore(score)}
	}
	return int64(i)
}

func cmdZRange(c *cmdCtx, a []string) any {
	name := strings.ToUpper(a[0])
	by, rev := "", false
	switch name {
	case "ZREVRANGE":
		rev = true
	case "ZRANGEBYSCORE":
		by = "SCORE"
	case "ZREVRANGEBYSCORE":
		by, rev = "SCORE", true
	case "ZRANGEBYLEX":
		by = "LEX"
	case "ZREVRANGEBYLEX":
		by, rev = "LEX", true
	}
	lo, hi := a[2], a[3]
	withScores, limit := false, false
	var offset, count int64 = 0, -1
	for i := 4; i < len(a); i++ {
		switch o := strings.ToUpper(a[i]); {
		case o == "WITHSCORES" && name != "ZRANGEBYLEX" && name != "ZREVRANGEBYLEX":
			withScores = true
		case o == "LIMIT" && name != "ZREVRANGE":
			if i+2 >= len(a) {
				return errSyntax
			}
			off, ok1 := parseInt(a[i+1])
			cnt, ok2 := parseInt(a[i+2])
			if !ok1 || !ok2 {
				return errNotInt
			}
			offset, count, limit = off, cnt, true
			i += 2
		case name == "ZRANGE" && (o == "BYSCORE" || o == "BYLEX"):
			by = strings.TrimPrefix(o, "BY")
		case name == "ZRANGE" && o == "REV":
			rev = true
		default:
			return errSyntax
		}
	}
	if name == "ZRANGE" {
		if limit && by == "" {
			return rerr("ERR syntax error, LIMIT is only supported in combination with either BYSCORE or BYLEX")
		}
		if withScores && by == "LEX" {
			return rerr("ERR syntax error, WITHSCORES not supported in combination with BYLEX")
		}
	}
	if rev && by != "" {
		lo, hi = hi, lo
	}
	var match func(zmember) bool
	var start, stop int64
	if by == "" {
		var err1, err2 *redisError
		start, err1 = intArg(lo)
		stop, err2 = intArg(hi)
		if err1 != nil || err2 != nil {
			return errNotInt
		}
	} else {
		var err *redisError
		if match, err = rangeFilter(by == "LEX", lo, hi); err != nil {
			return err
		}
	}
	e, terr := c.get(a[1], typeZSet)
	if terr != nil {
		return terr
	}
	out := []any{}
	if e == nil {
		return out
	}
	sorted := e.sortedZ()
	if by == "" {
		i, j, ok := span(start, stop, len(sorted))
		if !ok {
			return out
		}
		if rev {
			i, j = len(sorted)-j, len(sorted)-i
		}
		sorted = sorted[i:j]
	}
	if offset < 0 {
		return out
	}
	for i := range sorted {
		if count == 0 {
			break
		}
		if rev {
			i = len(sorted) - 1 - i
		}
		m := sorted[i]
		if match != nil && !match(m) {
			continue
		}
		if offset > 0 {
			offset--
			continue
		}
		out = append(out, m.member)
		if withScores {
			out = append(out, formatScore(m.score))
		}
		if count > 0 {
			count--
		}
	}
	return out
}

func cmdZRemRange(c *cmdCtx, a []string) any {
	name := strings.ToUpper(a[0])
	var match func(int, zmember) bool
	if name == "ZREMRANGEBYRANK" {
		start, err1 := intArg(a[2])
		stop, err2 := intArg(a[3])
		if err1 != nil || err2 != nil {
			return errNotInt
		}
		match = func(i int, _ zmember) bool { return false }
		e, err := c.get(a[1], typeZSet)
		if err != nil {
			return err
		}
		if e == nil {
			return int64(0)
		}
		if lo, hi, ok := span(start, stop, len(e.zset)); ok {
			match = func(i int, _ zmember) bool { return i >= lo && i < hi }
		}
	} else {
		f, err := rangeFilter(name == "ZREMRANGEBYLEX", a[2], a[3])
		if err != nil {
			return err
		}
		match = func(_ int, m zmember) bool { return f(m) }
	}
	e, err := c.get(a[1], typeZSet)
	if err != nil {
		return err
	}
	if e == nil {
		return int64(0)
	}
	var n int64
	for i, m := range e.sortedZ() {
		if match(i, m) {
			e.removeMember(m.member)
			n++
		}
	}
	c.tidy(a[1], e)
	return n
}

func cmdZPop(c *cmdCtx, a []string) any {
	if len(a) > 3 {
		return errSyntax
	}
	count := int64(1)
	if len(a) == 3 {
		n, ok := parseInt(a[2])
		if !ok || n < 0 {
			return rerr("ERR value is out of range, must be positive")
		}
		count = n
	}
	e, err := c.get(a[1], typeZSet)
	if err != nil {
		return err
	}
	out := []any{}
	if e == nil {
		return out
	}
	sorted := e.sortedZ()
	rev := strings.ToUpper(a[0]) == "ZPOPMAX"
	for i := 0; int64(i) < count && i < len(sorted); i++ {
		m := sorted[i]
		if rev {
			m = sorted[len(sorted)-1-i]
		}
		e.removeMember(m.member)
		out = append(out, m.member, formatScore(m.score))
	}
	c.tidy(a[1], e)
	return out
}

func cmdZScan(c *cmdCtx, a []string) any {
	cursor, match, count, _, err := scanArgs(a, 2, false)
	if err != nil {
		return err
	}
	e, terr := c.get(a[1], typeZSet)
	if terr != nil {
		return terr
	}
	out := []any{}
	if e == nil {
		return []any{"0", out}
	}
	sorted := e.sortedZ()
	names := make([]string, len(sorted))
	for i, m := range sorted {
		names[i] = m.member
	}
	page, next := scanPage(names, cursor, count)
	for _, m := range page {
		if match == "" || globMatch(match, m) {
			out = append(out, m, formatScore(e.zset[m]))
		}
	}
	return []any{strconv.Itoa(next), out}
}
