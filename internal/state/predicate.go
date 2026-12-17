package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

var ErrInvalidPredicate = errors.New("invalid SQL predicate")

type SQLDialect int

const (
	DialectSQLite SQLDialect = iota
	DialectPostgres
)

func StartsWithPredicateSQL(query string) bool {
	for _, dialect := range []SQLDialect{DialectSQLite, DialectPostgres} {
		q, err := skipLeadingSQLNoise(query, dialect)
		if err == nil && (hasLeadingSQLKeyword(q, "SELECT") || hasLeadingSQLKeyword(q, "WITH")) {
			return true
		}
	}
	return false
}

func ValidatePredicateSQL(query string) error {
	sqliteErr := ValidatePredicateSQLFor(query, DialectSQLite)
	if sqliteErr == nil {
		return nil
	}
	if ValidatePredicateSQLFor(query, DialectPostgres) == nil {
		return nil
	}
	return sqliteErr
}

func ValidatePredicateSQLFor(query string, dialect SQLDialect) error {
	rest, err := skipLeadingSQLNoise(query, dialect)
	if err != nil {
		return err
	}
	if rest == "" {
		return fmt.Errorf("%w: query is empty", ErrInvalidPredicate)
	}
	if !hasLeadingSQLKeyword(rest, "SELECT") && !hasLeadingSQLKeyword(rest, "WITH") {
		return fmt.Errorf("%w: predicate must start with SELECT or WITH", ErrInvalidPredicate)
	}
	semi := false
	for i := 0; i < len(rest); {
		n, isSemi, err := nextSQLToken(rest[i:], dialect)
		if err != nil {
			return err
		}
		if n == 0 {
			break
		}
		if isSemi {
			if semi {
				return fmt.Errorf("%w: multiple SQL statements are not allowed", ErrInvalidPredicate)
			}
			semi = true
		} else if semi {
			return fmt.Errorf("%w: multiple SQL statements are not allowed", ErrInvalidPredicate)
		}
		i += n
	}
	return nil
}

func skipLeadingSQLNoise(s string, dialect SQLDialect) (string, error) {
	i := 0
	for i < len(s) {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v' {
			i++
			continue
		}
		if c == '-' && i+1 < len(s) && s[i+1] == '-' {
			n, ok := lineCommentAdvance(s[i:], dialect)
			if !ok {
				return "", nil
			}
			i += n
			continue
		}
		if c == '/' && i+1 < len(s) && s[i+1] == '*' {
			n, err := scanBlockComment(s[i:], dialect == DialectPostgres)
			if err != nil {
				return "", err
			}
			i += n
			continue
		}
		break
	}
	return s[i:], nil
}

func nextSQLToken(s string, dialect SQLDialect) (advance int, isSemi bool, err error) {
	c := s[0]
	switch {
	case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
		return 1, false, nil
	case c == ';':
		tail, err := skipLeadingSQLNoise(s[1:], dialect)
		if err != nil {
			return 0, false, err
		}
		return len(s) - len(tail), true, nil
	case c == '-' && len(s) > 1 && s[1] == '-':
		n, _ := lineCommentAdvance(s, dialect)
		return n, false, nil
	case c == '/' && len(s) > 1 && s[1] == '*':
		n, err := scanBlockComment(s, dialect == DialectPostgres)
		return n, false, err
	case c == '\'', c == '"':
		n, err := scanQuoted(s, c)
		return n, false, err
	case c == '`' && dialect == DialectSQLite:
		n, err := scanQuoted(s, c)
		return n, false, err
	case c == '[' && dialect == DialectSQLite:
		n, err := scanBracketIdent(s)
		return n, false, err
	case c == '$' && dialect == DialectPostgres:
		if tag, ok := scanDollarTag(s); ok {
			end := strings.Index(s[len(tag):], tag)
			if end < 0 {
				return 0, false, fmt.Errorf("%w: unterminated dollar-quoted string", ErrInvalidPredicate)
			}
			return len(tag) + end + len(tag), false, nil
		}
	}
	if isSQLIdentChar(c) {
		i := 1
		for i < len(s) && isSQLIdentChar(s[i]) {
			i++
		}
		if dialect == DialectPostgres && i == 1 && (s[0] == 'E' || s[0] == 'e') && i < len(s) && s[i] == '\'' {
			n, err := scanEscapeQuoted(s[i:])
			if err != nil {
				return 0, false, err
			}
			return 1 + n, false, nil
		}
		return i, false, nil
	}
	return 1, false, nil
}

