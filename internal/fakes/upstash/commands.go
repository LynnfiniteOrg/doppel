package upstash

import (
	"math"
	"strconv"
	"strings"
)

type status string

type redisError struct{ msg string }

func (e *redisError) Error() string { return e.msg }

func rerr(msg string) *redisError { return &redisError{msg} }

var (
	errWrongType = rerr("WRONGTYPE Operation against a key holding the wrong kind of value")
	errSyntax    = rerr("ERR syntax error")
	errNotInt    = rerr("ERR value is not an integer or out of range")
	errNotFloat  = rerr("ERR value is not a valid float")
	errOverflow  = rerr("ERR increment or decrement would overflow")
	errNoKey     = rerr("ERR no such key")
	ok           = status("OK")
)

func arityError(name string) *redisError {
	return rerr("ERR wrong number of arguments for '" + strings.ToLower(name) + "' command")
}

func unknownCommand(args []string) *redisError {
	var b strings.Builder
	b.WriteString("ERR unknown command '" + args[0] + "', with args beginning with: ")
	for i, a := range args[1:] {
		if i == 20 {
			break
		}
		if len(a) > 128 {
			a = a[:128]
		}
		b.WriteString("'" + a + "' ")
	}
	return rerr(b.String())
}

type command struct {
	arity int
	write bool
	run   func(c *cmdCtx, args []string) any
}

type cmdCtx struct {
	f      *Fake
	db     *database
	now    int64
	script string
}

func (c *cmdCtx) exec(args []string) any {
	if len(args) == 0 {
		return rerr("ERR empty command")
	}
	cmd, ok := commands[strings.ToUpper(args[0])]
	if !ok {
		return unknownCommand(args)
	}
	if (cmd.arity > 0 && len(args) != cmd.arity) || (cmd.arity < 0 && len(args) < -cmd.arity) {
		return arityError(args[0])
	}
	return cmd.run(c, args)
}

func check(args []string) *redisError {
	if len(args) == 0 {
		return rerr("ERR empty command")
	}
	cmd, ok := commands[strings.ToUpper(args[0])]
	if !ok {
		return unknownCommand(args)
	}
	if (cmd.arity > 0 && len(args) != cmd.arity) || (cmd.arity < 0 && len(args) < -cmd.arity) {
		return arityError(args[0])
	}
	return nil
}

func (c *cmdCtx) get(key, typ string) (*entry, *redisError) {
	e := c.db.lookup(key, c.now)
	if e == nil {
		return nil, nil
	}
	if e.typ != typ {
		return nil, errWrongType
	}
	return e, nil
}

func (c *cmdCtx) create(key, typ string) (*entry, *redisError) {
	e, err := c.get(key, typ)
	if err != nil || e != nil {
		return e, err
	}
	e = &entry{typ: typ}
	switch typ {
	case typeHash:
		e.hash = newHash()
	case typeSet:
		e.set = map[string]struct{}{}
	case typeZSet:
		e.zset = map[string]float64{}
	}
	c.db.keys[key] = e
	return e, nil
}

func (c *cmdCtx) tidy(key string, e *entry) {
	if e != nil && e.empty() {
		delete(c.db.keys, key)
	}
}

