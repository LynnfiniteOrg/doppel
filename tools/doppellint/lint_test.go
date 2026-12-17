package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
)

func lint(t *testing.T, files ...string) []Finding {
	t.Helper()
	root := t.TempDir()
	for i := 0; i < len(files); i += 2 {
		path := filepath.Join(root, filepath.FromSlash(files[i]))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(files[i+1]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	findings, err := Check(root)
	if err != nil {
		t.Fatal(err)
	}
	return findings
}

func TestEachRuleCatchesRealPastMistake(t *testing.T) {
	cases := []struct {
		name, rule, wantFix string
		files               []string
	}{
		{"PR77_raw_os_Symlink_in_test", "symlinks", "symlink.Make", []string{
			"internal/files/bad_test.go", "package files\nimport (stdos \"os\"; \"testing\")\nfunc TestBad(t *testing.T) { stdos.Symlink(\"a\", \"b\") }\n"}},
		{"PR76_raw_exec_Command_aliased_in_engine", "rawexec", "internal/proc.Start", []string{
			"internal/engine/bad.go", "package engine\nimport osexec \"os/exec\"\nfunc bad() { _ = osexec.Command(\"node\", \"app.js\").Start() }\n"}},
		{"PR76_raw_exec_Cmd_literal_in_engine", "rawexec", "internal/proc.Start", []string{
			"internal/engine/bad.go", "package engine\nimport osexec \"os/exec\"\nfunc bad() { _ = (&osexec.Cmd{Path: \"node\"}).Start() }\n"}},
		{"PR76_npm_run_start_in_e2e", "rawexec", "internal/proc.Start", []string{
			"e2e/bad_test.go", "package e2e\nimport (\"os/exec\"; \"testing\")\nfunc TestBad(t *testing.T) { _ = exec.Command(\"npm\", \"run\", \"start\") }\n"}},
		{"live_httpfake_hardcoded_tmp_const_and_unix_suffix", "hardcodedtmp", "os.TempDir()", []string{
			"internal/fakes/httpfake/c_unix.go", "package httpfake\nconst scratch = \"/tmp/doppel-relay\"\n"}},
		{"PR1_sql_driver_import_outside_state", "stateimports", "internal/state.State", []string{
			"internal/engine/bad.go", "package engine\nimport _ \"modernc.org/sqlite\"\n"}},
		{"PR1_diff_transitive_driver_import", "stateimports", "transitive dependency", []string{
			"internal/diff/bad.go", "package diff\nimport _ \"github.com/LynnfiniteOrg/doppel/internal/state/adapters\"\n",
			"internal/state/adapters/adapters.go", "package adapters\nimport _ \"github.com/LynnfiniteOrg/doppel/internal/state/sqlite\"\n",
			"internal/state/sqlite/sqlite.go", "package sqlite\nimport _ \"modernc.org/sqlite\"\n"}},
		{"PR50_PR66_hardcoded_doppel_env_var", "doppelenv", "internal/envvars", []string{
			"internal/fakes/bad.go", "package fakes\nfunc bad(env map[string]string) { env[\"DOPPEL_FAKE_S3_URL\"] = \"http://127.0.0.1:1\" }\n"}},
		{"PR54_PR65_unhandled_report_section_not_fooled_by_comment", "reportsections", "Report.Findings()", []string{
			"internal/diff/report.go", "package diff\ntype Report struct {\n\tSMS []int `json:\"sms\"`\n\tWebhooks []int `json:\"webhooks\"`\n}\n",
			"internal/diff/expect.go", "package diff\n// TODO: \"webhooks\" are not handled yet.\nfunc sections() []string { return []string{\"sms\"} }\n"}},
		{"undocumented_error_code_outside_errors_section", "errorcodedocs", "docs/cli.md", []string{
			"internal/engine/errors.go", "package engine\ntype ErrorCode string\nconst ErrSecret = ErrorCode(\"secret_undocumented_code\")\n",
			"docs/cli.md", "# CLI\n\n## Errors\n\n| `usage` | ok |\n\n## Other\n\nMention `secret_undocumented_code` elsewhere.\n"}},
		{"PR50_PR55_check_result_schema_drift", "checkschema", "CheckResultFields", []string{
			"internal/engine/check.go", "package engine\ntype CheckResult struct {\n\tChanged bool `json:\"changed\"`\n\tNewField string `json:\"new_field\"`\n}\n",
			"internal/diff/expect.go", "package diff\nvar CheckResultFields = []string{\"changed\"}\n"}},
		{"model_imports_engine", "modelimports", "independent", []string{
			"internal/models/bad_test.go", "package models\nimport _ \"github.com/LynnfiniteOrg/doppel/internal/engine\"\n"}},
		{"model_missing_replay_and_holds", "modelconventions", "FixedProtocolHolds", []string{
			"internal/models/proto_test.go", "package models\nfunc runProtoModel(x int) int { return x }\n"}},
		{"fake_uses_time_now_and_math_rand", "fakedeterminism", "h.Clock()", []string{
			"internal/fakes/pager/pager.go", "package pager\nimport (\n\t\"math/rand\"\n\t\"time\"\n)\nfunc bad() any { return time.Now().Add(time.Duration(rand.Int())) }\n"}},
		{"fake_reads_request_tls", "fakedeterminism", "TLS session state", []string{
			"internal/fakes/pager/pager.go", "package pager\nimport \"net/http\"\nfunc bad(r *http.Request) bool { return r.TLS != nil }\n"}},
		{"non_test_shell_out", "noshellout", "Go standard library", []string{
			"internal/engine/bad.go", "package engine\nimport \"github.com/LynnfiniteOrg/doppel/internal/proc\"\nfunc bad() { _, _ = proc.Start([]string{\"sh\", \"-c\", \"echo hi\"}, \".\", nil, nil, nil) }\n"}},
		{"core_imports_demo_path", "nodemoimport", "examples/booking", []string{
			"internal/engine/bad.go", "package engine\nconst p = \"examples/booking/doppel.json\"\n"}},
		{"e2e_test_mutates_process_env", "e2eparallel_env", "per command/process", []string{
			"e2e/bad_test.go", "package e2e\nimport (\n\t\"os\"\n\t\"testing\"\n)\nfunc TestBad(t *testing.T) { os.Setenv(\"X\", \"1\") }\n"}},
		{"cli_handler_bypasses_json", "clijson", "c.print or c.announce", []string{
			"internal/cli/cli.go", "package cli\nimport \"context\"\ntype cmd struct{ stdout any }\nconst usage = \"doppel version\"\nvar commands = map[string]func(*cmd, context.Context, []string) int{\"version\": (*cmd).version}\nfunc (c *cmd) version(_ context.Context, _ []string) int { return 0 }\n"}},
		{"cli_missing_from_usage_and_docs", "clidocs", "docs/cli.md", []string{
			"internal/cli/cli.go", "package cli\nimport \"context\"\ntype cmd struct{}\nconst usage = \"doppel\"\nvar commands = map[string]func(*cmd, context.Context, []string) int{\"rename\": (*cmd).rename}\nfunc (c *cmd) rename(_ context.Context, _ []string) int { return 0 }\n",
			"docs/cli.md", "# CLI\n"}},
		{"stale_error_code_in_docs", "errorcodedocs", "remove stale error code", []string{
			"internal/engine/errors.go", "package engine\ntype ErrorCode string\nconst ErrUsage = ErrorCode(\"usage\")\n",
			"docs/cli.md", "# CLI\n\n## Errors\n\n| `usage` | ok |\n| `ghost_code` | removed |\n"}},
		{"fake_missing_doc_page_and_config_row", "fakedocs", "docs/fakes/pager.md", []string{
			"internal/fakes/registry.go", "package fakes\nimport \"github.com/LynnfiniteOrg/doppel/internal/fakes/pager\"\nvar registered = []any{pager.Kind}\n",
			"internal/fakes/pager/kind.go", "package pager\nvar Kind = struct{ Name string }{Name: \"pager\"}\n",
			"docs/config.md", "# Config\n\n## Fakes\n\n| Key |\n|---|\n",
			"docs/fakes/keep.md", "# keep\n"}},
		{"e2e_missing_command_coverage", "e2ecoverage", "doppel rename", []string{
			"internal/cli/cli.go", "package cli\nimport \"context\"\ntype cmd struct{}\nconst usage = \"doppel rename\"\nvar commands = map[string]func(*cmd, context.Context, []string) int{\"rename\": (*cmd).rename}\nfunc (c *cmd) rename(_ context.Context, _ []string) int { return 0 }\n",
			"e2e/other_test.go", "package e2e\nimport \"testing\"\nfunc TestOther(t *testing.T) {}\n"}},
		{"broken_markdown_link", "mdlinks", "docs/guide.md", []string{
			"docs/guide.md", "# Guide\nSee [missing](missing.md).\n"}},
		{"personal_hostname", "forbiddenrefs", "replace the hostname", []string{
			"AGENTS.md", "Run tests on LAPTOP-EXAMPLE.\n"}},
		{"fake_hygiene_missing_stray_and_activity", "fakehygiene", "rec.AddStray", []string{
			"internal/fakes/registry.go", "package fakes\nimport \"github.com/LynnfiniteOrg/doppel/internal/fakes/pager\"\nvar registered = []any{pager.Kind}\n",
			"internal/fakes/pager/kind.go", "package pager\nvar Kind = struct{ Name string; Start any }{Name: \"pager\", Start: start}\nfunc start() {}\n"}},
		{"fake_hygiene_activity_without_begin", "fakehygiene", "h.Activity.Begin", []string{
			"internal/fakes/registry.go", "package fakes\nimport \"github.com/LynnfiniteOrg/doppel/internal/fakes/pager\"\nvar registered = []any{pager.Kind}\n",
			"internal/fakes/pager/kind.go", "package pager\nvar Kind = struct{ Name string; Start any }{Name: \"pager\", Start: start}\nfunc start(h any) { _ = h.Activity; rec.AddStray(nil) }\n"}},
		{"fake_hygiene_unrelated_tx_begin_rejected", "fakehygiene", "h.Activity.Begin", []string{
			"internal/fakes/registry.go", "package fakes\nimport \"github.com/LynnfiniteOrg/doppel/internal/fakes/pager\"\nvar registered = []any{pager.Kind}\n",
			"internal/fakes/pager/kind.go", "package pager\nvar Kind = struct{ Name string; Start any }{Name: \"pager\", Start: start}\nfunc start(h any, tx any) { _ = h.Activity; tx.Begin(); rec.AddStray(nil) }\n"}},
		{"fake_hygiene_secret_in_entries", "fakehygiene", "omit credential and secret fields", []string{
			"internal/fakes/registry.go", "package fakes\nimport \"github.com/LynnfiniteOrg/doppel/internal/fakes/pager\"\nvar registered = []any{pager.Kind}\n",
			"internal/fakes/pager/kind.go", "package pager\nvar Kind = struct{ Name string }{Name: \"pager\"}\nfunc entries() map[string]any { return map[string]any{\"routing_key\": \"raw\"} }\n"}},
		{"fake_hygiene_secret_in_helper_and_index_assign", "fakehygiene", "omit credential and secret fields", []string{
			"internal/fakes/registry.go", "package fakes\nimport \"github.com/LynnfiniteOrg/doppel/internal/fakes/pager\"\nvar registered = []any{pager.Kind}\n",
			"internal/fakes/pager/kind.go", "package pager\nvar Kind = struct{ Name string }{Name: \"pager\"}\nfunc entries() map[string]any { return helper() }\nfunc helper() map[string]any { m := map[string]any{}; m[\"secret\"] = \"raw\"; return m }\n"}},
		{"fake_hygiene_unredacted_substring_rejected", "fakehygiene", "omit credential and secret fields", []string{
			"internal/fakes/registry.go", "package fakes\nimport \"github.com/LynnfiniteOrg/doppel/internal/fakes/pager\"\nvar registered = []any{pager.Kind}\n",
			"internal/fakes/pager/kind.go", "package pager\nvar Kind = struct{ Name string }{Name: \"pager\"}\nfunc entries() map[string]any { return map[string]any{\"api_key\": \"sk_live_unredacted\"} }\n"}},
		{"fake_hygiene_method_value_entries", "fakehygiene", "omit credential and secret fields", []string{
			"internal/fakes/registry.go", "package fakes\nimport \"github.com/LynnfiniteOrg/doppel/internal/fakes/pager\"\nvar registered = []any{pager.Kind}\n",
			"internal/fakes/pager/kind.go", "package pager\ntype srv struct{}\nvar s = &srv{}\nvar Kind = struct{ Name string; Entries any }{Name: \"pager\", Entries: s.list}\nfunc (*srv) list() map[string]any { return map[string]any{\"api_key\": \"live\"} }\n"}},
		{"forkmove_without_snapshot_lock", "forkmove_snaplock", "lockSnapshot", []string{
			"internal/engine/rename.go", "package engine\ntype Project struct{}\nfunc (p *Project) forkDir(n string) string { return n }\nfunc moveAway(a, b string) error { return nil }\nfunc (p *Project) bad(a, b string) error { return moveAway(p.forkDir(a), p.forkDir(b)) }\n"}},
		{"forkmove_bypass_same_file_other_func", "forkmove_snaplock", "lockSnapshot", []string{
			"internal/engine/rename.go", "package engine\ntype Project struct{}\nfunc (p *Project) forkDir(n string) string { return n }\nfunc (p *Project) lockSnapshot(s string) {}\nfunc moveAway(a, b string) error { return nil }\nfunc (p *Project) other() { p.lockSnapshot(\"base\") }\nfunc (p *Project) bad(a, b string) error { src, dst := p.forkDir(a), p.forkDir(b); return moveAway(src, dst) }\n"}},
		{"forkmove_unexported_helper_unlocked_caller", "forkmove_snaplock", "lockSnapshot", []string{
			"internal/engine/rename.go", "package engine\ntype Project struct{}\nfunc (p *Project) forkDir(n string) string { return n }\nfunc moveAway(a, b string) error { return nil }\nfunc (p *Project) moveHelper(a, b string) error { return moveAway(p.forkDir(a), p.forkDir(b)) }\nfunc (p *Project) Unprotected(a, b string) error { return p.moveHelper(a, b) }\n"}},
		{"forkmove_lock_after_move", "forkmove_snaplock", "lockSnapshot", []string{
			"internal/engine/rename.go", "package engine\ntype Project struct{}\nfunc (p *Project) forkDir(n string) string { return n }\nfunc (p *Project) lockSnapshot(s string) {}\nfunc moveAway(a, b string) error { return nil }\nfunc (p *Project) bad(a, b string) error { err := moveAway(p.forkDir(a), p.forkDir(b)); p.lockSnapshot(\"base\"); return err }\n"}},
		{"forkmove_aliased_os_rename", "forkmove_snaplock", "lockSnapshot", []string{
			"internal/engine/rename.go", "package engine\nimport stdos \"os\"\ntype Project struct{}\nfunc (p *Project) forkDir(n string) string { return n }\nfunc (p *Project) bad(a, b string) error { return stdos.Rename(p.forkDir(a), p.forkDir(b)) }\n"}},
		{"forkmove_dst_only_from_stage", "forkmove_snaplock", "lockSnapshot", []string{
			"internal/engine/rename.go", "package engine\ntype Project struct{}\nfunc (p *Project) forkDir(n string) string { return n }\nfunc moveAway(a, b string) error { return nil }\nfunc (p *Project) bad(stage, b string) error { return moveAway(stage, p.forkDir(b)) }\n"}},
		{"forkmove_two_hop_windows_case_rename", "forkmove_snaplock", "lockSnapshot", []string{
			"internal/engine/rename.go", "package engine\ntype Project struct{}\nfunc (p *Project) forkDir(n string) string { return n }\nfunc moveAway(a, b string) error { return nil }\nfunc (p *Project) bad(a, b, tmp string) error { if err := moveAway(p.forkDir(a), tmp); err != nil { return err }; return moveAway(tmp, p.forkDir(b)) }\n"}},
		{"forkmove_caller_locks_after_helper_call", "forkmove_snaplock", "lockSnapshot", []string{
			"internal/engine/rename.go", "package engine\ntype Project struct{}\nfunc (p *Project) forkDir(n string) string { return n }\nfunc (p *Project) lockSnapshot(s string) {}\nfunc moveAway(a, b string) error { return nil }\nfunc (p *Project) moveHelper(a, b string) error { return moveAway(p.forkDir(a), p.forkDir(b)) }\nfunc (p *Project) Bad(a, b string) error { err := p.moveHelper(a, b); p.lockSnapshot(\"base\"); return err }\n"}},
		{"forkmove_param_forwarded_helper", "forkmove_snaplock", "lockSnapshot", []string{
			"internal/engine/rename.go", "package engine\ntype Project struct{}\nfunc (p *Project) forkDir(n string) string { return n }\nfunc moveAway(a, b string) error { return nil }\nfunc mv(src, dst string) error { return moveAway(src, dst) }\nfunc (p *Project) Bad(a, b string) error { return mv(p.forkDir(a), p.forkDir(b)) }\n"}},
		{"testrigor_discarded_run_coordinated_err", "testrigor", "runCoordinated", []string{
			"internal/engine/race_test.go", "package engine\nimport \"testing\"\nfunc TestRace(t *testing.T) { _, _ = p.runCoordinated(nil) }\n"}},
		{"testrigor_bare_run_coordinated_stmt", "testrigor", "runCoordinated", []string{
			"internal/engine/race_test.go", "package engine\nimport \"testing\"\nfunc TestRace(t *testing.T) { p.runCoordinated(nil) }\n"}},
		{"testrigor_go_run_coordinated_stmt", "testrigor", "runCoordinated", []string{
			"internal/engine/race_test.go", "package engine\nimport \"testing\"\nfunc TestRace(t *testing.T) { go p.runCoordinated(nil) }\n"}},
		{"testrigor_defer_run_coordinated", "testrigor", "runCoordinated", []string{
			"internal/engine/race_test.go", "package engine\nimport \"testing\"\nfunc TestRace(t *testing.T) { defer p.runCoordinated(nil) }\n"}},
		{"testrigor_dummy_discard_run_coordinated_err", "testrigor", "runCoordinated", []string{
			"internal/engine/race_test.go", "package engine\nimport \"testing\"\nfunc TestRace(t *testing.T) { _, err := p.runCoordinated(nil); _ = err }\n"}},
		{"testrigor_setup_err_then_discard", "testrigor", "runCoordinated", []string{
			"internal/engine/race_test.go", "package engine\nimport \"testing\"\nfunc TestRace(t *testing.T) { if err := setup(); err != nil { t.Fatal(err) }; _, err := p.runCoordinated(nil); _ = err }\n"}},
		{"testrigor_two_calls_reusing_err_discard", "testrigor", "runCoordinated", []string{
			"internal/engine/race_test.go", "package engine\nimport \"testing\"\nfunc TestRace(t *testing.T) { _, err := p.runCoordinated(nil); _, err = p.runCoordinated(nil); _ = err }\n"}},
		{"testrigor_two_calls_first_overwritten_before_check", "testrigor", "runCoordinated", []string{
			"internal/engine/race_test.go", "package engine\nimport \"testing\"\nfunc TestRace(t *testing.T) { _, err := p.runCoordinated(nil); _, err = p.runCoordinated(nil); if err != nil { t.Fatal(err) } }\n"}},
		{"testrigor_goroutine_overwrite_before_outer_check", "testrigor", "runCoordinated", []string{
			"internal/engine/race_test.go", "package engine\nimport \"testing\"\nfunc TestRace(t *testing.T) { var err error; go func() { _, err = p.runCoordinated(nil); _, err = p.runCoordinated(nil) }(); if err != nil { t.Fatal(err) } }\n"}},
		{"testrigor_block_overwrite_before_outer_check", "testrigor", "runCoordinated", []string{
			"internal/engine/race_test.go", "package engine\nimport \"testing\"\nfunc TestRace(t *testing.T) { var err error; { _, err = p.runCoordinated(nil); err = nil }; if err != nil { t.Fatal(err) } }\n"}},
		{"testrigor_outer_captured_with_setup_err", "testrigor", "runCoordinated", []string{
			"internal/engine/race_test.go", "package engine\nimport \"testing\"\nfunc TestRace(t *testing.T) { if err := setup(); err != nil { t.Fatal(err) }; var err error; go func() { _, err = p.runCoordinated(nil) }(); _ = err }\n"}},
		{"testrigor_goroutine_discard_run_coordinated_err", "testrigor", "runCoordinated", []string{
			"internal/engine/race_test.go", "package engine\nimport \"testing\"\nfunc TestRace(t *testing.T) { var err error; go func() { _, err = p.runCoordinated(nil) }(); _ = err }\n"}},
		{"nilmap_unmarshal_without_nil_guard", "nilmap_unmarshal", "json.Unmarshal", []string{
			"internal/fakes/pager/pager.go", "package pager\nimport \"encoding/json\"\nfunc handle(raw []byte) { var m map[string]any; _ = json.Unmarshal(raw, &m); m[\"routing_key\"] = \"x\" }\n"}},
		{"nilmap_readjson_without_nil_guard", "nilmap_unmarshal", "json.Unmarshal", []string{
			"internal/engine/rename.go", "package engine\nfunc readJSON(p string, v any) error { return nil }\nfunc handle(p string) { var m map[string]any; _ = readJSON(p, &m); m[\"fork\"] = \"b\" }\n"}},
		{"nilmap_decoder_decode_without_nil_guard", "nilmap_unmarshal", "json.Unmarshal", []string{
			"internal/fakes/pager/pager.go", "package pager\nimport (\"encoding/json\"; \"io\")\nfunc handle(r io.Reader) { var m map[string]any; _ = json.NewDecoder(r).Decode(&m); m[\"k\"] = \"v\" }\n"}},
		{"nilmap_preinit_unmarshal_without_nil_guard", "nilmap_unmarshal", "json.Unmarshal", []string{
			"internal/fakes/pager/pager.go", "package pager\nimport \"encoding/json\"\nfunc handle(raw []byte) { m := map[string]any{}; _ = json.Unmarshal(raw, &m); m[\"k\"] = \"v\" }\n"}},
		{"nilmap_closure_write_without_nil_guard", "nilmap_unmarshal", "json.Unmarshal", []string{
			"internal/fakes/pager/pager.go", "package pager\nimport \"encoding/json\"\nfunc handle(raw []byte) { var m map[string]any; _ = json.Unmarshal(raw, &m); fn := func() { m[\"k\"] = \"v\" }; fn() }\n"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := lint(t, tc.files...)
			if !slices.ContainsFunc(findings, func(f Finding) bool { return f.Rule == tc.rule && strings.Contains(f.Fix, tc.wantFix) }) {
				t.Fatalf("expected rule %q with fix mentioning %q; got %+v", tc.rule, tc.wantFix, findings)
			}
		})
	}
}

func TestNegativeCasesConditionCToleratesAbsentDocs(t *testing.T) {
	findings := lint(t,
		"go.mod", "module github.com/LynnfiniteOrg/doppel\n",
		"internal/diff/report.go", "package diff\ntype Report struct{ Calls []int `json:\"calls\"` }\n",
		"internal/diff/expect.go", "package diff\nvar CheckResultFields = []string{\"changed\"}\nvar ScenarioCheckResultFields = []string{\"name\"}\nfunc sections() []string { return []string{\"calls\"} }\n",
		"internal/engine/check.go", "package engine\ntype CheckResult struct{ Changed bool `json:\"changed\"` }\ntype ScenarioCheckResult struct{ Name string `json:\"name\"` }\n",
		"internal/engine/errors.go", "package engine\ntype ErrorCode string\nconst ErrUsage = ErrorCode(\"usage\")\n",
		"internal/cli/cli.go", "package cli\nimport \"context\"\ntype cmd struct{}\nconst usage = \"doppel version\"\nvar commands = map[string]func(*cmd, context.Context, []string) int{\"version\": (*cmd).version}\nfunc (c *cmd) version(_ context.Context, _ []string) int { c.print(); return 0 }\nfunc (c *cmd) print() {}\n",
		"internal/fakes/registry.go", "package fakes\nimport \"github.com/LynnfiniteOrg/doppel/internal/fakes/stripe\"\nvar registered = []any{stripe.Kind}\n",
		"internal/fakes/stripe/kind.go", "package stripe\nvar Kind = struct{ Name string }{Name: \"stripe\"}\n",
		"e2e/version_test.go", "package e2e\nimport \"testing\"\nfunc TestV(t *testing.T) { _ = \"version\"; _ = \"stripe\" }\n",
		"AGENTS.md", "# doppel\nUse synthetic fixtures.\n",
	)
	if len(findings) != 0 {
		t.Fatalf("expected 0 findings with absent docs, got %+v", findings)
	}
}

func TestNoCommentsStrictDirectivesAndBypasses(t *testing.T) {
	findings := lint(t, "internal/engine/strict.go", `//go:build linux
// +build linux

// Code generated by tool. DO NOT EDIT.
package engine

//go: fake bypass comment
//go:note another bypass
// +build linux
/* block comment */
func ok() {
	_ = 1 // trailing comment
}
`)
	var lines []int
	for _, f := range findings {
		if f.Rule == "nocomments" {
			lines = append(lines, f.Line)
		}
	}
	if want := []int{7, 8, 9, 10, 12}; !slices.Equal(lines, want) {
		t.Fatalf("nocomments lines = %v, want %v (findings: %+v)", lines, want, findings)
	}
}

func TestNegativeCasesAllowLegitimatePatterns(t *testing.T) {
	cases := []struct {
		name  string
		files []string
	}{
		{"valid_directives_and_example_output", []string{"internal/engine/example_test.go",
			"//go:build linux\n// +build linux\n\npackage engine\n\nimport \"fmt\"\n\nfunc ExampleOk() {\n\tfmt.Println(\"hi\")\n\t// Output:\n\t// hi\n}\n"}},
		{"tmp_in_unix_only_file", []string{"e2e/fs_unix_test.go", "//go:build linux || darwin\n\npackage e2e\nconst p = \"/tmp/ok\"\n"}},
		{"exec_and_tmp_in_container_package", []string{"internal/container/docker.go",
			"package container\nimport \"os/exec\"\nfunc mount() { _ = exec.Command(\"docker\", \"run\", \"--tmpfs\", \"/tmp\") }\n"}},
		{"doppel_internal_env", []string{"internal/engine/internal_env.go",
			"package engine\nimport \"os\"\nfunc ok() string { return os.Getenv(\"DOPPEL_INTERNAL_HOST_PID\") }\n"}},
		{"hidden_directory_skipped", []string{".claude/worktrees/x/broken.go", "not valid go"}},
		{"forkmove_with_snapshot_lock", []string{"internal/engine/rename.go",
			"package engine\ntype Project struct{}\nfunc (p *Project) forkDir(n string) string { return n }\nfunc (p *Project) lockSnapshot(s string) {}\nfunc moveAway(a, b string) error { return nil }\nfunc (p *Project) ok(a, b string) error { p.lockSnapshot(\"base\"); return moveAway(p.forkDir(a), p.forkDir(b)) }\n"}},
		{"forkmove_to_trash_allowed", []string{"internal/engine/store.go",
			"package engine\ntype Project struct{}\nfunc (p *Project) forkDir(n string) string { return n }\nfunc moveAway(a, b string) error { return nil }\nfunc (p *Project) rm(a, trash string) error { return moveAway(p.forkDir(a), trash) }\n"}},
		{"forkmove_via_locked_caller_allowed", []string{
			"internal/engine/rename.go", "package engine\ntype Project struct{}\nfunc (p *Project) forkDir(n string) string { return n }\nfunc (p *Project) lockSnapshot(s string) {}\nfunc moveAway(a, b string) error { return nil }\nfunc (p *Project) renameLocked(a, b string) error { return moveAway(p.forkDir(a), p.forkDir(b)) }\nfunc (p *Project) Rename(a, b string) error { p.lockSnapshot(\"base\"); return p.renameLocked(a, b) }\n"}},
		{"testrigor_checked_run_coordinated_err", []string{"internal/engine/race_test.go",
			"package engine\nimport \"testing\"\nfunc TestRace(t *testing.T) { if _, err := p.runCoordinated(nil); err != nil { t.Fatal(err) } }\n"}},
		{"fakehygiene_redacted_placeholder_allowed", []string{
			"internal/fakes/registry.go", "package fakes\nimport \"github.com/LynnfiniteOrg/doppel/internal/fakes/pager\"\nvar registered = []any{pager.Kind}\n",
			"internal/fakes/pager/kind.go", "package pager\nvar Kind = struct{ Name string }{Name: \"pager\"}\nfunc entries() map[string]any { m := map[string]any{\"routing_key\": \"[redacted]\"}; m[\"secret\"] = \"***\"; return m }\n"}},
		{"nilmap_unmarshal_with_nil_guard_allowed", []string{
			"internal/fakes/pager/pager.go", "package pager\nimport \"encoding/json\"\nfunc handle(raw []byte) { var m map[string]any; _ = json.Unmarshal(raw, &m); if m == nil { m = map[string]any{} }; m[\"routing_key\"] = \"x\" }\n"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if findings := lint(t, tc.files...); len(findings) != 0 {
				t.Fatalf("expected 0 findings, got %+v", findings)
			}
		})
	}
}

func TestCLIJSONContractAndExitCodes(t *testing.T) {
	root := t.TempDir()
	runJSON := func(wantExit int, args ...string) (resp struct {
		OK       bool      `json:"ok"`
		Findings []Finding `json:"findings"`
		Error    cliError  `json:"error"`
	}) {
		t.Helper()
		var out, errBuf bytes.Buffer
		if code := run(args, &out, &errBuf); code != wantExit {
			t.Fatalf("run %v exit %d, want %d: %s %s", args, code, wantExit, out.String(), errBuf.String())
		}
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
			t.Fatalf("invalid JSON %q: %v", out.String(), err)
		}
		return resp
	}
	write := func(rel, content string) {
		if err := os.MkdirAll(filepath.Join(root, "internal", "engine"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("internal/engine/clean.go", "package engine\n")
	if r := runJSON(0, root, "--json"); !r.OK || r.Findings == nil || len(r.Findings) != 0 {
		t.Fatalf("unexpected clean JSON: %+v", r)
	}
	if r := runJSON(2, "--json", "--bogus"); r.OK || r.Error.Code != "usage" {
		t.Fatalf("unexpected error JSON: %+v", r)
	}
	write("internal/engine/bad.go", "package engine\nimport _ \"modernc.org/sqlite\"\n")
	if r := runJSON(1, root, "--json"); r.OK || len(r.Findings) != 1 {
		t.Fatalf("unexpected finding JSON: %+v", r)
	}
}

func TestRepoPassesDoppelLint(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	findings, err := Check(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		t.Error(f.String())
	}
}

func TestSecretEntryKeysMatchFakePackage(t *testing.T) {
	want := map[string]bool{}
	for _, k := range fake.SecretFields() {
		want[k] = true
	}
	if len(secretEntryKeys) != len(want) {
		t.Fatalf("secretEntryKeys=%v, want %v", secretEntryKeys, want)
	}
	for k := range want {
		if !secretEntryKeys[k] {
			t.Fatalf("secretEntryKeys missing %q from fake.SecretFields()", k)
		}
	}
}
