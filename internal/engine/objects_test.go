package engine

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/s3"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type s3Request struct {
	method, path, body string
	header             map[string]string
}

func s3Run(t *testing.T, dir, calls string, reqs ...s3Request) {
	t.Helper()
	log := calls
	if log == "" {
		log = filepath.Join(t.TempDir(), "calls.jsonl")
	}
	rec, err := record.Create(log)
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	f, err := s3.New(filepath.Join(dir, "fakes", fakes.S3Dir), []string{"invoices"}, func() time.Time { return time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC) }, rec, record.NewActivity())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(f)
	for _, r := range reqs {
		req, err := http.NewRequest(r.method, srv.URL+r.path, bytes.NewReader([]byte(r.body)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=doppel/20260105/us-east-1/s3/aws4_request, SignedHeaders=host, Signature=00")
		req.Header.Set("X-Amz-Content-Sha256", "UNSIGNED-PAYLOAD")
		for k, v := range r.header {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode >= 300 && r.method != "GET" {
			t.Fatalf("%s %s: %d", r.method, r.path, resp.StatusCode)
		}
	}
	srv.Close()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func put(key, body string, header map[string]string) s3Request {
	return s3Request{"PUT", "/invoices/" + key + "?x-id=PutObject", body, header}
}

func TestObjectsSnapshotForkAndDiff(t *testing.T) {
	ctx := context.Background()
	p := newStore(t)
	tmp, err := os.MkdirTemp(p.Store, "build-")
	if err != nil {
		t.Fatal(err)
	}
	m := &SnapshotMeta{Name: "base", CreatedAt: time.Now().UTC(), State: config.State{Type: "sqlite", Databases: []string{"app.db"}},
		Inputs: &inputs.Fingerprint{Version: inputs.Version, Config: map[string]string{}, Files: map[string]string{}}}
	if err := writeJSON(filepath.Join(tmp, "snapshot.json"), m); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(tmp, "state"), 0o755); err != nil {
		t.Fatal(err)
	}

	s3Run(t, tmp, "", put("terms.txt", "Be nice.\n", map[string]string{"Content-Type": "text/plain"}))
	if _, err := p.publish(ctx, "base", tmp, m, keepExisting); err != nil {
		t.Fatal(err)
	}

	invoice := `{"booking":"b1","amount_cents":4500}` + "\n"
	json := map[string]string{"Content-Type": "application/json", "X-Amz-Meta-Booking": "b1"}

	read := s3Request{"GET", "/invoices/terms.txt", "", nil}
	runs := map[string][]s3Request{
		"a":         {put("b1.json", invoice, json), read},
		"metadata":  {put("b1.json", invoice, map[string]string{"Content-Type": "application/json", "X-Amz-Meta-Booking": "b2"}), read},
		"terms-off": {put("b1.json", invoice, json), read, {"DELETE", "/invoices/terms.txt", "", nil}},
		"misread":   {put("b1.json", invoice, json), {"GET", "/invoices/terms.md", "", nil}},
	}
	for name, reqs := range runs {
		ranFork(t, p, "base", name)
		f, err := p.LoadFork(name)
		if err != nil {
			t.Fatal(err)
		}
		s3Run(t, f.Path, filepath.Join(f.Path, "runs", "0001", "calls.jsonl"), reqs...)
	}

	if objects, err := s3.Objects(filepath.Join(p.Store, "snapshots", "base", "fakes", fakes.S3Dir)); err != nil || len(objects) != 1 || objects["s3://invoices/terms.txt"].Size != 9 {
		t.Fatalf("want only the snapshot's terms: %v %v", objects, err)
	}

	only := func(r *diff.Report) bool {
		return len(r.Database)+len(r.Setup)+len(r.Calls)+len(r.Emails)+len(r.Responses)+len(r.Blocked) == 0
	}
	if r, err := p.Diff(ctx, "a", "metadata", ""); err != nil || len(r.Files) != 1 || r.Files[0].B.Metadata["booking"] != "b2" || r.Files[0].Text != "" || !only(r) {
		t.Fatalf("metadata alone changes an object: %+v %v", r, err)
	}
	if r, err := p.Diff(ctx, "a", "misread", ""); err != nil || len(r.Files) != 0 || len(r.Calls) != 2 {
		t.Fatalf("a different read: %+v %v", r, err)
	}
	if r, err := p.Diff(ctx, "a", "terms-off", ""); err != nil || len(r.Files) != 1 || r.Files[0].Path != "s3://invoices/terms.txt" ||
		r.Files[0].B.Change != "removed" || !strings.Contains(r.Files[0].Text, "-Be nice.") || !only(r) {
		t.Fatalf("a deleted snapshot object: %+v %v", r, err)
	}
}