func parseInt(s string) (int64, bool) {
	if s == "" || len(s) > 20 {
		return 0, false
	}
	if s == "0" {
		return 0, true
	}
	p := s
	if p[0] == '-' {
		p = p[1:]
	}
	if p == "" || p[0] < '1' || p[0] > '9' {
		return 0, false
	}
	for _, ch := range p {
		if ch < '0' || ch > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

func intArg(s string) (int64, *redisError) {
	n, ok := parseInt(s)
	if !ok {
		return 0, errNotInt
	}
	return n, nil
}

func floatArg(s string) (float64, *redisError) {
	f, ok := parseScore(s)
	if !ok {
		return 0, errNotFloat
	}
	return f, nil
}

func formatIncrFloat(f float64) string {
	r, _ := strconv.ParseFloat(strconv.FormatFloat(f, 'g', 15, 64), 64)
	return strconv.FormatFloat(r, 'f', -1, 64)
}

func b2i(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

var commands map[string]command

func init() {
	commands = map[string]command{
		"GET":         {2, false, cmdGet},
		"SET":         {-3, true, cmdSet},
		"SETNX":       {3, true, cmdSetNX},
		"SETEX":       {4, true, cmdSetEX},
		"PSETEX":      {4, true, cmdSetEX},
		"GETSET":      {3, false, cmdGetSet},
		"MGET":        {-2, false, cmdMGet},
		"MSET":        {-3, true, cmdMSet},
		"MSETNX":      {-3, true, cmdMSet},
		"INCR":        {2, true, cmdIncr},
		"DECR":        {2, true, cmdIncr},
		"INCRBY":      {3, true, cmdIncr},
		"DECRBY":      {3, true, cmdIncr},
		"INCRBYFLOAT": {3, true, cmdIncrByFloat},
		"APPEND":      {3, true, cmdAppend},
		"STRLEN":      {2, false, cmdStrlen},
		"GETRANGE":    {4, false, cmdGetRange},
		"SETRANGE":    {4, true, cmdSetRange},
		"GETDEL":      {2, false, cmdGetDel},
		"GETEX":       {-2, false, cmdGetEx},
		"DEL":         {-2, true, cmdDel},
		"UNLINK":      {-2, true, cmdDel},
		"EXISTS":      {-2, false, cmdExists},
		"TOUCH":       {-2, false, cmdExists},
		"EXPIRE":      {-3, true, cmdExpire},
		"PEXPIRE":     {-3, true, cmdExpire},
		"EXPIREAT":    {-3, true, cmdExpire},
		"PEXPIREAT":   {-3, true, cmdExpire},
		"TTL":         {2, false, cmdTTL},
		"PTTL":        {2, false, cmdTTL},
		"EXPIRETIME":  {2, false, cmdTTL},
		"PEXPIRETIME": {2, false, cmdTTL},
		"PERSIST":     {2, true, cmdPersist},
		"TYPE":        {2, false, cmdType},
		"KEYS":        {2, false, cmdKeys},
		"SCAN":        {-2, false, cmdScan},
		"RENAME":      {3, true, cmdRename},
		"RENAMENX":    {3, true, cmdRename},
		"DBSIZE":      {1, false, cmdDBSize},
		"FLUSHDB":     {-1, true, cmdFlush},
		"FLUSHALL":    {-1, true, cmdFlush},
		"PING":        {-1, false, cmdPing},
		"ECHO":        {2, false, func(c *cmdCtx, a []string) any { return a[1] }},
		"TIME":        {1, false, cmdTime},
		"EVAL":        {-3, false, cmdEval},
		"EVAL_RO":     {-3, false, cmdEval},
		"EVALSHA":     {-3, false, cmdEval},
		"EVALSHA_RO":  {-3, false, cmdEval},
		"SCRIPT":      {-2, false, cmdScript},
	}
	for name, cmd := range collectionCommands {
		commands[name] = cmd
	}
}

func cmdGet(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeString)
	if err != nil {
		return err
	}
	if e == nil {
		return nil
	}
	return e.str
}

func (c *cmdCtx) expiry(opt, value, cmd string) (int64, *redisError) {
	n, ok := parseInt(value)
	if !ok {
		return 0, errNotInt
	}
	bad := rerr("ERR invalid expire time in '" + cmd + "' command")
	if n <= 0 {
		return 0, bad
	}
	var at int64
	switch opt {
	case "EX":
		if n > math.MaxInt64/1000-c.now/1000 {
			return 0, bad
		}
		at = c.now + n*1000
	case "PX":
		if n > math.MaxInt64-c.now {
			return 0, bad
		}
		at = c.now + n
	case "EXAT":
		if n > math.MaxInt64/1000 {
			return 0, bad
		}
		at = n * 1000
	case "PXAT":
		at = n
	}
	return at, nil
}

func cmdSet(c *cmdCtx, a []string) any {
	key, value := a[1], a[2]
	var nx, xx, get, keepTTL bool
	var expOpt string
	var expireAt int64
	for i := 3; i < len(a); i++ {
		opt := strings.ToUpper(a[i])
		switch opt {
		case "NX":
			if xx {
				return errSyntax
			}
			nx = true
		case "XX":
			if nx {
				return errSyntax
			}
			xx = true
		case "GET":
			get = true
		case "KEEPTTL":
			if expOpt != "" {
				return errSyntax
			}
			keepTTL = true
		case "EX", "PX", "EXAT", "PXAT":
			if expOpt != "" || keepTTL || i+1 >= len(a) {
				return errSyntax
			}
			at, err := c.expiry(opt, a[i+1], "set")
			if err != nil {
				return err
			}
			expOpt, expireAt = opt, at
			i++
		default:
			return errSyntax
		}
	}
	old := c.db.lookup(key, c.now)
	if get && old != nil && old.typ != typeString {
		return errWrongType
	}
	var previous any
	if get && old != nil {
		previous = old.str
	}
	if (nx && old != nil) || (xx && old == nil) {
		if get {
			return previous
		}
		return nil
	}
	e := &entry{typ: typeString, str: value, expireAt: expireAt}
	if keepTTL && old != nil {
		e.expireAt = old.expireAt
	}
	c.db.keys[key] = e
	if get {
		return previous
	}
	return ok
}

func cmdSetNX(c *cmdCtx, a []string) any {
	if c.db.lookup(a[1], c.now) != nil {
		return int64(0)
	}
	c.db.keys[a[1]] = &entry{typ: typeString, str: a[2]}
	return int64(1)
}

func cmdSetEX(c *cmdCtx, a []string) any {
	opt := "EX"
	if strings.ToUpper(a[0]) == "PSETEX" {
		opt = "PX"
	}
	at, err := c.expiry(opt, a[2], strings.ToLower(a[0]))
	if err != nil {
		return err
	}
	c.db.keys[a[1]] = &entry{typ: typeString, str: a[3], expireAt: at}
	return ok
}

func cmdGetSet(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeString)
	if err != nil {
		return err
	}
	c.db.keys[a[1]] = &entry{typ: typeString, str: a[2]}
	if e == nil {
		return nil
	}
	return e.str
}

func cmdMGet(c *cmdCtx, a []string) any {
	out := make([]any, 0, len(a)-1)
	for _, k := range a[1:] {
		e := c.db.lookup(k, c.now)
		if e == nil || e.typ != typeString {
			out = append(out, nil)
		} else {
			out = append(out, e.str)
		}
	}
	return out
}

func cmdMSet(c *cmdCtx, a []string) any {
	if len(a)%2 == 0 {
		return arityError(a[0])
	}
	if strings.ToUpper(a[0]) == "MSETNX" {
		for i := 1; i < len(a); i += 2 {
			if c.db.lookup(a[i], c.now) != nil {
				return int64(0)
			}
		}
	}
	for i := 1; i < len(a); i += 2 {
		c.db.keys[a[i]] = &entry{typ: typeString, str: a[i+1]}
	}
	if strings.ToUpper(a[0]) == "MSETNX" {
		return int64(1)
	}
	return ok
}

func cmdIncr(c *cmdCtx, a []string) any {
	by := int64(1)
	switch strings.ToUpper(a[0]) {
	case "DECR":
		by = -1
	case "INCRBY", "DECRBY":
		n, err := intArg(a[2])
		if err != nil {
			return err
		}
		by = n
		if strings.ToUpper(a[0]) == "DECRBY" {
			if n == math.MinInt64 {
				return rerr("ERR decrement would overflow")
			}
			by = -n
		}
	}
	e, err := c.get(a[1], typeString)
	if err != nil {
		return err
	}
	var cur int64
	if e != nil {
		n, ok := parseInt(e.str)
		if !ok {
			return errNotInt
		}
		cur = n
	}
	if (by > 0 && cur > math.MaxInt64-by) || (by < 0 && cur < math.MinInt64-by) {
		return errOverflow
	}
	cur += by
	if e == nil {
		e = &entry{typ: typeString}
		c.db.keys[a[1]] = e
	}
	e.str = strconv.FormatInt(cur, 10)
	return cur
}

func cmdIncrByFloat(c *cmdCtx, a []string) any {
	by, ferr := floatArg(a[2])
	if ferr != nil {
		return ferr
	}
	e, err := c.get(a[1], typeString)
	if err != nil {
		return err
	}
	var cur float64
	if e != nil {
		f, ok := parseScore(e.str)
		if !ok {
			return errNotFloat
		}
		cur = f
	}
	cur += by
	if math.IsNaN(cur) || math.IsInf(cur, 0) {
		return rerr("ERR increment would produce NaN or Infinity")
	}
	if e == nil {
		e = &entry{typ: typeString}
		c.db.keys[a[1]] = e
	}
	e.str = formatIncrFloat(cur)
	return e.str
}

func cmdAppend(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeString)
	if err != nil {
		return err
	}
	if e == nil {
		e = &entry{typ: typeString}
		c.db.keys[a[1]] = e
	}
	e.str += a[2]
	return int64(len(e.str))
}

