package e2e

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func findPython3(t *testing.T) string {
	t.Helper()
	for _, candidate := range []string{"python3", "python"} {
		path, err := exec.LookPath(candidate)
		if err != nil {
			continue
		}
		out, err := exec.Command(path, "-c", "import sys, sqlite3; print(sys.version_info[0])").Output()
		if err == nil && strings.TrimSpace(string(out)) == "3" {
			return candidate
		}
	}
	if os.Getenv("CI") != "" {
		t.Fatal("python3 is not installed on CI")
	}
	t.Skip("python3 is not installed")
	return ""
}

func copyPythonOrders(t *testing.T, pyBin, file, old, new string) string {
	t.Helper()
	src := filepath.Join(repoRoot, "examples", "python-orders")
	dir := filepath.Join(t.TempDir(), "python-orders")
	quotedPy, err := json.Marshal(pyBin)
	if err != nil {
		t.Fatal(err)
	}
	edited := file == ""
	err = filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		slash := filepath.ToSlash(rel)
		if strings.HasPrefix(slash, "__pycache__/") || strings.Contains(slash, "/__pycache__/") || strings.HasSuffix(slash, ".pyc") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if slash == "doppel.json" && pyBin != "python3" {
			b = bytes.ReplaceAll(b, []byte(`"python3"`), quotedPy)
		}
		if slash == file {
			if !bytes.Contains(b, []byte(old)) {
				t.Fatalf("%s no longer contains %q; update the test", file, old)
			}
			b = bytes.Replace(b, []byte(old), []byte(new), 1)
			edited = true
		}
		dst := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !edited {
		t.Fatalf("%s is not in examples/python-orders", file)
	}
	return dir
}

