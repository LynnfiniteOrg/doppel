package diff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

type Expectation struct {
	ID      string         `json:"id"`
	Section string         `json:"section"`
	Match   map[string]any `json:"match"`
	Count   int            `json:"count,omitempty"`

	Scenario string `json:"scenario,omitempty"`
	exact    bool

	approval approval
}

var CheckResultFields = []string{"changed", "snapshot", "snapshot_built", "snapshot_rebuilt_reason", "stale", "stale_inputs", "warnings", "base", "branch", "control", "control_mode", "control_changed_outcome", "still_clock", "diff", "summary", "coverage", "expectations", "scenarios", "forks", "kept", "duration_ms", "cost"}

var ScenarioCheckResultFields = []string{"name", "changed", "base", "branch", "control", "control_changed_outcome", "still_clock", "diff", "summary", "coverage", "expectations", "forks", "kept", "error", "duration_ms", "cost"}

func JSONFieldNames[T any]() []string {
	typ := reflect.TypeFor[T]()
	var fields []string
	for i := 0; i < typ.NumField(); i++ {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if name != "" && name != "-" {
			fields = append(fields, name)
		}
	}
	return fields
}

func RegisterCheckSchema[CheckT, ScenarioT any]() {
	CheckResultFields = JSONFieldNames[CheckT]()
	ScenarioCheckResultFields = JSONFieldNames[ScenarioT]()
}

func approvalKey(f Finding) string {
	d := f.Difference
	if isItemSection(f.Section) && d["change"] == "changed" {
		clock := d["clock"]
		d = map[string]any{"change": d["change"], "a": d["a"], "fields": d["fields"]}
		if clock != nil {
			d["clock"] = clock
		}
	}
	return f.Section + " " + canonical(d)
}

func isItemSection(section string) bool {
	if section == "calls" || section == "emails" || section == "sms" || section == "responses" || section == "blocked" {
		return true
	}
	_, declared := sectionByName(section)
	return declared
}

type Expectations struct {
	rules []Expectation
}

type Finding struct {
	Section    string         `json:"section"`
	Difference map[string]any `json:"difference"`

	Scenario string `json:"scenario,omitempty"`
}

type ExpectedFinding struct {
	Expectation string `json:"expectation"`
	Finding
}

type UnmetExpectation struct {
	Expectation string         `json:"expectation"`
	Section     string         `json:"section"`
	Match       map[string]any `json:"match"`
	Remaining   int            `json:"remaining"`
	Reason      string         `json:"reason"`

	Scenario string `json:"scenario,omitempty"`
}

type ExpectationResult struct {
	AsExpected bool               `json:"as_expected"`
	Expected   []ExpectedFinding  `json:"expected"`
	Unexpected []Finding          `json:"unexpected"`
	Unmet      []UnmetExpectation `json:"unmet"`
}

func ScenarioDifference(aOK bool, aExit int, bOK bool, bExit int) *Finding {
	if aOK == bOK && aExit == bExit {
		return nil
	}
	return &Finding{Section: "scenario", Difference: map[string]any{
		"a": map[string]any{"ok": aOK, "exit_code": aExit},
		"b": map[string]any{"ok": bOK, "exit_code": bExit},
	}}
}

func StillClockDifference(aOK bool, aExit int, bOK bool, bExit int) *Finding {
	f := ScenarioDifference(aOK, aExit, bOK, bExit)
	if f != nil {
		f.Difference["clock"] = StillClock
	}
	return f
}

func expectDecode(data []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("expected one JSON value")
	}
	return nil
}

func ParseExpectations(data []byte) (*Expectations, error) {
	var root map[string]json.RawMessage
	if err := expectDecode(data, &root); err != nil {
		return nil, err
	}
	if root == nil {
		return nil, fmt.Errorf("expect file must be an object")
	}
	e := &Expectations{}
	_, savedCheck := root["diff"]
	_, savedScenarios := root["scenarios"]
	switch {
	case savedCheck:

		if err := onlyKeys(root, append([]string{"expect"}, CheckResultFields...)...); err != nil {
			return nil, err
		}
		findings, err := savedCheckFindings(root)
		if err != nil {
			return nil, err
		}
		e.addSaved("", findings)
	case savedScenarios:
		if err := onlyKeys(root, append([]string{"expect"}, CheckResultFields...)...); err != nil {
			return nil, err
		}
		var entries []map[string]json.RawMessage
		if err := expectDecode(root["scenarios"], &entries); err != nil || len(entries) == 0 {
			return nil, fmt.Errorf("saved check scenarios must be a nonempty list of scenario results")
		}
		for i, entry := range entries {
			if entry == nil {
				return nil, fmt.Errorf("saved check scenario %d must be an object", i+1)
			}
			if err := onlyKeys(entry, ScenarioCheckResultFields...); err != nil {
				return nil, fmt.Errorf("saved check scenario %d: %w", i+1, err)
			}
			var name string
			if err := json.Unmarshal(entry["name"], &name); err != nil || name == "" {
				return nil, fmt.Errorf("saved check scenario %d needs its name", i+1)
			}
			findings, err := savedCheckFindings(entry)
			if err != nil {
				return nil, fmt.Errorf("saved check scenario %q: %w", name, err)
			}
			e.addSaved(name, findings)
		}
	default:
		if _, ok := root["equal"]; ok {
			r, err := savedDiff(root, false)
			if err != nil {
				return nil, err
			}
			e.addSaved("", r.Findings())
			break
		}
		if err := onlyKeys(root, "expect"); err != nil {
			return nil, err
		}
		if _, ok := root["expect"]; !ok {
			return nil, fmt.Errorf("expect file needs a saved report or an expect list")
		}
	}
	if raw, ok := root["expect"]; ok {
		var rules []json.RawMessage
		if err := expectDecode(raw, &rules); err != nil || rules == nil {
			return nil, fmt.Errorf("expect must be a list of expectations")
		}
		for i, rawRule := range rules {
			var keys map[string]json.RawMessage
			if err := expectDecode(rawRule, &keys); err != nil || keys == nil {
				return nil, fmt.Errorf("expectation %d must be an object", i+1)
			}
			if err := onlyKeys(keys, "id", "section", "match", "count", "scenario"); err != nil {
				return nil, fmt.Errorf("expectation %d: %w", i+1, err)
			}
			rule := Expectation{Count: 1}
			if err := expectDecode(rawRule, &rule); err != nil {
				return nil, fmt.Errorf("expectation %d: %w", i+1, err)
			}
			if _, ok := keys["scenario"]; ok && rule.Scenario == "" {
				return nil, fmt.Errorf("expectation %d: scenario must name a scenario of the check", i+1)
			}
			if rule.ID == "" {
				rule.ID = fmt.Sprintf("expect:%d", i+1)
			}
			if err := rule.validate(); err != nil {
				return nil, fmt.Errorf("expectation %q: %w", rule.ID, err)
			}
			e.rules = append(e.rules, rule)
		}
	}
	seen := map[string]bool{}
	for _, rule := range e.rules {
		if seen[rule.ID] {
			return nil, fmt.Errorf("duplicate expectation id %q", rule.ID)
		}
		seen[rule.ID] = true
	}
	return e, nil
}