func cmdStrlen(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeString)
	if err != nil {
		return err
	}
	if e == nil {
		return int64(0)
	}
	return int64(len(e.str))
}

func span(start, stop int64, n int) (int, int, bool) {
	l := int64(n)
	if start < 0 {
		start += l
	}
	if stop < 0 {
		stop += l
	}
	if start < 0 {
		start = 0
	}
	if start > stop || start >= l {
		return 0, 0, false
	}
	if stop >= l {
		stop = l - 1
	}
	return int(start), int(stop) + 1, true
}

func cmdGetRange(c *cmdCtx, a []string) any {
	start, err1 := intArg(a[2])
	stop, err2 := intArg(a[3])
	if err1 != nil || err2 != nil {
		return errNotInt
	}
	e, err := c.get(a[1], typeString)
	if err != nil {
		return err
	}
	if e == nil {
		return ""
	}
	if start < 0 && stop < 0 && start > stop {
		return ""
	}
	i, j, ok := span(start, stop, len(e.str))
	if !ok {
		return ""
	}
	return e.str[i:j]
}

func cmdSetRange(c *cmdCtx, a []string) any {
	off, ierr := intArg(a[2])
	if ierr != nil {
		return ierr
	}
	if off < 0 {
		return rerr("ERR offset is out of range")
	}
	if off+int64(len(a[3])) > 512<<20 {
		return rerr("ERR string exceeds maximum allowed size (proto-max-bulk-len)")
	}
	e, err := c.get(a[1], typeString)
	if err != nil {
		return err
	}
	if e == nil {
		if a[3] == "" {
			return int64(0)
		}
		e = &entry{typ: typeString}
		c.db.keys[a[1]] = e
	}
	if a[3] == "" {
		return int64(len(e.str))
	}
	b := []byte(e.str)
	if need := int(off) + len(a[3]); need > len(b) {
		b = append(b, make([]byte, need-len(b))...)
	}
	copy(b[off:], a[3])
	e.str = string(b)
	return int64(len(b))
}