type pythonScenarioSummary struct {
	CustomerID    string `json:"customer_id"`
	OrderID       string `json:"order_id"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
	ReceiptNonce  string `json:"receipt_nonce"`
	SignatureHash string `json:"signature_hash"`
	SignerPID     int    `json:"signer_pid"`
	PublicURL     string `json:"public_url"`
	Status        string `json:"status"`
}

func parsePythonSummary(t *testing.T, r *runOut) pythonScenarioSummary {
	t.Helper()
	var s pythonScenarioSummary
	if err := json.Unmarshal([]byte(strings.TrimSpace(r.Output)), &s); err != nil {
		t.Fatalf("parse scenario output %q: %v", r.Output, err)
	}
	return s
}

func containsDiffMatch(entries []map[string]any, needle string) bool {
	for _, entry := range entries {
		b, err := json.Marshal(entry)
		if err == nil && strings.Contains(string(b), needle) {
			return true
		}
	}
	return false
}

func TestPythonOrdersSameCodeAndPlantedChange(t *testing.T) {
	t.Parallel()
	pyBin := findPython3(t)
	e := &env{
		t:     t,
		b:     backend{"sqlite", "doppel.json"},
		app:   copyPythonOrders(t, pyBin, "", "", ""),
		store: filepath.Join(t.TempDir(), "store"),
	}

	same := e.check(0, "--code", copyPythonOrders(t, pyBin, "", "", ""), "--keep")
	if same.Changed || same.Control != nil || same.ControlMode != "off" || same.Diff == nil || !same.Diff.Equal {
		t.Fatalf("same code without --control should produce an empty diff: %+v", same)
	}
	if same.Base == nil || !same.Base.OK || same.Branch == nil || !same.Branch.OK {
		t.Fatalf("expected both runs to succeed: Base=%+v Branch=%+v", same.Base, same.Branch)
	}
	if same.Base.AppPID == 0 || groupAlive(same.Base.AppPID) {
		t.Fatalf("app process group %d still running", same.Base.AppPID)
	}

	summary := parsePythonSummary(t, same.Base)
	if summary.Status != "refunded" {
		t.Fatalf("final status = %q, want refunded", summary.Status)
	}
	if !(summary.UpdatedAt > summary.CreatedAt) {
		t.Fatalf("clock_step did not advance updated_at beyond created_at: created=%s updated=%s", summary.CreatedAt, summary.UpdatedAt)
	}
	if summary.ReceiptNonce == "" || summary.SignerPID == 0 || !strings.HasPrefix(summary.PublicURL, "http://orders.doppel.test/orders/") {
		t.Fatalf("unexpected scenario summary: %+v", summary)
	}

	receiptPath := filepath.Join(e.store, "forks", same.Forks[0], "files", "receipts", summary.OrderID+".txt")
	if _, err := os.Stat(receiptPath); err != nil {
		t.Fatalf("receipt file missing at %s: %v", receiptPath, err)
	}

	stripeTrace := serviceTrace(t, *same.Base, "stripe")
	if !slices.Contains(stripeTrace, "POST /v1/payment_intents 200") || !slices.Contains(stripeTrace, "POST /v1/refunds 200") {
		t.Fatalf("expected stripe payment_intents and refunds calls, got %v", stripeTrace)
	}
	var stripeWebhooks int
	for _, c := range serviceCalls(t, filepath.Join(same.Base.Dir, "calls.jsonl"), "stripe") {
		if c.Kind == record.Webhook {
			stripeWebhooks++
		}
	}
	if stripeWebhooks < 2 {
		t.Fatalf("expected at least 2 stripe webhooks, got %d", stripeWebhooks)
	}
	if mailCalls := serviceCalls(t, filepath.Join(same.Base.Dir, "calls.jsonl"), "mail"); len(mailCalls) < 2 {
		t.Fatalf("expected at least 2 mail calls, got %d", len(mailCalls))
	}
	if hookCalls := serviceCalls(t, filepath.Join(same.Base.Dir, "calls.jsonl"), "webhooks"); len(hookCalls) < 4 {
		t.Fatalf("expected at least 4 webhook sink calls, got %d", len(hookCalls))
	}

	brokenDir := copyPythonOrders(
		t,
		pyBin,
		"app/server.py",
		`            refund = stripe_refund(order["payment_intent_id"])`,
		`            refund = {"id": "skipped"}`,
	)
	out, code := e.doppel("check", "--code", brokenDir)
	var broken checkOut
	if err := json.Unmarshal(out, &broken); err != nil || code != 1 {
		t.Fatalf("planted bug should exit 1: exit %d: %s", code, out)
	}
	if !broken.Changed || broken.Diff == nil || broken.Diff.Equal {
		t.Fatalf("planted bug should produce a diff: %+v", broken)
	}
	if !containsDiffMatch(broken.Diff.Calls, "/v1/refunds") {
		t.Fatalf("expected diff.calls to report missing /v1/refunds: %+v", broken.Diff.Calls)
	}
	if !containsDiffMatch(broken.Diff.Calls, "charge.refunded") {
		t.Fatalf("expected diff.calls to report missing charge.refunded webhook: %+v", broken.Diff.Calls)
	}
	if !containsDiffMatch(broken.Diff.Emails, "refunded") {
		t.Fatalf("expected diff.emails to report missing refund email: %+v", broken.Diff.Emails)
	}
	if !containsDiffMatch(broken.Diff.Database, "cancelling") {
		t.Fatalf("expected diff.database to report cancelling vs refunded order status: %+v", broken.Diff.Database)
	}
}

func TestPythonOrdersPerRequestStreamContainment(t *testing.T) {
	t.Parallel()
	pyBin := findPython3(t)
	e := &env{
		t:     t,
		b:     backend{"sqlite", "doppel.json"},
		app:   copyPythonOrders(t, pyBin, "", "", ""),
		store: filepath.Join(t.TempDir(), "store"),
	}

	afterDir := copyPythonOrders(
		t,
		pyBin,
		"app/server.py",
		`            cid = f"cust_{uuid.uuid4()}"`,
		`            cid = f"cust_{uuid.uuid4()}"; _ = uuid.uuid4()`,
	)
	after := e.check(0, "--code", afterDir)
	if after.Changed || after.Diff == nil || !after.Diff.Equal {
		t.Fatalf("extra draw after customer id should not affect order id or later requests: %+v", after)
	}

	beforeDir := copyPythonOrders(
		t,
		pyBin,
		"app/server.py",
		`            cid = f"cust_{uuid.uuid4()}"`,
		`            _ = uuid.uuid4(); cid = f"cust_{uuid.uuid4()}"`,
	)
	before := e.check(1, "--code", beforeDir)
	if !before.Changed || before.Diff == nil || before.Diff.Equal {
		t.Fatalf("extra draw before customer id should change customer id: %+v", before)
	}
	if !containsDiffMatch(before.Diff.Database, "customers") {
		t.Fatalf("expected customers diff when customer id shifts: %+v", before.Diff.Database)
	}
	baseSummary := parsePythonSummary(t, before.Base)
	branchSummary := parsePythonSummary(t, before.Branch)
	if baseSummary.CustomerID == branchSummary.CustomerID {
		t.Fatalf("expected customer id to change: %s vs %s", baseSummary.CustomerID, branchSummary.CustomerID)
	}
	if baseSummary.OrderID != branchSummary.OrderID {
		t.Fatalf("expected order id in later request to stay identical: base=%s branch=%s", baseSummary.OrderID, branchSummary.OrderID)
	}
}
