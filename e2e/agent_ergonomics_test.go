package e2e

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
)

func TestAgentWorkflowSummaryCoverageAndExpect(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		same := appCopy(t, "", "", "")

		rawSame, codeSame := e.doppel("check", "--scenario", "all", "--code", same)
		if codeSame != 0 {
			t.Fatalf("same-code check --scenario all exit=%d\n%s", codeSame, rawSame)
		}
		var sameChk engine.CheckResult
		if err := json.Unmarshal(rawSame, &sameChk); err != nil {
			t.Fatalf("unmarshal same check: %v\n%s", err, rawSame)
		}
		if sameChk.Changed {
			t.Fatalf("same code reported Changed=true:\n%s", rawSame)
		}
		if sameChk.Summary == nil || sameChk.Summary.Total != 0 {
			t.Fatalf("same Summary = %+v, want Total=0", sameChk.Summary)
		}
		if sameChk.Coverage == nil || !sameChk.Coverage.TablesObserved {
			t.Fatalf("same Coverage = %+v, want non-nil with TablesObserved=true", sameChk.Coverage)
		}
		if len(sameChk.Scenarios) != 2 {
			t.Fatalf("len(Scenarios) = %d, want 2", len(sameChk.Scenarios))
		}
		for _, sc := range sameChk.Scenarios {
			if sc.Summary == nil || sc.Summary.Total != 0 {
				t.Fatalf("scenario %s Summary = %+v, want Total=0", sc.Name, sc.Summary)
			}
			if sc.Coverage == nil {
				t.Fatalf("scenario %s Coverage = nil", sc.Name)
			}
		}

		wantEndpoints := []string{
			"POST /users",
			"GET /slots",
			"POST /bookings",
			"POST /bookings/:id/pay",
			"GET /bookings/:id",
			"POST /bookings/:id/cancel",
		}
		gotEndpoints := map[string]int{}
		for _, ep := range sameChk.Coverage.Endpoints {
			key := ep.Method + " " + ep.Path
			gotEndpoints[key] = ep.Count
		}
		for _, want := range wantEndpoints {
			if gotEndpoints[want] < 1 {
				t.Fatalf("Coverage.Endpoints missing %q (got %v)", want, gotEndpoints)
			}
		}

		writtenTables := map[string]engine.TableCoverage{}
		for _, tbl := range sameChk.Coverage.Tables {
			writtenTables[tbl.Name] = tbl
		}
		for _, name := range []string{"users", "slots", "bookings", "sms_messages"} {
			if _, ok := writtenTables[name]; !ok {
				t.Fatalf("Coverage.Tables missing %q (got %+v)", name, sameChk.Coverage.Tables)
			}
		}
		if !slices.Contains(sameChk.Coverage.UntouchedTables, "rooms") {
			t.Fatalf("UntouchedTables = %v, want rooms included", sameChk.Coverage.UntouchedTables)
		}

		seenFakes := map[string]int{}
		for _, fc := range sameChk.Coverage.Fakes {
			seenFakes[fc.Name] = fc.Requests + fc.Webhooks
		}
		for _, name := range []string{"stripe", "mail", "sms", "s3"} {
			if seenFakes[name] < 1 {
				t.Fatalf("Coverage.Fakes missing exercised fake %q (got %+v)", name, sameChk.Coverage.Fakes)
			}
		}
		if len(sameChk.Coverage.UnusedFakes) != 0 {
			t.Fatalf("UnusedFakes = %v, want empty", sameChk.Coverage.UnusedFakes)
		}

		covFork := e.fork("base", "cov-run").Name
		runRaw, runCode := e.doppel("run", covFork, "--scenario", "default")
		if runCode != 0 {
			t.Fatalf("run exit=%d\n%s", runCode, runRaw)
		}
		var runRes engine.RunResult
		if err := json.Unmarshal(runRaw, &runRes); err != nil {
			t.Fatalf("unmarshal run: %v\n%s", err, runRaw)
		}
		if runRes.Coverage == nil || !runRes.Coverage.TablesObserved {
			t.Fatalf("run Coverage = %+v, want non-nil with TablesObserved=true", runRes.Coverage)
		}
		if !slices.Contains(runRes.Coverage.UntouchedTables, "rooms") {
			t.Fatalf("run UntouchedTables = %v, want rooms", runRes.Coverage.UntouchedTables)
		}

		covTextFork := e.fork("base", "cov-run-text").Name
		cfgPath := filepath.Join(e.app, b.config)
		runTextOut, runTextErr, runTextCode := runBin(t, "", e.extras, "run", covTextFork, "--scenario", "default", "--config", cfgPath, "--store", e.store)
		if runTextCode != 0 {
			t.Fatalf("text run exit=%d\nstdout:\n%s\nstderr:\n%s", runTextCode, runTextOut, runTextErr)
		}
		if !strings.Contains(string(runTextOut), "coverage endpoints:") || !strings.Contains(string(runTextOut), "coverage untouched tables:") {
			t.Fatalf("human run output missing coverage section:\n%s", runTextOut)
		}

		covMDFork := e.fork("base", "cov-run-md").Name
		runMDOut, runMDErr, runMDCode := runBin(t, "", e.extras, "run", covMDFork, "--scenario", "default", "--config", cfgPath, "--store", e.store, "--format", "markdown")
		if runMDCode != 0 {
			t.Fatalf("markdown run exit=%d\nstdout:\n%s\nstderr:\n%s", runMDCode, runMDOut, runMDErr)
		}
		if !strings.Contains(string(runMDOut), "**Run passed.**") || !strings.Contains(string(runMDOut), "## Coverage") || !strings.Contains(string(runMDOut), "- **Untouched tables:** rooms") {
			t.Fatalf("markdown run output missing coverage:\n%s", runMDOut)
		}

		buggy := appCopy(t, "src/server.ts",
			"await stripe.refunds.create({ payment_intent: String(booking.payment_intent_id) });",
			"")
		serverTS := filepath.Join(buggy, "src", "server.ts")
		serverBytes, err := os.ReadFile(serverTS)
		if err != nil {
			t.Fatal(err)
		}
		replacedSlots := strings.Replace(string(serverBytes), "SET status = 'open'", "SET status = status", 1)
		if replacedSlots == string(serverBytes) {
			t.Fatalf("failed to patch slot update in %s", serverTS)
		}
		if err := os.WriteFile(serverTS, []byte(replacedSlots), 0o644); err != nil {
			t.Fatal(err)
		}
		rawBug, codeBug := e.doppel("check", "--code", buggy)
		if codeBug != 1 {
			t.Fatalf("buggy check exit=%d, want 1\n%s", codeBug, rawBug)
		}
		var bugChk engine.CheckResult
		if err := json.Unmarshal(rawBug, &bugChk); err != nil {
			t.Fatalf("unmarshal buggy check: %v\n%s", err, rawBug)
		}
		if !bugChk.Changed || bugChk.Diff == nil || bugChk.Diff.Equal {
			t.Fatalf("expected changed=true on buggy check")
		}
		if bugChk.Summary == nil || bugChk.Summary.Total == 0 || len(bugChk.Summary.Top) == 0 {
			t.Fatalf("buggy Summary = %+v, want non-empty Top", bugChk.Summary)
		}
		prioOrder := map[string]int{"critical": 0, "high": 1, "medium": 2}
		hasStripe := false
		hasSlots := false
		for i, item := range bugChk.Summary.Top {
			if item.Rank != i+1 {
				t.Fatalf("Summary.Top[%d].Rank = %d, want %d", i, item.Rank, i+1)
			}
			if i > 0 && prioOrder[item.Priority] < prioOrder[bugChk.Summary.Top[i-1].Priority] {
				t.Fatalf("Summary.Top not monotonic in priority: %+v", bugChk.Summary.Top)
			}
			if item.Section == "calls" && strings.Contains(strings.ToLower(item.Target), "stripe") {
				hasStripe = true
			}
			if item.Section == "database" && item.Target == "slots" {
				hasSlots = true
			}
		}
		if !hasStripe || !hasSlots {
			t.Fatalf("buggy Summary.Top missing expected stripe/slots changes: %+v", bugChk.Summary.Top)
		}

		md1, mdErr1, mdCode1 := runBin(t, "", e.extras, "check", "--config", cfgPath, "--store", e.store, "--code", buggy, "--format", "markdown")
		if mdCode1 != 1 {
			t.Fatalf("markdown check #1 exit=%d, want 1\nstdout:\n%s\nstderr:\n%s", mdCode1, md1, mdErr1)
		}
		md2, mdErr2, mdCode2 := runBin(t, "", e.extras, "check", "--config", cfgPath, "--store", e.store, "--code", buggy, "--format", "markdown")
		if mdCode2 != 1 {
			t.Fatalf("markdown check #2 exit=%d, want 1\nstdout:\n%s\nstderr:\n%s", mdCode2, md2, mdErr2)
		}
		if !bytes.Equal(md1, md2) {
			t.Fatalf("markdown output not deterministic:\n--- run 1 ---\n%s\n--- run 2 ---\n%s", md1, md2)
		}
		mdStr := string(md1)
		if !strings.Contains(mdStr, "## Summary") || !strings.Contains(mdStr, "1. **[high]**") || !strings.Contains(mdStr, "## Coverage") {
			t.Fatalf("markdown output missing Summary/Coverage sections:\n%s", mdStr)
		}

		txtOut, txtErr, txtCode := runBin(t, "", e.extras, "check", "--config", cfgPath, "--store", e.store, "--code", buggy, "--format", "text")
		if txtCode != 1 {
			t.Fatalf("text check exit=%d, want 1\nstdout:\n%s\nstderr:\n%s", txtCode, txtOut, txtErr)
		}
		if !strings.Contains(string(txtOut), "\nsummary\n") || !strings.Contains(string(txtOut), "coverage endpoints:") {
			t.Fatalf("text check missing summary/coverage:\n%s", txtOut)
		}

		fBase := e.fork("base", "diff-base").Name
		e.run(fBase, e.app)
		fBug := e.fork("base", "diff-bug").Name
		e.run(fBug, buggy)
		diffRaw, diffCode := e.doppel("diff", fBase, fBug)
		if diffCode != 1 {
			t.Fatalf("diff exit=%d, want 1\n%s", diffCode, diffRaw)
		}
		var diffRep diff.Report
		if err := json.Unmarshal(diffRaw, &diffRep); err != nil {
			t.Fatalf("unmarshal diff: %v\n%s", err, diffRaw)
		}
		if diffRep.Summary == nil || diffRep.Summary.Total == 0 {
			t.Fatalf("standalone diff Summary = %+v, want Total > 0", diffRep.Summary)
		}
		diffMD, diffMDErr, diffMDCode := runBin(t, "", e.extras, "diff", fBase, fBug, "--config", cfgPath, "--store", e.store, "--format", "markdown")
		if diffMDCode != 1 {
			t.Fatalf("diff markdown exit=%d, want 1\nstdout:\n%s\nstderr:\n%s", diffMDCode, diffMD, diffMDErr)
		}
		if !strings.Contains(string(diffMD), "## Summary") {
			t.Fatalf("diff markdown missing Summary:\n%s", diffMD)
		}

		expectPath := filepath.Join(t.TempDir(), "expect.json")
		if err := os.WriteFile(expectPath, rawBug, 0o600); err != nil {
			t.Fatal(err)
		}
		expRaw, expCode := e.doppel("check", "--code", buggy, "--expect", expectPath)
		if expCode != 0 {
			t.Fatalf("check --expect exit=%d, want 0\n%s", expCode, expRaw)
		}
		var expChk engine.CheckResult
		if err := json.Unmarshal(expRaw, &expChk); err != nil {
			t.Fatalf("unmarshal expect check: %v\n%s", err, expRaw)
		}
		if expChk.Expectations == nil || !expChk.Expectations.AsExpected {
			t.Fatalf("Expectations = %+v, want AsExpected=true", expChk.Expectations)
		}
	})
}