func (e *Expectations) addSaved(scenario string, findings []Finding) {
	prefix := "saved:"
	if scenario != "" {
		prefix += scenario + ":"
	}
	for i, f := range findings {
		e.rules = append(e.rules, Expectation{ID: fmt.Sprintf("%s%s:%d", prefix, f.Section, i+1), Section: f.Section, Match: f.Difference, Count: 1, Scenario: scenario, exact: true, approval: approvalOf(f)})
	}
}

func savedCheckFindings(check map[string]json.RawMessage) ([]Finding, error) {
	var report map[string]json.RawMessage
	if err := expectDecode(check["diff"], &report); err != nil || report == nil {
		return nil, fmt.Errorf("saved check must contain a completed diff")
	}
	var sides [2]struct {
		OK       *bool `json:"ok"`
		ExitCode *int  `json:"exit_code"`
	}
	for i, name := range []string{"base", "branch"} {
		var side map[string]json.RawMessage
		if err := expectDecode(check[name], &side); err != nil || side == nil {
			return nil, fmt.Errorf("saved check needs %s's run outcome", name)
		}
		if err := json.Unmarshal(side["ok"], &sides[i].OK); err != nil || sides[i].OK == nil {
			return nil, fmt.Errorf("saved check needs %s.ok", name)
		}
		if err := json.Unmarshal(side["exit_code"], &sides[i].ExitCode); err != nil || sides[i].ExitCode == nil {
			return nil, fmt.Errorf("saved check needs %s.exit_code", name)
		}
	}
	if _, ok := report["equal"]; !ok {
		return nil, fmt.Errorf("saved diff needs equal and its difference sections")
	}
	r, err := savedDiff(report, true)
	if err != nil {
		return nil, err
	}
	findings := r.Findings()
	still, err := savedStillOutcome(check["still_clock"])
	if err != nil {
		return nil, err
	}
	if still != nil {
		findings = append(findings, *still)
	}
	if s := ScenarioDifference(*sides[0].OK, *sides[0].ExitCode, *sides[1].OK, *sides[1].ExitCode); s != nil {
		findings = append(findings, *s)
	}
	return findings, nil
}

func savedStillOutcome(raw json.RawMessage) (*Finding, error) {
	type side struct {
		OK       bool `json:"ok"`
		ExitCode int  `json:"exit_code"`
	}
	var still struct {
		Base           *side `json:"base"`
		Branch         *side `json:"branch"`
		OutcomeChanged bool  `json:"outcome_changed"`
	}
	if len(raw) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(raw, &still); err != nil {
		return nil, fmt.Errorf("saved check still_clock: %w", err)
	}
	if !still.OutcomeChanged {
		return nil, nil
	}
	if still.Base == nil || still.Branch == nil {
		return nil, fmt.Errorf("saved check still_clock needs base and branch when outcome_changed is true")
	}
	return StillClockDifference(still.Base.OK, still.Base.ExitCode, still.Branch.OK, still.Branch.ExitCode), nil
}

func savedDiff(report map[string]json.RawMessage, inCheck bool) (*Report, error) {
	var equal *bool
	if err := json.Unmarshal(report["equal"], &equal); err != nil || equal == nil {
		return nil, fmt.Errorf("saved diff equal must be a boolean")
	}
	copyRoot := make(map[string]json.RawMessage, len(report))
	for k, v := range report {
		if k != "expect" || inCheck {
			copyRoot[k] = v
		}
	}
	extra, err := takeExtra(copyRoot, expectDecode)
	if err != nil {
		return nil, fmt.Errorf("saved diff: %w", err)
	}
	b, _ := json.Marshal(copyRoot)
	var r Report
	if err := expectDecode(b, (*reportJSON)(&r)); err != nil {
		return nil, fmt.Errorf("saved diff: %w", err)
	}
	r.Extra = extra
	return &r, nil
}

func onlyKeys[V any](m map[string]V, keys ...string) error {
	allowed := map[string]bool{}
	for _, k := range keys {
		allowed[k] = true
	}
	for _, k := range sortedKeys(m) {
		if !allowed[k] {
			return fmt.Errorf("unknown key %q", k)
		}
	}
	return nil
}

func object(v any) map[string]any { m, _ := v.(map[string]any); return m }

