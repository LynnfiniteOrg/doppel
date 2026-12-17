package state

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestValidatePredicateSQL(t *testing.T) {
	valid := []string{
		"SELECT 1",
		"  select count(*) from posts where status = 'published';  ",
		"SELECT(1)",
		"SELECT*FROM jobs",
		`SELECT "a;b" FROM jobs`,
		"SELECT 1 -- trailing;comment",
		"SELECT 1 /* inline;comment */",
		"/* leading comment */ SELECT 1; -- trailing",
		"WITH cte AS (SELECT id FROM jobs) SELECT COUNT(*) FROM cte",
		"SELECT ';' FROM jobs",
		"SELECT 'it''s;ok' FROM jobs;",
		"SELECT $$a;b$$, $tag$c;d$tag$ FROM jobs",
	}
	for _, q := range valid {
		if !StartsWithPredicateSQL(q) {
			t.Errorf("StartsWithPredicateSQL(%q) = false, want true", q)
		}
		if err := ValidatePredicateSQL(q); err != nil {
			t.Errorf("ValidatePredicateSQL(%q) unexpected error: %v", q, err)
		}
	}

	invalid := []string{
		"",
		"   ",
		";",
		"-- only comment",
		"/* unterminated",
		"SELECT 'unterminated",
		`SELECT "unterminated`,
		"UPDATE jobs SET done = 1",
		"DELETE FROM jobs",
		"INSERT INTO jobs VALUES (1)",
		"SELECTX 1",
		"SELECTION 1",
		"SELECT 1; SELECT 2",
		"SELECT 0 /* ' */; SELECT 1",
		"SELECT 0 -- '\n; SELECT 1",
		"SELECT 1;;",
		"WITH x AS (SELECT 1) SELECT * FROM x; DROP TABLE x",
	}
	for _, q := range invalid {
		err := ValidatePredicateSQL(q)
		if !errors.Is(err, ErrInvalidPredicate) {
			t.Errorf("ValidatePredicateSQL(%q) = %v, want ErrInvalidPredicate", q, err)
		}
	}
	if StartsWithPredicateSQL("DELETE FROM jobs") || StartsWithPredicateSQL("SELECTX 1") {
		t.Fatalf("StartsWithPredicateSQL accepted non-predicate prefix")
	}
}

func TestValidatePredicateSQLDialects(t *testing.T) {
	sqliteValid := []string{
		"SELECT 1 AS [semi;colon]",
		"SELECT 1 AS `back;tick`",
		"/* /* */ SELECT 1",
	}
	for _, q := range sqliteValid {
		if !StartsWithPredicateSQL(q) {
			t.Errorf("StartsWithPredicateSQL(%q) = false, want true", q)
		}
		if err := ValidatePredicateSQLFor(q, DialectSQLite); err != nil {
			t.Errorf("ValidatePredicateSQLFor(%q, SQLite) unexpected error: %v", q, err)
		}
	}

	sqliteInvalid := []string{
		"SELECT 0 /* /* */; SELECT 1 -- */",
		"SELECT 0 /* /* */ ; PRAGMA query_only=0; -- */",
		"SELECT $x$; SELECT 1; -- $x$",
		"SELECT $é$a;b$é$",
		"-- comment\rSELECT 1",
		"SELECT E'\\' FROM jobs; SELECT 1 -- '",
	}
	for _, q := range sqliteInvalid {
		if err := ValidatePredicateSQLFor(q, DialectSQLite); !errors.Is(err, ErrInvalidPredicate) {
			t.Errorf("ValidatePredicateSQLFor(%q, SQLite) = %v, want ErrInvalidPredicate", q, err)
		}
	}

	pgValid := []string{
		"SELECT 0 /* /* */; SELECT 1 -- */",
		"SELECT $x$; SELECT 1; -- $x$",
		"SELECT $é$a;b$é$",
		"-- comment\rSELECT 1",
		`SELECT E'\'' FROM jobs`,
		`SELECT E'\';'`,
		"SELECT E'\\\\' FROM jobs",
	}
	for _, q := range pgValid {
		if err := ValidatePredicateSQLFor(q, DialectPostgres); err != nil {
			t.Errorf("ValidatePredicateSQLFor(%q, Postgres) unexpected error: %v", q, err)
		}
	}

	pgInvalid := []string{
		"SELECT $$unterminated",
		"SELECT 1 AS [semi;colon]",
		"SELECT a[1]; SELECT 2 -- ]",
		"SELECT 0 -- comment\r; SELECT 1",
		"SELECT 1 AS `semi;colon`",
		`SELECT E'\''; DELETE FROM jobs; -- '`,
		`SELECT E'\\'; SELECT 1; -- '`,
		`SELECT E'\`,
	}
	for _, q := range pgInvalid {
		if err := ValidatePredicateSQLFor(q, DialectPostgres); !errors.Is(err, ErrInvalidPredicate) {
			t.Errorf("ValidatePredicateSQLFor(%q, Postgres) = %v, want ErrInvalidPredicate", q, err)
		}
	}
}

func TestValueTruthy(t *testing.T) {
	cases := []struct {
		val  any
		want bool
	}{
		{nil, false},
		{false, false},
		{true, true},
		{int64(0), false},
		{int64(1), true},
		{float64(0), false},
		{float64(0.5), true},
		{json.Number("0"), false},
		{json.Number("42"), true},
		{"", false},
		{" 0 ", false},
		{"0.0", false},
		{"FALSE", false},
		{"f", false},
		{"1", true},
		{"submitted", true},
		{[]byte("false"), false},
		{[]byte("ok"), true},
	}
	for _, c := range cases {
		if got := ValueTruthy(c.val); got != c.want {
			t.Errorf("ValueTruthy(%#v) = %v, want %v", c.val, got, c.want)
		}
	}
}