func TestCoverageReportsUnusedFakes(t *testing.T) {
	t.Parallel()
	b := backends[0]
	appDir := appCopy(t, "", "", "")
	cfgPath := filepath.Join(appDir, b.config)
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfgMap map[string]any
	if err := json.Unmarshal(rawCfg, &cfgMap); err != nil {
		t.Fatal(err)
	}
	fakesMap, ok := cfgMap["fakes"].(map[string]any)
	if !ok {
		t.Fatalf("fakes section missing in %s", cfgPath)
	}
	fakesMap["slack"] = map[string]any{}
	updatedCfg, err := json.MarshalIndent(cfgMap, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, append(updatedCfg, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	storeDir := filepath.Join(t.TempDir(), "store")
	if out, serr, code := runBin(t, "", nil, "snapshot", "--config", cfgPath, "--store", storeDir, "--json"); code != 0 {
		t.Fatalf("snapshot exit=%d\nstdout:\n%s\nstderr:\n%s", code, out, serr)
	}
	chkOut, chkErr, chkCode := runBin(t, "", nil, "check", "--config", cfgPath, "--store", storeDir, "--code", appDir, "--json")
	if chkCode != 0 {
		t.Fatalf("check exit=%d\nstdout:\n%s\nstderr:\n%s", chkCode, chkOut, chkErr)
	}
	var chk engine.CheckResult
	if err := json.Unmarshal(chkOut, &chk); err != nil {
		t.Fatalf("unmarshal check: %v\n%s", err, chkOut)
	}
	if chk.Coverage == nil || !chk.Coverage.TablesObserved {
		t.Fatalf("Coverage = %+v, want non-nil with TablesObserved=true", chk.Coverage)
	}
	if !slices.Contains(chk.Coverage.UnusedFakes, "slack") {
		t.Fatalf("UnusedFakes = %v, want slack included (Coverage=%+v)", chk.Coverage.UnusedFakes, chk.Coverage)
	}
}
