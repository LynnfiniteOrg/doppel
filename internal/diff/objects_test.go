package diff

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func s3Object(t *testing.T, content, contentType string, metadata map[string]string) *files.Tree {
	t.Helper()
	blob := filepath.Join(t.TempDir(), sha(content))
	if err := os.WriteFile(blob, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	f := files.File{Size: int64(len(content)), SHA256: sha(content), Text: files.IsText([]byte(content)), Blob: blob, ContentType: contentType, Metadata: metadata}
	return &files.Tree{Root: t.TempDir(), Files: map[string]files.File{"s3://invoices/b1.json": f}}
}

func TestObjectsDiffAsFiles(t *testing.T) {
	base := &files.Tree{Root: t.TempDir(), Files: map[string]files.File{}}
	invoice := func(amount string) string { return `{"amount_cents":` + amount + "}\n" }
	meta := map[string]string{"booking": "b1"}
	a := fileSide("a", base, s3Object(t, invoice("4500"), "application/json", meta))
	if r := Compare(a, fileSide("b", base, s3Object(t, invoice("4500"), "application/json", map[string]string{"booking": "b1"})), nil); !r.Equal {
		t.Fatalf("the same object: %+v", r.Files)
	}
	r := Compare(a, fileSide("b", base, s3Object(t, invoice("45000"), "application/json", meta)), nil)
	if len(r.Files) != 1 || r.Files[0].Path != "s3://invoices/b1.json" || r.Files[0].B.ContentType != "application/json" || !strings.Contains(r.Files[0].Text, `+{"amount_cents":45000}`) {
		t.Fatalf("changed content: %+v", r.Files)
	}

	for _, b := range []*files.Tree{s3Object(t, invoice("4500"), "text/plain", meta), s3Object(t, invoice("4500"), "application/json", map[string]string{"booking": "b2"})} {
		if r := Compare(a, fileSide("b", base, b), nil); len(r.Files) != 1 || r.Files[0].Text != "" {
			t.Fatalf("changed attributes: %+v", r.Files)
		}
	}

	saved, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if res := expectations(t, string(saved)).Match(r, nil); !res.AsExpected || len(res.Expected) != 1 {
		t.Fatalf("a saved object approves itself: %+v", res)
	}
	other := Compare(a, fileSide("b", base, s3Object(t, invoice("45000"), "application/json", map[string]string{"booking": "b2"})), nil)
	if res := expectations(t, string(saved)).Match(other, nil); res.AsExpected || len(res.Unexpected) != 1 {
		t.Fatalf("other metadata is not approved: %+v", res)
	}

	mp1 := &files.Tree{Root: t.TempDir(), Files: map[string]files.File{
		"s3://invoices/mp.txt": {Size: 4, SHA256: sha("abcd"), Text: true, ContentType: "text/plain", ETag: "abc-1", Checksum: "CRC32/COMPOSITE:AAAA-1"},
	}}
	mp2 := &files.Tree{Root: t.TempDir(), Files: map[string]files.File{
		"s3://invoices/mp.txt": {Size: 4, SHA256: sha("abcd"), Text: true, ContentType: "text/plain", ETag: "def-2", Checksum: "CRC32/COMPOSITE:AAAA-1"},
	}}
	mpChk := &files.Tree{Root: t.TempDir(), Files: map[string]files.File{
		"s3://invoices/mp.txt": {Size: 4, SHA256: sha("abcd"), Text: true, ContentType: "text/plain", ETag: "abc-1", Checksum: "SHA256/COMPOSITE:BBBB-1"},
	}}
	rETag := Compare(fileSide("a", base, mp1), fileSide("b", base, mp2), nil)
	if rETag.Equal || len(rETag.Files) != 1 || rETag.Files[0].A.ETag != "abc-1" || rETag.Files[0].B.ETag != "def-2" {
		t.Fatalf("expected etag diff: %+v", rETag)
	}
	if rChk := Compare(fileSide("a", base, mp1), fileSide("b", base, mpChk), nil); rChk.Equal || len(rChk.Files) != 1 || rChk.Files[0].B.Checksum != "SHA256/COMPOSITE:BBBB-1" {
		t.Fatalf("expected checksum diff: %+v", rChk)
	}
	savedMP, err := json.Marshal(rETag)
	if err != nil {
		t.Fatal(err)
	}
	if res := expectations(t, string(savedMP)).Match(rETag, nil); !res.AsExpected || len(res.Expected) != 1 {
		t.Fatalf("saved etag/checksum diff should approve itself: %+v", res)
	}
}

func TestObjectNoiseFromControl(t *testing.T) {
	base := &files.Tree{Root: t.TempDir(), Files: map[string]files.File{}}
	doc := func(token string) string { return `{"amount_cents":4500,"render_id":"` + token + `"}` }
	a := fileSide("a", base, s3Object(t, doc("r1"), "application/json", map[string]string{"request": "q1"}))
	c := fileSide("c", base, s3Object(t, doc("r2"), "application/json", map[string]string{"request": "q2"}))
	if r := Compare(a, fileSide("b", base, s3Object(t, doc("r3"), "application/json", map[string]string{"request": "q3"})), c); !r.Equal || len(r.Noise) != 1 {
		t.Fatalf("varying text and metadata are noise: %+v %v", r.Files, r.Noise)
	}
	if r := Compare(a, fileSide("b", base, s3Object(t, doc("r3"), "text/plain", map[string]string{"request": "q3"})), c); len(r.Files) != 1 {
		t.Fatalf("a content type that didn't vary must still show: %+v", r.Files)
	}
	if r := Compare(a, fileSide("b", base, s3Object(t, doc("r3"), "application/json", map[string]string{"request": "q3", "booking": "b1"})), c); len(r.Files) != 1 {
		t.Fatalf("a metadata key that didn't vary must still show: %+v", r.Files)
	}

	if r := Compare(a, fileSide("b", base, s3Object(t, doc("r3"), "application/json", nil)), c); len(r.Files) != 1 {
		t.Fatalf("a metadata key b dropped must still show: %+v", r.Files)
	}
}

func TestObjectWritesLeaveCalls(t *testing.T) {
	calls := []record.Call{
		{Service: "s3", Kind: record.Request, Method: "PUT", Path: "/invoices/b1.json", Status: 200},
		{Service: "s3", Kind: record.Request, Method: "DELETE", Path: "/invoices/b1.json", Status: 204},
		{Service: "s3", Kind: record.Request, Method: "PUT", Path: "/invoices/b2.json", Status: 400},
		{Service: "s3", Kind: record.Request, Method: "GET", Path: "/invoices/b1.json", Status: 200},
		{Service: "s3", Kind: record.Request, Method: "PUT", Path: "/invoices/", Status: 200},
		{Service: "s3", Kind: record.Request, Method: "DELETE", Path: "/invoices", Status: 204},
	}
	s := split(calls, nil)
	var got []string
	for _, c := range s.calls {
		got = append(got, c["method"].(string)+" "+c["path"].(string))
	}
	if strings.Join(got, ",") != "PUT /invoices/b2.json,GET /invoices/b1.json,PUT /invoices/,DELETE /invoices" {
		t.Fatalf("calls: %v", got)
	}
}