func cmdGetDel(c *cmdCtx, a []string) any {
	e, err := c.get(a[1], typeString)
	if err != nil {
		return err
	}
	if e == nil {
		return nil
	}
	delete(c.db.keys, a[1])
	return e.str
}

func cmdGetEx(c *cmdCtx, a []string) any {
	var expOpt string
	var at int64
	persist := false
	for i := 2; i < len(a); i++ {
		opt := strings.ToUpper(a[i])
		switch opt {
		case "PERSIST":
			if expOpt != "" {
				return errSyntax
			}
			persist = true
		case "EX", "PX", "EXAT", "PXAT":
			if expOpt != "" || persist || i+1 >= len(a) {
				return errSyntax
			}
			t, err := c.expiry(opt, a[i+1], "getex")
			if err != nil {
				return err
			}
			expOpt, at = opt, t
			i++
		default:
			return errSyntax
		}
	}
	e, err := c.get(a[1], typeString)
	if err != nil {
		return err
	}
	if e == nil {
		return nil
	}
	v := e.str
	switch {
	case persist:
		e.expireAt = 0
	case expOpt != "":
		if at <= c.now {
			delete(c.db.keys, a[1])
		} else {
			e.expireAt = at
		}
	}
	return v
}

func cmdDel(c *cmdCtx, a []string) any {
	var n int64
	for _, k := range a[1:] {
		if c.db.lookup(k, c.now) != nil {
			delete(c.db.keys, k)
			n++
		}
	}
	return n
}