func lineCommentAdvance(s string, dialect SQLDialect) (int, bool) {
	nl := -1
	if dialect == DialectPostgres {
		nl = strings.IndexAny(s[2:], "\n\r")
	} else {
		nl = strings.IndexByte(s[2:], '\n')
	}
	if nl < 0 {
		return len(s), false
	}
	return 2 + nl + 1, true
}

func scanBlockComment(s string, nested bool) (int, error) {
	depth := 1
	for i := 2; i < len(s); {
		if nested && s[i] == '/' && i+1 < len(s) && s[i+1] == '*' {
			depth++
			i += 2
			continue
		}
		if s[i] == '*' && i+1 < len(s) && s[i+1] == '/' {
			depth--
			i += 2
			if depth == 0 {
				return i, nil
			}
			continue
		}
		i++
	}
	return 0, fmt.Errorf("%w: unterminated block comment", ErrInvalidPredicate)
}

func scanBracketIdent(s string) (int, error) {
	end := strings.IndexByte(s[1:], ']')
	if end < 0 {
		return 0, fmt.Errorf("%w: unterminated bracketed identifier", ErrInvalidPredicate)
	}
	return 1 + end + 1, nil
}

func scanQuoted(s string, quote byte) (int, error) {
	for i := 1; i < len(s); i++ {
		if s[i] == quote {
			if i+1 < len(s) && s[i+1] == quote {
				i++
				continue
			}
			return i + 1, nil
		}
	}
	return 0, fmt.Errorf("%w: unterminated quoted token", ErrInvalidPredicate)
}

func scanEscapeQuoted(s string) (int, error) {
	for i := 1; i < len(s); i++ {
		if s[i] == '\\' {
			if i+1 >= len(s) {
				return 0, fmt.Errorf("%w: unterminated escape string literal", ErrInvalidPredicate)
			}
			i++
			continue
		}
		if s[i] == '\'' {
			if i+1 < len(s) && s[i+1] == '\'' {
				i++
				continue
			}
			return i + 1, nil
		}
	}
	return 0, fmt.Errorf("%w: unterminated quoted token", ErrInvalidPredicate)
}

func scanDollarTag(s string) (string, bool) {
	if len(s) < 2 || s[0] != '$' {
		return "", false
	}
	if s[1] == '$' {
		return "$$", true
	}
	c := s[1]
	if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c >= 0x80) {
		return "", false
	}
	for i := 2; i < len(s); i++ {
		b := s[i]
		if b == '$' {
			return s[:i+1], true
		}
		if !((b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b >= 0x80) {
			return "", false
		}
	}
	return "", false
}

func hasLeadingSQLKeyword(q, kw string) bool {
	if len(q) < len(kw) || !strings.EqualFold(q[:len(kw)], kw) {
		return false
	}
	if len(q) == len(kw) {
		return false
	}
	return !isSQLIdentChar(q[len(kw)])
}

func isSQLIdentChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '$' || c >= 0x80
}

func ValueTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case int:
		return x != 0
	case int8:
		return x != 0
	case int16:
		return x != 0
	case int32:
		return x != 0
	case int64:
		return x != 0
	case uint:
		return x != 0
	case uint8:
		return x != 0
	case uint16:
		return x != 0
	case uint32:
		return x != 0
	case uint64:
		return x != 0
	case float32:
		return x != 0
	case float64:
		return x != 0
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i != 0
		}
		if f, err := x.Float64(); err == nil {
			return f != 0
		}
		return stringTruthy(x.String())
	case []byte:
		return stringTruthy(string(x))
	case string:
		return stringTruthy(x)
	default:
		return true
	}
}

func stringTruthy(s string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(s))
	switch trimmed {
	case "", "0", "false", "f":
		return false
	}
	if n, err := strconv.ParseFloat(trimmed, 64); err == nil && !math.IsNaN(n) {
		return n != 0
	}
	return true
}