func nonempty(m map[string]any, key string) bool { s, _ := m[key].(string); return s != "" }

func fromTo(v any) error {
	m := object(v)
	if len(m) != 2 {
		return fmt.Errorf("want exactly from and to")
	}
	return onlyKeys(m, "from", "to")
}

func fieldList(m map[string]any, key string) error {
	raw, ok := m[key]
	if !ok {
		return nil
	}
	list, _ := raw.([]any)
	if len(list) == 0 {
		return fmt.Errorf("%s must be a nonempty list of {path, a, b}", key)
	}
	for _, f := range list {
		if err := validField(object(f), true); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	return nil
}

func validField(f map[string]any, whole bool) error {
	if f == nil || !nonempty(f, "path") {
		return fmt.Errorf("each field needs path, a and b, or path and text")
	}
	if err := onlyKeys(f, "path", "a", "b", "text", "omitted"); err != nil {
		return err
	}
	_, a := f["a"]
	_, b := f["b"]
	t, text := f["text"]
	o, omitted := f["omitted"]
	switch {
	case a != b:
		return fmt.Errorf("a field needs both a and b, or neither")
	case omitted && (a || !text):
		return fmt.Errorf("a field that leaves its values out has path, text and omitted, and no a or b")
	case !a && !text:
		return fmt.Errorf("a field needs a and b, or text")
	case whole && !a && !omitted:
		return fmt.Errorf("a field needs a and b, or text and omitted, as the report shows it")
	}
	if s, _ := t.(string); text && s == "" {
		return fmt.Errorf("text must be the field's unified diff")
	}
	if omitted {
		om := object(o)
		if len(om) != 2 || onlyKeys(om, "a", "b") != nil {
			return fmt.Errorf("omitted needs exactly a and b, each {bytes, sha256}")
		}
		for _, side := range []string{"a", "b"} {
			v := object(om[side])
			if len(v) != 2 || onlyKeys(v, "bytes", "sha256") != nil {
				return fmt.Errorf("omitted %s needs exactly bytes and sha256", side)
			}
			if n, _ := v["bytes"].(json.Number); !sizePattern.MatchString(string(n)) {
				return fmt.Errorf("omitted %s needs bytes, the value's length in bytes", side)
			}
			if sum, _ := v["sha256"].(string); !sha256Pattern.MatchString(sum) {
				return fmt.Errorf("omitted %s needs sha256, 64 lowercase hex digits", side)
			}
		}
	}
	return nil
}

func (e Expectation) validate() error {
	if e.Count < 1 || len(e.Match) == 0 {
		return fmt.Errorf("positive count and nonempty match required")
	}
	m := e.Match
	for _, k := range []string{"a", "b"} {
		if _, ok := m[k]; !ok {
			return fmt.Errorf("match needs both a and b (use null for an absent side)")
		}
	}
	if m["a"] == nil && m["b"] == nil {
		return fmt.Errorf("at least one side must be present")
	}
	if clock, ok := m["clock"]; ok && clock != StillClock {
		return fmt.Errorf("clock must be %q, or left out", StillClock)
	}
	switch e.Section {
	case "database":
		if err := onlyKeys(m, "table", "key", "column", "a", "b", "fields", "references", "clock"); err != nil {
			return err
		}
		if !nonempty(m, "table") {
			return fmt.Errorf("database match needs table")
		}
		if k, ok := m["key"]; ok && len(object(k)) == 0 {
			return fmt.Errorf("key must be an object of the row's key columns and values")
		}
		for _, list := range []string{"fields", "references"} {
			if err := fieldList(m, list); err != nil {
				return err
			}
		}
		if _, ok := m["column"]; ok {
			if !nonempty(m, "column") {
				return fmt.Errorf("column must be a column name")
			}
			if _, ok := m["references"]; ok {
				return fmt.Errorf("references belong to whole-row matches, not a column")
			}
			if len(object(m["key"])) == 0 {
				return fmt.Errorf("column match needs the full row key")
			}
			for _, side := range []string{"a", "b"} {
				if m[side] != nil {
					if err := fromTo(m[side]); err != nil {
						return fmt.Errorf("column side %s: %w", side, err)
					}
				}
			}
		} else {
			for _, side := range []string{"a", "b"} {
				if m[side] == nil {
					continue
				}
				v := object(m[side])
				if v == nil {
					return fmt.Errorf("side %s must be null or an object with kind", side)
				}
				if err := onlyKeys(v, "kind", "row", "columns"); err != nil {
					return fmt.Errorf("side %s: %w", side, err)
				}
				switch v["kind"] {
				case "insert", "update", "delete":
				default:
					return fmt.Errorf("side %s needs kind insert, update or delete", side)
				}
				if row, ok := v["row"]; ok && object(row) == nil {
					return fmt.Errorf("side %s: row must be an object of column values", side)
				}
				if v["kind"] != "update" && v["row"] == nil {
					return fmt.Errorf("side %s: %s needs row, the complete row", side, map[any]string{"insert": "an insert", "delete": "a delete"}[v["kind"]])
				}
				if len(object(m["key"])) == 0 && len(object(v["row"])) == 0 {
					return fmt.Errorf("row match needs a key or row identity")
				}
				if v["kind"] == "update" && len(object(m["key"])) > 0 {
					return fmt.Errorf("keyed updates must specify column")
				}
				if _, ok := v["columns"]; ok && v["kind"] != "update" {
					return fmt.Errorf("side %s: columns describe an update; an insert or delete has a row", side)
				}
				if cols, ok := v["columns"]; ok || v["kind"] == "update" {
					if len(object(cols)) == 0 {
						return fmt.Errorf("side %s: an update needs columns, every column it changed", side)
					}
					for _, col := range sortedKeys(object(cols)) {
						if err := fromTo(object(cols)[col]); err != nil {
							return fmt.Errorf("side %s column %s: %w", side, col, err)
						}
					}
				}
			}
			_, fields := m["fields"]
			_, refs := m["references"]
			if m["a"] != nil && m["b"] != nil && !fields && !refs {
				return fmt.Errorf("a row both forks changed needs fields (or references): every difference, as the report lists them")
			}
		}
	case "files":
		if err := onlyKeys(m, "path", "a", "b", "text", "clock"); err != nil {
			return err
		}
		if !nonempty(m, "path") {
			return fmt.Errorf("files match needs path, relative to DOPPEL_FILES_DIR or s3://bucket/key")
		}
		if t, ok := m["text"]; ok {
			if s, _ := t.(string); s == "" {
				return fmt.Errorf("text must be the entry's unified diff")
			}
		}
		for _, side := range []string{"a", "b"} {
			if m[side] == nil {
				continue
			}
			if err := validFileSide(object(m[side])); err != nil {
				return fmt.Errorf("side %s: %w", side, err)
			}
		}
	case "setup", "scenario":
		keys := []string{"a", "b"}
		if e.Section == "setup" {
			keys = append(keys, "table")
			if !nonempty(m, "table") {
				return fmt.Errorf("setup match needs table")
			}
		} else {
			keys = append(keys, "clock")
		}
		if err := onlyKeys(m, keys...); err != nil {
			return err
		}
		for _, side := range []string{"a", "b"} {
			if m[side] == nil && e.Section == "setup" {
				continue
			}
			b, _ := json.Marshal(m[side])
			var err error
			if e.Section == "setup" {
				err = expectDecode(b, new(SetupSummary))
			} else {
				var v struct {
					OK   *bool `json:"ok"`
					Exit *int  `json:"exit_code"`
				}
				err = expectDecode(b, &v)
				if err == nil && (v.OK == nil || v.Exit == nil) {
					err = fmt.Errorf("scenario side needs ok and exit_code")
				}
			}
			if err != nil {
				return err
			}
		}
	case "calls", "emails", "sms", "responses", "blocked":
		return e.validateItem(m)
	default:
		if _, ok := sectionByName(e.Section); ok {
			return e.validateItem(m)
		}
		return fmt.Errorf("unknown section %q", e.Section)
	}
	return nil
}

func (e *Expectation) validateItem(m map[string]any) error {
	if err := onlyKeys(m, "change", "a", "b", "fields", "clock"); err != nil {
		return err
	}
	change, _ := m["change"].(string)
	if change != "changed" && change != "only_in_a" && change != "only_in_b" {
		return fmt.Errorf("item match needs change: changed, only_in_a or only_in_b")
	}
	if (change == "only_in_a" && (m["a"] == nil || m["b"] != nil)) || (change == "only_in_b" && (m["a"] != nil || m["b"] == nil)) || (change == "changed" && (m["a"] == nil || m["b"] == nil)) {
		return fmt.Errorf("sides must agree with change")
	}
	if change == "changed" {
		fields, _ := m["fields"].([]any)
		if len(fields) != 1 {
			return fmt.Errorf("changed item needs exactly one field with path, a and b (or path and text)")
		}
		if err := validField(object(fields[0]), false); err != nil {
			return err
		}
	} else if _, ok := m["fields"]; ok {
		return fmt.Errorf("fields applies only to changed items")
	}
	for _, side := range []string{"a", "b"} {
		if m[side] == nil {
			continue
		}
		v := object(m[side])
		if e.Section == "emails" {
			if err := onlyKeys(v, "from", "to", "cc", "bcc", "not_sent_to", "subject", "text", "html", "attachments", "headers", "tags", "scheduled_at", "reply_to"); err != nil {
				return err
			}
			to, _ := v["to"].([]any)
			if len(to) == 0 || !nonempty(v, "subject") {
				return fmt.Errorf("email match needs to (a list) and subject")
			}
		} else if e.Section == "sms" {
			if !nonempty(v, "To") {
				return fmt.Errorf("sms match needs To")
			}
		} else if s, ok := sectionByName(e.Section); ok {
			for _, k := range s.Required {
				if !present(v[k]) {
					return fmt.Errorf("%s match needs %s", s.Name, strings.Join(s.Required, ", "))
				}
			}
		} else {
			if err := onlyKeys(v, "service", "kind", "method", "path", "host", "query", "request", "status", "response", "headers", keyField); err != nil {
				return err
			}
			if err := validKeyStatement(v); err != nil {
				return err
			}
			if !nonempty(v, "method") || (e.Section == "blocked" && !nonempty(v, "host")) || (e.Section != "blocked" && !nonempty(v, "path")) {
				return fmt.Errorf("item match needs method and path (host for blocked calls)")
			}
			if e.Section == "calls" && (!nonempty(v, "service") || !nonempty(v, "kind")) {
				return fmt.Errorf("call match needs service and kind")
			}
			if v["kind"] == "webhook" && WebhookEvent(v["request"]) == "" {
				return fmt.Errorf("webhook match needs %s", webhookFieldsText())
			}
		}
	}
	return nil
}

func webhookFieldsText() string {
	fields := fakes.WebhookFields()
	if len(fields) == 0 {
		return "its event"
	}
	text := "request." + fields[0].Field
	var others []string
	for _, f := range fields[1:] {
		others = append(others, fmt.Sprintf("request.%s for an %s callback", f.Field, f.Fake))
	}
	if len(others) > 0 {
		text += " (" + strings.Join(others, ", ") + ")"
	}
	return text
}

func present(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}

var (
	sizePattern   = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)
	sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func validFileSide(v map[string]any) error {
	if v == nil {
		return fmt.Errorf("must be null or {change, size, sha256}")
	}
	if err := onlyKeys(v, "change", "size", "sha256", "symlink", "content_type", "etag", "checksum", "metadata"); err != nil {
		return err
	}
	switch v["change"] {
	case "added", "removed", "changed":
	default:
		return fmt.Errorf("needs change added, removed or changed")
	}
	if size, _ := v["size"].(json.Number); !sizePattern.MatchString(string(size)) {
		return fmt.Errorf("needs size, the file's length in bytes")
	}
	if sum, _ := v["sha256"].(string); !sha256Pattern.MatchString(sum) {
		return fmt.Errorf("needs sha256, 64 lowercase hex digits")
	}
	if link, ok := v["symlink"]; ok {
		if s, _ := link.(string); s == "" {
			return fmt.Errorf("symlink must be the link's target")
		}
	}
	for _, k := range []string{"etag", "checksum"} {
		if raw, ok := v[k]; ok {
			if s, _ := raw.(string); s == "" {
				return fmt.Errorf("%s must be a non-empty string", k)
			}
		}
	}
	return nil
}

func jsonObject(v any) map[string]any {
	if m, ok := fastJSONObject(v); ok {
		return m
	}
	b, _ := json.Marshal(v)
	var m map[string]any
	_ = expectDecode(b, &m)
	return m
}

func fastJSONObject(v any) (map[string]any, bool) {
	switch v := v.(type) {
	case SetupDiff:
		var a, b any
		if v.A != nil {
			a = setupSummaryToMap(v.A)
		}
		if v.B != nil {
			b = setupSummaryToMap(v.B)
		}
		return map[string]any{"table": v.Table, "a": a, "b": b}, true
	case RowDiff:
		m := make(map[string]any, 6)
		m["table"] = v.Table
		if len(v.Key) > 0 {
			km, ok := normalizeJSONMap(v.Key)
			if !ok {
				return nil, false
			}
			m["key"] = km
		}
		if v.A != nil {
			am, ok := changeViewToMap(v.A)
			if !ok {
				return nil, false
			}
			m["a"] = am
		} else {
			m["a"] = nil
		}
		if v.B != nil {
			bm, ok := changeViewToMap(v.B)
			if !ok {
				return nil, false
			}
			m["b"] = bm
		} else {
			m["b"] = nil
		}
		if len(v.Fields) > 0 {
			fs, ok := fieldsToSlice(v.Fields)
			if !ok {
				return nil, false
			}
			m["fields"] = fs
		}
		if len(v.References) > 0 {
			rs, ok := fieldsToSlice(v.References)
			if !ok {
				return nil, false
			}
			m["references"] = rs
		}
		if v.Clock != "" {
			m["clock"] = v.Clock
		}
		return m, true
	case FileDiff:
		m := make(map[string]any, 4)
		m["path"] = v.Path
		if v.A != nil {
			am, ok := fileViewToMap(v.A)
			if !ok {
				return nil, false
			}
			m["a"] = am
		} else {
			m["a"] = nil
		}
		if v.B != nil {
			bm, ok := fileViewToMap(v.B)
			if !ok {
				return nil, false
			}
			m["b"] = bm
		} else {
			m["b"] = nil
		}
		if v.Text != "" {
			if !utf8.ValidString(v.Text) {
				return nil, false
			}
			m["text"] = v.Text
		}
		if v.Clock != "" {
			m["clock"] = v.Clock
		}
		return m, true
	case ItemDiff:
		m := make(map[string]any, 4)
		m["change"] = v.Change
		if v.A != nil {
			av, empty, ok := normalizeJSONOmitEmpty(v.A)
			if !ok {
				return nil, false
			}
			if !empty {
				m["a"] = av
			}
		}
		if v.B != nil {
			bv, empty, ok := normalizeJSONOmitEmpty(v.B)
			if !ok {
				return nil, false
			}
			if !empty {
				m["b"] = bv
			}
		}
		if len(v.Fields) > 0 {
			fs, ok := fieldsToSlice(v.Fields)
			if !ok {
				return nil, false
			}
			m["fields"] = fs
		}
		if v.Clock != "" {
			m["clock"] = v.Clock
		}
		return m, true
	case map[string]any:
		return normalizeJSONMap(v)
	}
	return nil, false
}

func setupSummaryToMap(s *SetupSummary) map[string]any {
	m := map[string]any{}
	if s.TableAdded {
		m["table_added"] = true
	}
	if s.TableRemoved {
		m["table_removed"] = true
	}
	if len(s.ColumnsAdded) > 0 {
		arr := make([]any, len(s.ColumnsAdded))
		for i, c := range s.ColumnsAdded {
			arr[i] = c
		}
		m["columns_added"] = arr
	}
	if len(s.ColumnsRemoved) > 0 {
		arr := make([]any, len(s.ColumnsRemoved))
		for i, c := range s.ColumnsRemoved {
			arr[i] = c
		}
		m["columns_removed"] = arr
	}
	if s.Inserted != 0 {
		m["inserted"] = json.Number(strconv.Itoa(s.Inserted))
	}
	if s.Updated != 0 {
		m["updated"] = json.Number(strconv.Itoa(s.Updated))
	}
	if s.Deleted != 0 {
		m["deleted"] = json.Number(strconv.Itoa(s.Deleted))
	}
	return m
}

func changeViewToMap(cv *ChangeView) (map[string]any, bool) {
	m := make(map[string]any, 3)
	m["kind"] = cv.Kind
	if len(cv.Row) > 0 {
		rm, ok := normalizeJSONMap(cv.Row)
		if !ok {
			return nil, false
		}
		m["row"] = rm
	}
	if len(cv.Columns) > 0 {
		cols := make(map[string]any, len(cv.Columns))
		for k, ft := range cv.Columns {
			if !utf8.ValidString(k) {
				return nil, false
			}
			ftm, ok := fromToToMap(ft)
			if !ok {
				return nil, false
			}
			cols[k] = ftm
		}
		m["columns"] = cols
	}
	return m, true
}

func fromToToMap(ft FromTo) (map[string]any, bool) {
	from, ok := normalizeJSONValue(ft.From)
	if !ok {
		return nil, false
	}
	to, ok := normalizeJSONValue(ft.To)
	if !ok {
		return nil, false
	}
	return map[string]any{"from": from, "to": to}, true
}

func fileViewToMap(fv *FileView) (map[string]any, bool) {
	m := make(map[string]any, 8)
	m["change"] = fv.Change
	m["size"] = json.Number(strconv.FormatInt(fv.Size, 10))
	m["sha256"] = fv.SHA256
	if fv.Symlink != "" {
		if !utf8.ValidString(fv.Symlink) {
			return nil, false
		}
		m["symlink"] = fv.Symlink
	}
	if fv.ContentType != "" {
		m["content_type"] = fv.ContentType
	}
	if fv.ETag != "" {
		m["etag"] = fv.ETag
	}
	if fv.Checksum != "" {
		m["checksum"] = fv.Checksum
	}
	if len(fv.Metadata) > 0 {
		meta := make(map[string]any, len(fv.Metadata))
		for k, v := range fv.Metadata {
			if !utf8.ValidString(k) || !utf8.ValidString(v) {
				return nil, false
			}
			meta[k] = v
		}
		m["metadata"] = meta
	}
	return m, true
}

func fieldsToSlice(fields []Field) ([]any, bool) {
	out := make([]any, len(fields))
	for i, f := range fields {
		if !utf8.ValidString(f.Path) || (f.Text != "" && !utf8.ValidString(f.Text)) {
			return nil, false
		}
		if f.Omitted != nil {
			m := make(map[string]any, 3)
			m["path"] = f.Path
			if f.Text != "" {
				m["text"] = f.Text
			}
			m["omitted"] = map[string]any{
				"a": map[string]any{"bytes": json.Number(strconv.Itoa(f.Omitted.A.Bytes)), "sha256": f.Omitted.A.SHA256},
				"b": map[string]any{"bytes": json.Number(strconv.Itoa(f.Omitted.B.Bytes)), "sha256": f.Omitted.B.SHA256},
			}
			out[i] = m
		} else {
			a, ok := normalizeJSONValue(f.A)
			if !ok {
				return nil, false
			}
			b, ok := normalizeJSONValue(f.B)
			if !ok {
				return nil, false
			}
			m := make(map[string]any, 4)
			m["path"] = f.Path
			m["a"] = a
			m["b"] = b
			if f.Text != "" {
				m["text"] = f.Text
			}
			out[i] = m
		}
	}
	return out, true
}

func normalizeJSONMap(in map[string]any) (map[string]any, bool) {
	if in == nil {
		return nil, true
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		if !utf8.ValidString(k) {
			return nil, false
		}
		nv, ok := normalizeJSONValue(v)
		if !ok {
			return nil, false
		}
		out[k] = nv
	}
	return out, true
}

func normalizeJSONOmitEmpty(v any) (any, bool, bool) {
	switch v := v.(type) {
	case nil:
		return nil, true, true
	case bool:
		return v, !v, true
	case int:
		return json.Number(strconv.Itoa(v)), v == 0, true
	case int64:
		return json.Number(strconv.FormatInt(v, 10)), v == 0, true
	case string:
		if !utf8.ValidString(v) {
			return nil, false, false
		}
		return v, v == "", true
	case json.Number:
		if !isSimpleJSONInt(string(v)) {
			return nil, false, false
		}
		return v, false, true
	case []any:
		if len(v) == 0 {
			return nil, true, true
		}
		nv, ok := normalizeJSONValue(v)
		return nv, false, ok
	case map[string]any:
		if len(v) == 0 {
			return nil, true, true
		}
		nv, ok := normalizeJSONMap(v)
		return nv, false, ok
	case state.Row:
		if len(v) == 0 {
			return nil, true, true
		}
		nv, ok := normalizeJSONMap(map[string]any(v))
		return nv, false, ok
	default:
		return nil, false, false
	}
}

func normalizeJSONValue(v any) (any, bool) {
	switch v := v.(type) {
	case nil, bool:
		return v, true
	case int:
		return json.Number(strconv.Itoa(v)), true
	case int64:
		return json.Number(strconv.FormatInt(v, 10)), true
	case string:
		if !utf8.ValidString(v) {
			return nil, false
		}
		return v, true
	case json.Number:
		if !isSimpleJSONInt(string(v)) {
			return nil, false
		}
		return v, true
	case []any:
		if v == nil {
			return nil, true
		}
		out := make([]any, len(v))
		for i, elem := range v {
			nv, ok := normalizeJSONValue(elem)
			if !ok {
				return nil, false
			}
			out[i] = nv
		}
		return out, true
	case map[string]any:
		return normalizeJSONMap(v)
	case state.Row:
		return normalizeJSONMap(map[string]any(v))
	case FromTo:
		return fromToToMap(v)
	case []Field:
		if v == nil {
			return nil, true
		}
		return fieldsToSlice(v)
	default:
		return nil, false
	}
}

func (r *Report) Findings() []Finding {
	out := []Finding{}
	add := func(section string, v any) { out = append(out, Finding{Section: section, Difference: jsonObject(v)}) }
	for _, s := range r.Setup {
		add("setup", s)
	}
	for _, row := range r.Database {
		cols, fields, ok := columnFindings(row)
		if !ok {
			add("database", row)
			continue
		}
		for _, col := range cols {
			var a, b any
			if row.A != nil {
				if v, ok := row.A.Columns[col]; ok {
					a = v
				}
			}
			if row.B != nil {
				if v, ok := row.B.Columns[col]; ok {
					b = v
				}
			}
			f := map[string]any{"table": row.Table, "key": row.Key, "column": col, "a": a, "b": b}
			if len(fields[col]) > 0 {
				f["fields"] = fields[col]
			}
			if row.Clock != "" {
				f["clock"] = row.Clock
			}
			add("database", f)
		}
	}

	for _, f := range r.Files {
		add("files", f)
	}
	type section struct {
		name  string
		items []ItemDiff
	}
	sections := []section{{"calls", r.Calls}, {"emails", r.Emails}, {"sms", r.SMS}}
	for _, s := range ExtraSections() {
		sections = append(sections, section{s.Name, r.Extra[s.Name]})
	}
	sections = append(sections, section{"responses", r.Responses}, section{"blocked", r.Blocked})
	for _, sec := range sections {
		for _, item := range sec.items {
			if item.Change == "changed" && len(item.Fields) > 0 {
				for _, field := range item.Fields {
					part := item
					part.Fields = []Field{field}
					add(sec.name, part)
				}
			} else {
				add(sec.name, item)
			}
		}
	}
	return out
}

func columnFindings(row RowDiff) ([]string, map[string][]Field, bool) {
	if len(row.Key) == 0 || len(row.References) > 0 {
		return nil, nil, false
	}
	for _, side := range []*ChangeView{row.A, row.B} {
		if side != nil && side.Kind != "update" {
			return nil, nil, false
		}
	}
	fields := map[string][]Field{}
	cols := map[string]bool{}
	switch {
	case row.A != nil && row.B != nil:
		for _, f := range row.Fields {
			rest, ok := strings.CutPrefix(f.Path, "after.")
			if !ok {
				return nil, nil, false
			}
			col := rest
			if i := strings.IndexAny(rest, ".["); i >= 0 {
				col = rest[:i]
			}
			cols[col] = true
			fields[col] = append(fields[col], f)
		}
	case row.A != nil:
		for col := range row.A.Columns {
			cols[col] = true
		}
	case row.B != nil:
		for col := range row.B.Columns {
			cols[col] = true
		}
	}
	if len(cols) == 0 {
		return nil, nil, false
	}
	return sortedKeys(cols), fields, true
}

func subset(want, got any) bool {
	if m, ok := want.(map[string]any); ok {
		g, ok := got.(map[string]any)
		if !ok {
			return false
		}
		for k, v := range m {
			w, exists := g[k]
			if !exists || !subset(v, w) {
				return false
			}
		}
		return true
	}
	return canonical(want) == canonical(got)
}

func (e Expectation) matches(f Finding, found approval) bool {
	if e.Section != f.Section {
		return false
	}
	if e.exact {
		return e.approval.covers(found)
	}

	m := map[string]any{"a": nil, "b": nil}
	for k, v := range f.Difference {
		m[k] = v
	}
	if canonical(e.Match["clock"]) != canonical(m["clock"]) {
		return false
	}
	if e.Section == "database" {
		if m["table"] != e.Match["table"] {
			return false
		}
		if e.Match["key"] != nil && canonical(e.Match["key"]) != canonical(m["key"]) {
			return false
		}
		for _, k := range []string{"column", "a", "b", "fields", "references"} {
			if canonical(e.Match[k]) != canonical(m[k]) {
				return false
			}
		}
		return true
	}
	if e.Section == "files" {
		if m["path"] != e.Match["path"] {
			return false
		}
		for _, k := range []string{"a", "b"} {
			if canonical(e.Match[k]) != canonical(m[k]) {
				return false
			}
		}
		if t, ok := e.Match["text"]; ok && canonical(t) != canonical(m["text"]) {
			return false
		}
		return true
	}
	if isItemSection(e.Section) && e.Match["change"] == "changed" {
		if !fieldMatches(e.Match["fields"], m["fields"]) {
			return false
		}
		rest := maps.Clone(e.Match)
		delete(rest, "fields")
		return subset(rest, m)
	}
	if !subset(e.Match, m) {
		return false
	}

	if e.Section == "setup" {
		for _, k := range []string{"a", "b"} {
			if canonical(e.Match[k]) != canonical(m[k]) {
				return false
			}
		}
	}
	return true
}

func fieldMatches(want, got any) bool {
	w, _ := want.([]any)
	g, _ := got.([]any)
	if len(w) != 1 || len(g) != 1 {
		return false
	}
	wf, gf := object(w[0]), object(g[0])
	if wf == nil || gf == nil {
		return false
	}
	for k, v := range wf {
		gv, ok := gf[k]
		if !ok || canonical(v) != canonical(gv) {
			return false
		}
	}
	return true
}

type ScenarioReport struct {
	Name   string
	Report *Report

	Outcome, StillOutcome *Finding
}

func (e *Expectations) Match(r *Report, scenario *Finding) *ExpectationResult {
	res, _ := e.MatchScenarios([]ScenarioReport{{Report: r, Outcome: scenario}})
	return res
}

type findingKey struct {
	section, first, second string
}

func indexFinding(section string, m map[string]any) (findingKey, bool) {
	key := findingKey{section: section}
	switch section {
	case "database":
		if m["key"] == nil {
			return key, false
		}
		key.first, _ = m["table"].(string)
		key.second = canonical(m["key"])
	case "files":
		key.first, _ = m["path"].(string)
	case "setup":
		key.first, _ = m["table"].(string)
	case "emails":
		key.first = canonical(object(m["a"])["to"])
		key.second = canonical(object(m["b"])["to"])
	case "sms", "calls", "responses", "blocked":
		field := "path"
		if section == "sms" {
			field = "To"
		} else if section == "blocked" {
			field = "host"
		}
		key.first, _ = object(m["a"])[field].(string)
		key.second, _ = object(m["b"])[field].(string)
	default:
		return key, false
	}
	return key, true
}

func (e *Expectations) MatchScenarios(scenarios []ScenarioReport) (*ExpectationResult, []*ExpectationResult) {
	return e.MatchCompared(scenarios, len(scenarios))
}

func (e *Expectations) MatchCompared(scenarios []ScenarioReport, selected int) (*ExpectationResult, []*ExpectationResult) {
	var findings []Finding
	compared := map[string]bool{}
	for _, s := range scenarios {
		compared[s.Name] = true
		found := s.Report.Findings()
		for _, o := range []*Finding{s.Outcome, s.StillOutcome} {
			if o != nil {
				found = append(found, Finding{Section: o.Section, Difference: jsonObject(o.Difference)})
			}
		}
		for _, f := range found {
			f.Scenario = s.Name
			findings = append(findings, f)
		}
	}
	res := &ExpectationResult{Expected: []ExpectedFinding{}, Unexpected: []Finding{}, Unmet: []UnmetExpectation{}}
	owner := make([]string, len(findings))
	approvals := make([]approval, len(findings))
	indices := make([]int, len(findings))
	exact := map[string][]int{}
	byIdentity := map[findingKey][]int{}
	needed := map[string]bool{}
	var needExact bool
	for _, rule := range e.rules {
		if rule.exact {
			needExact = true
		} else {
			needed[rule.Section] = true
		}
	}
	for i, f := range findings {
		indices[i] = i
		if needExact {
			approvals[i] = approvalOf(f)
			exact[approvals[i].keyless] = append(exact[approvals[i].keyless], i)
		}
		if needed[f.Section] {
			if k, ok := indexFinding(f.Section, f.Difference); ok {
				byIdentity[k] = append(byIdentity[k], i)
			}
		}
	}
	for _, rule := range e.rules {
		var fits, free []int
		var distinct, spans map[string]bool
		candidates := indices
		if rule.exact {
			candidates = exact[rule.approval.keyless]
		} else if k, ok := indexFinding(rule.Section, rule.Match); ok {
			candidates = byIdentity[k]
		}
		for _, i := range candidates {
			f := findings[i]
			if rule.Scenario != "" && rule.Scenario != f.Scenario {
				continue
			}
			if rule.matches(f, approvals[i]) {
				fits = append(fits, i)
				if !rule.exact {
					if distinct == nil {
						distinct = map[string]bool{}
						spans = map[string]bool{}
					}
					distinct[f.Scenario+"\x00"+canonical(f.Difference)] = true
					spans[f.Scenario] = true
				}
				if owner[i] == "" {
					free = append(free, i)
				}
			}
		}
		reason := ""
		if !rule.exact && len(distinct) > 1 && len(fits) > rule.Count {
			free = nil
			reason = fmt.Sprintf("ambiguous: fits %d different differences; add item identity or exact values", len(distinct))
			if len(spans) > 1 {
				reason += ", or name a scenario"
			}
		}
		n := min(rule.Count, len(free))
		for _, i := range free[:n] {
			owner[i] = rule.ID
			res.Expected = append(res.Expected, ExpectedFinding{rule.ID, findings[i]})
		}
		if n < rule.Count {
			switch {
			case reason != "":
			case len(fits) == 0 && rule.Scenario != "" && !compared[rule.Scenario]:
				reason = fmt.Sprintf("scenario %q was not compared", rule.Scenario)
			case len(fits) == 0:
				reason = "no matching difference"
			case len(free) < len(fits):
				var others []string
				for _, i := range fits {
					if owner[i] != "" && owner[i] != rule.ID && !slices.Contains(others, owner[i]) {
						others = append(others, owner[i])
					}
				}
				reason = fmt.Sprintf("%d of the %d matching differences went to other expectations: %s", len(fits)-len(free), len(fits), strings.Join(others, ", "))
			default:
				reason = "fewer matching differences than count"
			}
			res.Unmet = append(res.Unmet, UnmetExpectation{Expectation: rule.ID, Section: rule.Section, Match: withoutQuotedKeys(rule.Section, rule.Match), Remaining: rule.Count - n, Reason: reason, Scenario: rule.Scenario})
		}
	}
	for i, f := range findings {
		if owner[i] == "" {
			res.Unexpected = append(res.Unexpected, f)
		}
	}
	res.AsExpected = len(res.Unexpected) == 0 && len(res.Unmet) == 0
	if len(scenarios) == 1 && selected == 1 {
		untag(res)
		return res, []*ExpectationResult{res}
	}
	each := make([]*ExpectationResult, len(scenarios))
	index := map[string]int{}
	for i, s := range scenarios {
		each[i] = &ExpectationResult{Expected: []ExpectedFinding{}, Unexpected: []Finding{}, Unmet: []UnmetExpectation{}}
		index[s.Name] = i
	}
	for _, f := range res.Expected {
		share := each[index[f.Scenario]]
		share.Expected = append(share.Expected, f)
	}
	for _, f := range res.Unexpected {
		share := each[index[f.Scenario]]
		share.Unexpected = append(share.Unexpected, f)
	}
	for _, u := range res.Unmet {
		if i, ok := index[u.Scenario]; ok && u.Scenario != "" {
			each[i].Unmet = append(each[i].Unmet, u)
		}
	}
	for _, share := range each {
		untag(share)
		share.AsExpected = len(share.Unexpected) == 0 && len(share.Unmet) == 0
	}
	return res, each
}

func untag(r *ExpectationResult) {
	for i := range r.Expected {
		r.Expected[i].Scenario = ""
	}
	for i := range r.Unexpected {
		r.Unexpected[i].Scenario = ""
	}
}