func cmdExists(c *cmdCtx, a []string) any {
	var n int64
	for _, k := range a[1:] {
		if c.db.lookup(k, c.now) != nil {
			n++
		}
	}
	return n
}

func cmdExpire(c *cmdCtx, a []string) any {
	name := strings.ToUpper(a[0])
	n, ierr := intArg(a[2])
	if ierr != nil {
		return ierr
	}
	var nx, xx, gt, lt bool
	for _, o := range a[3:] {
		switch strings.ToUpper(o) {
		case "NX":
			nx = true
		case "XX":
			xx = true
		case "GT":
			gt = true
		case "LT":
			lt = true
		default:
			return rerr("ERR Unsupported option " + o)
		}
	}
	if nx && (xx || gt || lt) {
		return rerr("ERR NX and XX, GT or LT options at the same time are not compatible")
	}
	if gt && lt {
		return rerr("ERR GT and LT options at the same time are not compatible")
	}
	bad := rerr("ERR invalid expire time in '" + strings.ToLower(a[0]) + "' command")
	var at int64
	switch name {
	case "EXPIRE":
		if n > math.MaxInt64/1000 || n < math.MinInt64/1000 {
			return bad
		}
		at = c.now + n*1000
	case "PEXPIRE":
		if (n > 0 && c.now > math.MaxInt64-n) || n < math.MinInt64+c.now {
			return bad
		}
		at = c.now + n
	case "EXPIREAT":
		if n > math.MaxInt64/1000 || n < math.MinInt64/1000 {
			return bad
		}
		at = n * 1000
	case "PEXPIREAT":
		at = n
	}
	e := c.db.lookup(a[1], c.now)
	if e == nil {
		return int64(0)
	}
	switch {
	case nx && e.expireAt != 0, xx && e.expireAt == 0:
		return int64(0)
	case gt && (e.expireAt == 0 || at <= e.expireAt):
		return int64(0)
	case lt && e.expireAt != 0 && at >= e.expireAt:
		return int64(0)
	}
	if at <= c.now {
		delete(c.db.keys, a[1])
		return int64(1)
	}
	e.expireAt = at
	return int64(1)
}

func cmdTTL(c *cmdCtx, a []string) any {
	e := c.db.lookup(a[1], c.now)
	if e == nil {
		return int64(-2)
	}
	if e.expireAt == 0 {
		return int64(-1)
	}
	switch strings.ToUpper(a[0]) {
	case "TTL":
		return (e.expireAt - c.now + 500) / 1000
	case "PTTL":
		return e.expireAt - c.now
	case "EXPIRETIME":
		return e.expireAt / 1000
	}
	return e.expireAt
}

func cmdPersist(c *cmdCtx, a []string) any {
	e := c.db.lookup(a[1], c.now)
	if e == nil || e.expireAt == 0 {
		return int64(0)
	}
	e.expireAt = 0
	return int64(1)
}

func cmdType(c *cmdCtx, a []string) any {
	e := c.db.lookup(a[1], c.now)
	if e == nil {
		return status("none")
	}
	return status(e.typ)
}

func cmdKeys(c *cmdCtx, a []string) any {
	out := []any{}
	for _, k := range c.db.sortedKeys(c.now) {
		if globMatch(a[1], k) {
			out = append(out, k)
		}
	}
	return out
}

func scanArgs(a []string, cursorAt int, withType bool) (cursor int, match string, count int, typ string, err *redisError) {
	cur, ok := parseInt(a[cursorAt])
	if !ok || cur < 0 {
		return 0, "", 0, "", rerr("ERR invalid cursor")
	}
	count = 10
	for i := cursorAt + 1; i < len(a); i += 2 {
		if i+1 >= len(a) {
			return 0, "", 0, "", errSyntax
		}
		switch strings.ToUpper(a[i]) {
		case "MATCH":
			match = a[i+1]
		case "COUNT":
			n, ok := parseInt(a[i+1])
			if !ok {
				return 0, "", 0, "", errNotInt
			}
			if n < 1 {
				return 0, "", 0, "", errSyntax
			}
			count = int(min(n, 1<<20))
		case "TYPE":
			if !withType {
				return 0, "", 0, "", errSyntax
			}
			typ = strings.ToLower(a[i+1])
		default:
			return 0, "", 0, "", errSyntax
		}
	}
	return int(min(cur, 1<<40)), match, count, typ, nil
}

func scanPage(items []string, cursor, count int) ([]string, int) {
	if cursor >= len(items) {
		return nil, 0
	}
	end := min(cursor+count, len(items))
	next := end
	if end == len(items) {
		next = 0
	}
	return items[cursor:end], next
}

func cmdScan(c *cmdCtx, a []string) any {
	cursor, match, count, typ, err := scanArgs(a, 1, true)
	if err != nil {
		return err
	}
	page, next := scanPage(c.db.sortedKeys(c.now), cursor, count)
	out := []any{}
	for _, k := range page {
		if match != "" && !globMatch(match, k) {
			continue
		}
		if typ != "" && c.db.keys[k].typ != typ {
			continue
		}
		out = append(out, k)
	}
	return []any{strconv.Itoa(next), out}
}

func cmdRename(c *cmdCtx, a []string) any {
	e := c.db.lookup(a[1], c.now)
	if e == nil {
		return errNoKey
	}
	if strings.ToUpper(a[0]) == "RENAMENX" {
		if c.db.lookup(a[2], c.now) != nil {
			return int64(0)
		}
		delete(c.db.keys, a[1])
		c.db.keys[a[2]] = e
		return int64(1)
	}
	delete(c.db.keys, a[1])
	c.db.keys[a[2]] = e
	return ok
}

func cmdDBSize(c *cmdCtx, a []string) any { return int64(len(c.db.sortedKeys(c.now))) }

func cmdFlush(c *cmdCtx, a []string) any {
	if len(a) > 2 || (len(a) == 2 && strings.ToUpper(a[1]) != "ASYNC" && strings.ToUpper(a[1]) != "SYNC") {
		return errSyntax
	}
	clear(c.db.keys)
	return ok
}

func cmdPing(c *cmdCtx, a []string) any {
	switch len(a) {
	case 1:
		return status("PONG")
	case 2:
		return a[1]
	}
	return arityError(a[0])
}

func cmdTime(c *cmdCtx, a []string) any {
	return []any{strconv.FormatInt(c.now/1000, 10), strconv.FormatInt((c.now%1000)*1000, 10)}
}

func globMatch(pattern, s string) bool {
	p := pattern
	for len(p) > 0 {
		switch p[0] {
		case '*':
			for len(p) > 1 && p[1] == '*' {
				p = p[1:]
			}
			if len(p) == 1 {
				return true
			}
			for i := 0; i <= len(s); i++ {
				if globMatch(p[1:], s[i:]) {
					return true
				}
			}
			return false
		case '?':
			if s == "" {
				return false
			}
			s = s[1:]
			p = p[1:]
		case '[':
			if s == "" {
				return false
			}
			p = p[1:]
			not := len(p) > 0 && p[0] == '^'
			if not {
				p = p[1:]
			}
			match := false
			for len(p) > 0 && p[0] != ']' {
				switch {
				case p[0] == '\\' && len(p) >= 2:
					p = p[1:]
					if p[0] == s[0] {
						match = true
					}
				case len(p) >= 3 && p[1] == '-':
					lo, hi := p[0], p[2]
					if lo > hi {
						lo, hi = hi, lo
					}
					if s[0] >= lo && s[0] <= hi {
						match = true
					}
					p = p[2:]
				case p[0] == s[0]:
					match = true
				}
				p = p[1:]
			}
			if len(p) > 0 {
				p = p[1:]
			}
			if not {
				match = !match
			}
			if !match {
				return false
			}
			s = s[1:]
		case '\\':
			if len(p) >= 2 {
				p = p[1:]
			}
			fallthrough
		default:
			if s == "" || p[0] != s[0] {
				return false
			}
			s = s[1:]
			p = p[1:]
		}
	}
	return s == ""
}
