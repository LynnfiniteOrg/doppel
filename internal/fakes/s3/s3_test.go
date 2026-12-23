package s3

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"hash/crc32"
	"hash/crc64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var clock = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)

type harness struct {
	t   *testing.T
	dir string
	f   *Fake
	srv *httptest.Server
	rec *record.Recorder
	log string
}

func start(t *testing.T, dir string, buckets ...string) *harness {
	t.Helper()
	return startAt(t, dir, clock, buckets...)
}

func startAt(t *testing.T, dir string, clock time.Time, buckets ...string) *harness {
	t.Helper()
	log := filepath.Join(t.TempDir(), "calls.jsonl")
	rec, err := record.Create(log)
	if err != nil {
		t.Fatal(err)
	}
	f, err := New(dir, buckets, func() time.Time { return clock }, rec, record.NewActivity())
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, dir: dir, f: f, srv: httptest.NewServer(f), rec: rec, log: log}
	t.Cleanup(h.stop)
	return h
}

func (h *harness) stop() {
	if h.srv == nil {
		return
	}
	h.srv.Close()
	h.srv = nil
	if err := h.f.Close(); err != nil {
		h.t.Fatal(err)
	}
	h.rec.Close()
}

func (h *harness) calls() []record.Call {
	h.t.Helper()
	calls, err := record.Load(h.log)
	if err != nil {
		h.t.Fatal(err)
	}
	return calls
}

const sigV4 = "AWS4-HMAC-SHA256 Credential=doppel/20260105/us-east-1/s3/aws4_request, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=0123456789abcdef"

func (h *harness) do(method, path string, body []byte, header map[string]string) *http.Response {
	h.t.Helper()
	req, err := http.NewRequest(method, h.srv.URL+path, bytes.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	req.Header.Set("Authorization", sigV4)
	req.Header.Set("X-Amz-Date", "20260105T090000Z")
	req.Header.Set("X-Amz-Content-Sha256", hex.EncodeToString(sum[:]))
	for k, v := range header {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	return resp
}

func read(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func crc32Of(s string) string {
	h := crc32.NewIEEE()
	h.Write([]byte(s))
	return b64(h.Sum(nil))
}

func wantError(t *testing.T, resp *http.Response, status int, code string) {
	t.Helper()
	body := read(t, resp)
	var e struct{ Code string }
	if resp.StatusCode != status || xml.Unmarshal([]byte(body), &e) != nil || e.Code != code {
		t.Fatalf("want %d %s, got %d %s", status, code, resp.StatusCode, body)
	}
}

func TestObjectLifecycle(t *testing.T) {
	h := start(t, t.TempDir(), "invoices")
	body := `{"booking":"b1","amount_cents":4500}`
	resp := h.do("PUT", "/invoices/2026/b1.json?x-id=PutObject", []byte(body), map[string]string{
		"Content-Type": "application/json", "X-Amz-Meta-Booking": "b1", "X-Amz-Checksum-Crc32": crc32Of(body),
		"X-Amz-Sdk-Checksum-Algorithm": "CRC32",
	})
	md := md5.Sum([]byte(body))
	etag := `"` + hex.EncodeToString(md[:]) + `"`
	if read(t, resp); resp.StatusCode != 200 || resp.Header.Get("ETag") != etag || resp.Header.Get("X-Amz-Checksum-Crc32") != crc32Of(body) {
		t.Fatalf("put: %d %v", resp.StatusCode, resp.Header)
	}
	if resp.Header.Get("Date") != "Mon, 05 Jan 2026 09:00:00 GMT" {
		t.Fatalf("Date must come from the clock: %q", resp.Header.Get("Date"))
	}

	resp = h.do("GET", "/invoices/2026/b1.json?x-id=GetObject", nil, map[string]string{"X-Amz-Checksum-Mode": "ENABLED"})
	if got := read(t, resp); resp.StatusCode != 200 || got != body || resp.Header.Get("Content-Type") != "application/json" ||
		resp.Header.Get("ETag") != etag || resp.Header.Get("X-Amz-Meta-Booking") != "b1" ||
		resp.Header.Get("Last-Modified") != "Mon, 05 Jan 2026 09:00:00 GMT" || resp.Header.Get("X-Amz-Checksum-Crc32") != crc32Of(body) {
		t.Fatalf("get: %d %v %q", resp.StatusCode, resp.Header, got)
	}
	resp = h.do("HEAD", "/invoices/2026/b1.json", nil, nil)
	if read(t, resp); resp.StatusCode != 200 || resp.Header.Get("Content-Length") != fmt.Sprint(len(body)) || resp.Header.Get("X-Amz-Checksum-Crc32") != "" {
		t.Fatalf("head: %d %v", resp.StatusCode, resp.Header)
	}

	read(t, h.do("PUT", "/invoices/raw", []byte{0, 1, 2}, nil))
	if resp := h.do("HEAD", "/invoices/raw", nil, nil); resp.Header.Get("Content-Type") != "binary/octet-stream" {
		t.Fatalf("default content type: %v", resp.Header)
	}

	resp = h.do("DELETE", "/invoices/2026/b1.json?x-id=DeleteObject", nil, nil)
	if read(t, resp); resp.StatusCode != 204 {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	wantError(t, h.do("GET", "/invoices/2026/b1.json", nil, nil), 404, "NoSuchKey")
	if resp := h.do("HEAD", "/invoices/2026/b1.json", nil, nil); read(t, resp) != "" || resp.StatusCode != 404 {
		t.Fatalf("head of a missing key has no body: %d", resp.StatusCode)
	}
	wantError(t, h.do("GET", "/nope/key", nil, nil), 404, "NoSuchBucket")
	wantError(t, h.do("PUT", "/nope/key", []byte("x"), nil), 404, "NoSuchBucket")

	if resp := h.do("DELETE", "/invoices/never", nil, nil); resp.StatusCode != 204 {
		t.Fatalf("delete missing: %d", resp.StatusCode)
	}

	h.stop()
	calls := h.calls()
	var got []string
	for _, c := range calls {
		got = append(got, fmt.Sprintf("%s %s %d", c.Method, c.Path, c.Status))
		if c.Service != "s3" || c.Kind != record.Request || c.Response == nil {
			t.Fatalf("incomplete call: %+v", c)
		}
	}
	want := []string{"PUT /invoices/2026/b1.json 200", "GET /invoices/2026/b1.json 200", "HEAD /invoices/2026/b1.json 200",
		"PUT /invoices/raw 200", "HEAD /invoices/raw 200", "DELETE /invoices/2026/b1.json 204", "GET /invoices/2026/b1.json 404",
		"HEAD /invoices/2026/b1.json 404", "GET /nope/key 404", "PUT /nope/key 404", "DELETE /invoices/never 204"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s", strings.Join(got, "\n"))
	}
	sum := sha256.Sum256([]byte(body))
	req, _ := calls[0].Request.(map[string]any)
	if req["sha256"] != hex.EncodeToString(sum[:]) || fmt.Sprint(req["size"]) != fmt.Sprint(len(body)) || req["content_type"] != "application/json" || calls[0].Query != nil {
		t.Fatalf("put recorded by size and hash, without x-id: %+v", calls[0])
	}
	if out, _ := calls[1].Response.(map[string]any); out["sha256"] != hex.EncodeToString(sum[:]) {
		t.Fatalf("get recorded by size and hash: %+v", calls[1])
	}
	if out, _ := calls[6].Response.(map[string]any); out["code"] != "NoSuchKey" {
		t.Fatalf("errors recorded by code: %+v", calls[6])
	}
}

func chunk(data string, signed bool) string {
	sig := ""
	if signed {
		sig = ";chunk-signature=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	}
	return fmt.Sprintf("%x%s\r\n%s\r\n", len(data), sig, data)
}

func TestStreamedUploads(t *testing.T) {
	h := start(t, t.TempDir(), "uploads")
	content := "streamed upload in chunks\n"

	body := chunk(content[:9], false) + chunk(content[9:], false) + "0\r\nx-amz-checksum-crc32:" + crc32Of(content) + "\r\n\r\n"
	headers := map[string]string{
		"Content-Encoding": "aws-chunked", "X-Amz-Content-Sha256": "STREAMING-UNSIGNED-PAYLOAD-TRAILER",
		"X-Amz-Decoded-Content-Length": fmt.Sprint(len(content)), "X-Amz-Trailer": "x-amz-checksum-crc32",
		"X-Amz-Sdk-Checksum-Algorithm": "CRC32",
	}
	if resp := h.do("PUT", "/uploads/stream.txt", []byte(body), headers); resp.StatusCode != 200 || read(t, resp) != "" {
		t.Fatalf("streamed put: %d", resp.StatusCode)
	}
	if got := read(t, h.do("GET", "/uploads/stream.txt", nil, nil)); got != content {
		t.Fatalf("streamed content: %q", got)
	}

	bad := chunk(content, false) + "0\r\nx-amz-checksum-crc32:AAAAAA==\r\n\r\n"
	wantError(t, h.do("PUT", "/uploads/bad.txt", []byte(bad), headers), 400, "BadDigest")

	signed := chunk(content, true) + chunk("", true) + "\r\n"
	resp := h.do("PUT", "/uploads/signed.txt", []byte(signed), map[string]string{
		"Content-Encoding": "aws-chunked", "X-Amz-Content-Sha256": "STREAMING-AWS4-HMAC-SHA256-PAYLOAD", "X-Amz-Decoded-Content-Length": fmt.Sprint(len(content)),
	})
	if read(t, resp); resp.StatusCode != 200 {
		t.Fatalf("signed chunks: %d", resp.StatusCode)
	}
	if got := read(t, h.do("GET", "/uploads/signed.txt", nil, nil)); got != content {
		t.Fatalf("signed content: %q", got)
	}

	headers["X-Amz-Decoded-Content-Length"] = "999"
	wantError(t, h.do("PUT", "/uploads/short.txt", []byte(body), headers), 400, "IncompleteBody")
}

func TestChecksums(t *testing.T) {
	h := start(t, t.TempDir(), "sums")
	const content = "123456789"
	nvme := crc64.New(crc64NVME)
	nvme.Write([]byte(content))

	if fmt.Sprintf("%x", nvme.Sum64()) != "ae8b14860a799888" {
		t.Fatalf("CRC64NVME: %x", nvme.Sum64())
	}
	castagnoli := crc32.New(crc32.MakeTable(crc32.Castagnoli))
	castagnoli.Write([]byte(content))
	sha1sum := sha1Sum(content)
	sha := sha256.Sum256([]byte(content))
	md := md5.Sum([]byte(content))
	good := map[string]string{
		"X-Amz-Checksum-Crc32": crc32Of(content), "X-Amz-Checksum-Crc32c": b64(castagnoli.Sum(nil)), "X-Amz-Checksum-Crc64nvme": b64(nvme.Sum(nil)),
		"X-Amz-Checksum-Sha1": b64(sha1sum), "X-Amz-Checksum-Sha256": b64(sha[:]), "Content-Md5": b64(md[:]),
	}
	for header, value := range good {
		if resp := h.do("PUT", "/sums/ok", []byte(content), map[string]string{header: value}); read(t, resp) != "" || resp.StatusCode != 200 {
			t.Fatalf("%s: %d", header, resp.StatusCode)
		}
		wrong := map[string]string{header: b64(make([]byte, len(must(base64.StdEncoding.DecodeString(value)))))}
		wantError(t, h.do("PUT", "/sums/bad", []byte(content), wrong), 400, "BadDigest")
	}
	wantError(t, h.do("PUT", "/sums/bad", []byte(content), map[string]string{"Content-Md5": "nope"}), 400, "InvalidDigest")
	wantError(t, h.do("PUT", "/sums/bad", []byte(content), map[string]string{"X-Amz-Checksum-Crc32": "nope"}), 400, "InvalidRequest")
	wantError(t, h.do("PUT", "/sums/bad", []byte(content), map[string]string{"X-Amz-Content-Sha256": strings.Repeat("0", 64)}), 400, "XAmzContentSHA256Mismatch")
	wantError(t, h.do("GET", "/sums/bad", nil, nil), 404, "NoSuchKey")
}

func sha1Sum(s string) []byte {
	h := checksums[3].new()
	h.Write([]byte(s))
	return h.Sum(nil)
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

type listResult struct {
	KeyCount              int
	IsTruncated           bool
	NextContinuationToken string
	Contents              []struct{ Key string }
	CommonPrefixes        []struct{ Prefix string }
}

func (h *harness) list(query string) listResult {
	h.t.Helper()
	resp := h.do("GET", "/b?list-type=2&"+query, nil, nil)
	body := read(h.t, resp)
	var out listResult
	if resp.StatusCode != 200 || xml.Unmarshal([]byte(body), &out) != nil {
		h.t.Fatalf("list %s: %d %s", query, resp.StatusCode, body)
	}
	return out
}

func names(r listResult) []string {
	var out []string
	for _, p := range r.CommonPrefixes {
		out = append(out, p.Prefix+"*")
	}
	for _, c := range r.Contents {
		out = append(out, c.Key)
	}
	return out
}

func TestListObjectsV2(t *testing.T) {
	h := start(t, t.TempDir(), "b")
	for _, k := range []string{"a/1", "a/2", "a/x/3", "b/1", "c", "d"} {
		read(t, h.do("PUT", "/b/"+k, []byte(k), nil))
	}
	cases := []struct{ query, want string }{
		{"", "a/1 a/2 a/x/3 b/1 c d"},
		{"prefix=a/", "a/1 a/2 a/x/3"},
		{"delimiter=/", "a/* b/* c d"},
		{"prefix=a/&delimiter=/", "a/x/* a/1 a/2"},
		{"start-after=a/x/3", "b/1 c d"},
		{"start-after=b&delimiter=/", "b/* c d"},
	}
	for _, c := range cases {
		if got := strings.Join(names(h.list(c.query)), " "); got != c.want {
			t.Errorf("%s: got %s, want %s", c.query, got, c.want)
		}
	}

	for _, query := range []string{"", "delimiter=/"} {
		var all []string
		token := ""
		for i := 0; ; i++ {
			q := "max-keys=1&" + query
			if token != "" {
				q += "&continuation-token=" + token
			}
			page := h.list(q)
			all = append(all, names(page)...)
			if page.KeyCount != 1 || page.IsTruncated != (page.NextContinuationToken != "") || i > 10 {
				t.Fatalf("page %d of %q: %+v", i, query, page)
			}
			if token = page.NextContinuationToken; token == "" {
				break
			}
		}
		if want := strings.Join(names(h.list(query)), " "); strings.Join(all, " ") != want {
			t.Errorf("pages of %q: %v, want %s", query, all, want)
		}
	}
	if r := h.list("max-keys=0"); r.KeyCount != 0 || len(r.Contents) != 0 {
		t.Fatalf("max-keys=0: %+v", r)
	}
	wantError(t, h.do("GET", "/b?list-type=2&continuation-token=%25%25", nil, nil), 400, "InvalidArgument")
	wantError(t, h.do("GET", "/nope?list-type=2", nil, nil), 404, "NoSuchBucket")
}

func TestBuckets(t *testing.T) {
	h := start(t, t.TempDir(), "configured")
	if resp := h.do("PUT", "/made-by-app", nil, nil); read(t, resp) != "" || resp.StatusCode != 200 {
		t.Fatalf("create: %d", resp.StatusCode)
	}
	wantError(t, h.do("PUT", "/made-by-app", nil, nil), 409, "BucketAlreadyOwnedByYou")
	wantError(t, h.do("PUT", "/Bad_Name", nil, nil), 400, "InvalidBucketName")
	if resp := h.do("HEAD", "/made-by-app", nil, nil); resp.StatusCode != 200 {
		t.Fatalf("head bucket: %d", resp.StatusCode)
	}
	if resp := h.do("HEAD", "/nope", nil, nil); resp.StatusCode != 404 {
		t.Fatalf("head missing bucket: %d", resp.StatusCode)
	}
	body := read(t, h.do("GET", "/?x-id=ListBuckets", nil, nil))
	var out struct {
		Buckets []struct{ Name, CreationDate string } `xml:"Buckets>Bucket"`
	}
	if xml.Unmarshal([]byte(body), &out) != nil || len(out.Buckets) != 2 || out.Buckets[0].Name != "configured" || out.Buckets[1].Name != "made-by-app" || out.Buckets[0].CreationDate != "2026-01-05T09:00:00.000Z" {
		t.Fatalf("list buckets: %s", body)
	}
	read(t, h.do("PUT", "/made-by-app/k", []byte("x"), nil))
	wantError(t, h.do("DELETE", "/made-by-app", nil, nil), 409, "BucketNotEmpty")
	read(t, h.do("DELETE", "/made-by-app/k", nil, nil))
	if resp := h.do("DELETE", "/made-by-app", nil, nil); resp.StatusCode != 204 {
		t.Fatalf("delete bucket: %d", resp.StatusCode)
	}
	wantError(t, h.do("DELETE", "/made-by-app", nil, nil), 404, "NoSuchBucket")
}

func TestUnsupportedAndStrays(t *testing.T) {
	h := start(t, t.TempDir(), "b")
	for _, req := range []struct{ method, path string }{
		{"GET", "/b/k?acl"}, {"GET", "/b"}, {"POST", "/b?delete"}, {"GET", "/b/k?versionId=1"}, {"POST", "/b/k"},
	} {
		wantError(t, h.do(req.method, req.path, nil, nil), 501, "NotImplemented")
	}
	if resp := h.do("HEAD", "/b/k?uploadId=x", nil, nil); read(t, resp) != "" || resp.StatusCode != 501 {
		t.Fatalf("head with uploadId: want 501, got %d", resp.StatusCode)
	}
	wantError(t, h.do("PUT", "/b/k?partNumber=1&uploadId=x", nil, map[string]string{"X-Amz-Copy-Source": "/b/src"}), 501, "NotImplemented")
	wantError(t, h.do("PUT", "/b/copy", nil, map[string]string{"X-Amz-Copy-Source": "/b/k"}), 501, "NotImplemented")
	wantError(t, h.do("GET", "/b/k", nil, map[string]string{"Range": "bytes=0-1"}), 501, "NotImplemented")
	wantError(t, h.do("PUT", "/b/public", []byte("x"), map[string]string{"X-Amz-Acl": "public-read"}), 501, "NotImplemented")
	wantError(t, h.do("PUT", "/other", nil, map[string]string{"X-Amz-Grant-Read": "id=someone"}), 501, "NotImplemented")

	read(t, h.do("PUT", "/b/k", []byte("x"), nil))
	presigned := "/b/k?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=doppel%2F20260105%2Fus-east-1%2Fs3%2Faws4_request&X-Amz-Date=20260105T090000Z&X-Amz-Expires=900&X-Amz-SignedHeaders=host&X-Amz-Signature=abc&response-content-disposition=attachment"
	resp := h.do("GET", presigned, nil, map[string]string{"Authorization": ""})
	if got := read(t, resp); resp.StatusCode != 200 || got != "x" || resp.Header.Get("Content-Disposition") != "attachment" {
		t.Fatalf("presigned get: %d %q %v", resp.StatusCode, got, resp.Header)
	}

	before := len(h.calls())
	wantError(t, h.do("GET", "/b/k", nil, map[string]string{"Authorization": ""}), 403, "AccessDenied")
	h.stop()
	if calls := h.calls(); len(calls) != before {
		t.Fatalf("a stray was recorded as a call: %+v", calls[before:])
	}
	if h.rec.Strays() != 1 {
		t.Fatalf("strays: %d", h.rec.Strays())
	}
	presignedCall := h.calls()[len(h.calls())-1]
	if q, _ := presignedCall.Query.(map[string]any); len(q) != 1 || q["response-content-disposition"] != "attachment" {
		t.Fatalf("the signature isn't recorded, the request's parameters are: %+v", presignedCall.Query)
	}
}

func TestStorePersists(t *testing.T) {
	dir := t.TempDir()
	h := start(t, dir, "b")
	read(t, h.do("PUT", "/b/keep", []byte("kept"), map[string]string{"Content-Type": "text/plain", "X-Amz-Meta-Who": "me"}))
	read(t, h.do("PUT", "/b/gone", []byte("gone"), nil))
	read(t, h.do("PUT", "/b/same", []byte("kept"), nil))
	read(t, h.do("PUT", "/made", nil, nil))
	read(t, h.do("DELETE", "/b/gone", nil, nil))
	h.stop()
	blobs, err := os.ReadDir(filepath.Join(dir, "blobs"))
	if err != nil || len(blobs) != 1 {
		t.Fatalf("only the blob in use stays: %v %v", blobs, err)
	}
	objects, err := Objects(dir)
	keep := objects["s3://b/keep"]
	if err != nil || len(objects) != 2 || keep.ContentType != "text/plain" || keep.Metadata["who"] != "me" || !keep.Text || keep.Size != 4 || keep.Blob != filepath.Join(dir, "blobs", blobs[0].Name()) {
		t.Fatalf("objects: %+v %v", objects, err)
	}
	again := start(t, dir)
	if got := read(t, again.do("GET", "/b/keep", nil, nil)); got != "kept" {
		t.Fatalf("second run: %q", got)
	}
	if resp := again.do("HEAD", "/made", nil, nil); resp.StatusCode != 200 {
		t.Fatalf("the app's bucket: %d", resp.StatusCode)
	}
	if none, err := Objects(t.TempDir()); err != nil || len(none) != 0 {
		t.Fatalf("no store, no objects: %v %v", none, err)
	}
}

func TestRealSDK(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("needs node")
	}
	app, err := filepath.Abs(filepath.Join("..", "..", "..", "examples", "booking"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(app, "node_modules", "@aws-sdk", "client-s3")); err != nil {
		t.Skip("needs npm ci in examples/booking")
	}
	script, err := os.ReadFile(filepath.Join("testdata", "sdk.mjs"))
	if err != nil {
		t.Fatal(err)
	}

	h := startAt(t, t.TempDir(), time.Now().UTC().Truncate(time.Second))

	cmd := exec.Command(node, "--input-type=module")
	cmd.Dir = app
	cmd.Stdin = bytes.NewReader(script)
	cmd.Env = append(os.Environ(), "S3_ENDPOINT="+h.srv.URL, "AWS_EC2_METADATA_DISABLED=true")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sdk script: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), `"ok":true`) {
		t.Fatalf("sdk script: %s", out)
	}
	h.stop()

	if h.rec.Strays() != 0 {
		t.Fatalf("SDK requests treated as strays: %d", h.rec.Strays())
	}
	calls := h.calls()
	seen := map[string]int{}
	for _, c := range calls {
		if c.Status >= 300 {
			seen[fmt.Sprint(c.Method, " ", c.Path, " ", c.Query, " ", c.Status)]++
		}
	}

	for call, n := range seen {
		if n > 1 && !(strings.Contains(call, "/bad.txt") && n == 2) {
			t.Errorf("retried: %s (%d times)", call, n)
		}
	}
	t.Logf("%d calls; %s", len(calls), out)
}

func multipartETagHex(parts ...[]byte) string {
	var raw []byte
	for _, p := range parts {
		sum := md5.Sum(p)
		raw = append(raw, sum[:]...)
	}
	all := md5.Sum(raw)
	return fmt.Sprintf("%x-%d", all, len(parts))
}

func expectedUploadID(bucketName, key string, seq int) string {
	h := sha256.Sum256([]byte(bucketName + "/" + key))
	return fmt.Sprintf("doppel-upload-%s-%06d", hex.EncodeToString(h[:6]), seq)
}

func TestMultipartUploadLifecycle(t *testing.T) {
	h := start(t, t.TempDir(), "b", "other")

	resp := h.do("POST", "/b/dir/file.txt?uploads&x-id=CreateMultipartUpload", nil, map[string]string{
		"Content-Type":       "text/plain",
		"X-Amz-Meta-Created": "multipart",
	})
	initBody := read(t, resp)
	var initOut struct{ Bucket, Key, UploadId string }
	wantInitID := expectedUploadID("b", "dir/file.txt", 1)
	if resp.StatusCode != 200 || xml.Unmarshal([]byte(initBody), &initOut) != nil || initOut.UploadId != wantInitID {
		t.Fatalf("create multipart: %d %s (want %s)", resp.StatusCode, initBody, wantInitID)
	}

	p2Old := []byte("stale-part-2")
	read(t, h.do("PUT", "/b/dir/file.txt?partNumber=2&uploadId="+initOut.UploadId, p2Old, nil))

	p1 := []byte("hello ")
	r1 := h.do("PUT", "/b/dir/file.txt?partNumber=1&uploadId="+initOut.UploadId, p1, nil)
	etag1 := r1.Header.Get("ETag")
	read(t, r1)

	p2 := []byte("multipart world\n")
	r2 := h.do("PUT", "/b/dir/file.txt?partNumber=2&uploadId="+initOut.UploadId, p2, nil)
	etag2 := r2.Header.Get("ETag")
	read(t, r2)

	wantError(t, h.do("DELETE", "/b", nil, nil), 409, "BucketNotEmpty")

	extra := []string{"a/1", "a/2", "z"}
	for _, k := range extra {
		read(t, h.do("POST", "/b/"+k+"?uploads", nil, nil))
	}
	var seenKeys []string
	var seenPrefixes []string
	keyMarker, uploadMarker := "", ""
	for range 10 {
		q := "/b?uploads&delimiter=/&max-uploads=1"
		if keyMarker != "" {
			q += "&key-marker=" + keyMarker
		}
		if uploadMarker != "" {
			q += "&upload-id-marker=" + uploadMarker
		}
		lmu := read(t, h.do("GET", q, nil, nil))
		var page struct {
			IsTruncated        bool
			NextKeyMarker      string
			NextUploadIdMarker string
			Upload             []struct{ Key, UploadId string }
			CommonPrefixes     []struct{ Prefix string }
		}
		if err := xml.Unmarshal([]byte(lmu), &page); err != nil {
			t.Fatalf("list uploads: %v %s", err, lmu)
		}
		for _, p := range page.CommonPrefixes {
			seenPrefixes = append(seenPrefixes, p.Prefix)
		}
		for _, u := range page.Upload {
			seenKeys = append(seenKeys, u.Key)
		}
		if !page.IsTruncated {
			break
		}
		keyMarker, uploadMarker = page.NextKeyMarker, page.NextUploadIdMarker
	}
	if strings.Join(seenPrefixes, ",") != "a/,dir/" || strings.Join(seenKeys, ",") != "z" {
		t.Fatalf("paginated uploads: prefixes=%v keys=%v", seenPrefixes, seenKeys)
	}

	var listedParts []int
	marker := 0
	for range 5 {
		lp := read(t, h.do("GET", fmt.Sprintf("/b/dir/file.txt?uploadId=%s&max-parts=1&part-number-marker=%d", initOut.UploadId, marker), nil, nil))
		var out struct {
			IsTruncated          bool
			NextPartNumberMarker int
			Part                 []struct {
				PartNumber int
				ETag       string
				Size       int64
			}
		}
		if err := xml.Unmarshal([]byte(lp), &out); err != nil {
			t.Fatalf("list parts: %v %s", err, lp)
		}
		for _, p := range out.Part {
			listedParts = append(listedParts, p.PartNumber)
		}
		if !out.IsTruncated {
			break
		}
		marker = out.NextPartNumberMarker
	}
	if len(listedParts) != 2 || listedParts[0] != 1 || listedParts[1] != 2 {
		t.Fatalf("listed parts: %v", listedParts)
	}

	lpZero := h.do("GET", "/b/dir/file.txt?uploadId="+initOut.UploadId+"&max-parts=0", nil, nil)
	lpZeroBody := read(t, lpZero)
	var zeroOut struct {
		MaxParts             int
		NextPartNumberMarker int
		IsTruncated          bool
		Part                 []struct{ PartNumber int }
	}
	if lpZero.StatusCode != 200 || xml.Unmarshal([]byte(lpZeroBody), &zeroOut) != nil || zeroOut.MaxParts != 0 || len(zeroOut.Part) != 0 {
		t.Fatalf("list parts max-parts=0: %d %s", lpZero.StatusCode, lpZeroBody)
	}

	completeReq := fmt.Sprintf(`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>%s</ETag></Part><Part><PartNumber>2</PartNumber><ETag>%s</ETag></Part></CompleteMultipartUpload>`,
		strings.Trim(etag1, `"`), etag2)
	compResp := h.do("POST", "/b/dir/file.txt?uploadId="+initOut.UploadId, []byte(completeReq), nil)
	compBody := read(t, compResp)
	var compOut struct {
		Location string
		Bucket   string
		Key      string
		ETag     string
	}
	wantETag := `"` + multipartETagHex(p1, p2) + `"`
	if compResp.StatusCode != 200 || xml.Unmarshal([]byte(compBody), &compOut) != nil || compOut.ETag != wantETag || compOut.Bucket != "b" || compOut.Key != "dir/file.txt" {
		t.Fatalf("complete: %d %s (want %s)", compResp.StatusCode, compBody, wantETag)
	}

	getResp := h.do("GET", "/b/dir/file.txt", nil, nil)
	if got := read(t, getResp); got != "hello multipart world\n" || getResp.Header.Get("ETag") != wantETag || getResp.Header.Get("Content-Type") != "text/plain" || getResp.Header.Get("X-Amz-Meta-Created") != "multipart" {
		t.Fatalf("get completed: %d %q %v", getResp.StatusCode, got, getResp.Header)
	}
	headResp := h.do("HEAD", "/b/dir/file.txt", nil, nil)
	if read(t, headResp); headResp.StatusCode != 200 || headResp.Header.Get("ETag") != wantETag || headResp.Header.Get("Content-Length") != fmt.Sprint(len(p1)+len(p2)) {
		t.Fatalf("head completed: %d %v", headResp.StatusCode, headResp.Header)
	}
	wantError(t, h.do("GET", "/b/dir/file.txt?uploadId="+initOut.UploadId, nil, nil), 404, "NoSuchUpload")

	vreq, _ := http.NewRequest("POST", h.srv.URL+"/v.txt?uploads", nil)
	vreq.Host = "other.s3.us-east-1.amazonaws.com"
	vreq.Header.Set("Authorization", sigV4)
	vreq.Header.Set("X-Amz-Date", "20260105T090000Z")
	vreq.Header.Set("X-Amz-Content-Sha256", "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855")
	vresp, err := http.DefaultClient.Do(vreq)
	if err != nil {
		t.Fatal(err)
	}
	var vinit struct{ Bucket, Key, UploadId string }
	vbody := read(t, vresp)
	if xml.Unmarshal([]byte(vbody), &vinit) != nil || vinit.Bucket != "other" || vinit.Key != "v.txt" {
		t.Fatalf("virtual hosted init: %d %s", vresp.StatusCode, vbody)
	}
	vp := []byte("vh")
	pr := h.do("PUT", "/other/v.txt?partNumber=1&uploadId="+vinit.UploadId, vp, nil)
	petag := pr.Header.Get("ETag")
	read(t, pr)
	creq, _ := http.NewRequest("POST", h.srv.URL+"/v.txt?uploadId="+vinit.UploadId, strings.NewReader(`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>`+petag+`</ETag></Part></CompleteMultipartUpload>`))
	creq.Host = "other.s3.us-east-1.amazonaws.com"
	creq.Header.Set("Authorization", sigV4)
	creq.Header.Set("X-Amz-Date", "20260105T090000Z")
	cresp, err := http.DefaultClient.Do(creq)
	if err != nil {
		t.Fatal(err)
	}
	cbody := read(t, cresp)
	var vcomp struct{ Location, Bucket, Key, ETag string }
	if cresp.StatusCode != 200 || xml.Unmarshal([]byte(cbody), &vcomp) != nil || vcomp.Location != "http://other.s3.us-east-1.amazonaws.com/v.txt" {
		t.Fatalf("virtual hosted complete: %d %s", cresp.StatusCode, cbody)
	}
}

func TestMultipartDeterminismAcrossFakes(t *testing.T) {
	runOnce := func(reverseInit bool) (string, string, string) {
		h := start(t, t.TempDir(), "b")
		var u1, u2 struct{ UploadId string }
		if reverseInit {
			read(t, h.do("POST", "/b/z-other?uploads", nil, nil))
		}
		r1 := h.do("POST", "/b/a?uploads", nil, nil)
		b1 := read(t, r1)
		if r1.StatusCode != 200 || xml.Unmarshal([]byte(b1), &u1) != nil || u1.UploadId == "" {
			t.Fatalf("create u1: %d %s", r1.StatusCode, b1)
		}
		r2 := h.do("POST", "/b/b?uploads", nil, nil)
		b2 := read(t, r2)
		if r2.StatusCode != 200 || xml.Unmarshal([]byte(b2), &u2) != nil || u2.UploadId == "" {
			t.Fatalf("create u2: %d %s", r2.StatusCode, b2)
		}
		rp := h.do("PUT", "/b/a?partNumber=1&uploadId="+u1.UploadId, []byte("part-a"), nil)
		read(t, rp)
		if rp.StatusCode != 200 {
			t.Fatalf("upload part: %d", rp.StatusCode)
		}
		md := md5.Sum([]byte("part-a"))
		comp := fmt.Sprintf(`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>"%x"</ETag></Part></CompleteMultipartUpload>`, md)
		rc := h.do("POST", "/b/a?uploadId="+u1.UploadId, []byte(comp), nil)
		bc := read(t, rc)
		var cout struct{ ETag string }
		if rc.StatusCode != 200 || xml.Unmarshal([]byte(bc), &cout) != nil || cout.ETag == "" {
			t.Fatalf("complete: %d %s", rc.StatusCode, bc)
		}
		return u1.UploadId, u2.UploadId, cout.ETag
	}
	a1, a2, ae := runOnce(false)
	b1, b2, be := runOnce(true)
	wantA, wantB := expectedUploadID("b", "a", 1), expectedUploadID("b", "b", 1)
	if a1 != wantA || a2 != wantB || a1 != b1 || a2 != b2 || ae != be {
		t.Fatalf("non-deterministic: (%s,%s,%s) vs (%s,%s,%s) want (%s,%s)", a1, a2, ae, b1, b2, be, wantA, wantB)
	}
}

func TestMultipartChecksumsAndChunked(t *testing.T) {
	h := start(t, t.TempDir(), "b")

	wantError(t, h.do("POST", "/b/x?uploads", nil, map[string]string{"X-Amz-Checksum-Algorithm": "CRC16"}), 400, "InvalidArgument")
	wantError(t, h.do("POST", "/b/x?uploads", nil, map[string]string{"X-Amz-Checksum-Type": "COMPOSITE"}), 400, "InvalidArgument")
	wantError(t, h.do("POST", "/b/x?uploads", nil, map[string]string{"X-Amz-Checksum-Algorithm": "CRC64NVME", "X-Amz-Checksum-Type": "COMPOSITE"}), 400, "InvalidRequest")
	wantError(t, h.do("POST", "/b/x?uploads", nil, map[string]string{"X-Amz-Checksum-Algorithm": "SHA256", "X-Amz-Checksum-Type": "FULL_OBJECT"}), 400, "InvalidRequest")

	var u1 struct{ UploadId string }
	_ = xml.Unmarshal([]byte(read(t, h.do("POST", "/b/crc.txt?uploads", nil, map[string]string{"X-Amz-Checksum-Algorithm": "CRC32"}))), &u1)

	p1 := "first-"
	p2 := "second-chunked\n"
	r1 := h.do("PUT", "/b/crc.txt?partNumber=1&uploadId="+u1.UploadId, []byte(p1), map[string]string{"X-Amz-Checksum-Crc32": crc32Of(p1)})
	read(t, r1)

	wantError(t, h.do("PUT", "/b/crc.txt?partNumber=2&uploadId="+u1.UploadId, []byte(p2), map[string]string{"X-Amz-Checksum-Sha256": b64(make([]byte, 32))}), 400, "BadDigest")
	c256 := sha256.Sum256([]byte(p2))
	wantError(t, h.do("PUT", "/b/crc.txt?partNumber=2&uploadId="+u1.UploadId, []byte(p2), map[string]string{"X-Amz-Checksum-Sha256": b64(c256[:])}), 400, "InvalidRequest")

	chunked := chunk(p2[:6], false) + chunk(p2[6:], false) + "0\r\nx-amz-checksum-crc32:" + crc32Of(p2) + "\r\n\r\n"
	r2 := h.do("PUT", "/b/crc.txt?partNumber=2&uploadId="+u1.UploadId, []byte(chunked), map[string]string{
		"Content-Encoding":             "aws-chunked",
		"X-Amz-Content-Sha256":         "STREAMING-UNSIGNED-PAYLOAD-TRAILER",
		"X-Amz-Decoded-Content-Length": fmt.Sprint(len(p2)),
		"X-Amz-Trailer":                "x-amz-checksum-crc32",
	})
	read(t, r2)

	h1 := crc32.NewIEEE()
	h1.Write([]byte(p1))
	h2 := crc32.NewIEEE()
	h2.Write([]byte(p2))
	comb := crc32.NewIEEE()
	comb.Write(h1.Sum(nil))
	comb.Write(h2.Sum(nil))
	wantComp := b64(comb.Sum(nil)) + "-2"

	m1, m2 := md5.Sum([]byte(p1)), md5.Sum([]byte(p2))
	badPartChkXML := fmt.Sprintf(`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>"%x"</ETag><ChecksumCRC32>AAAAAA==</ChecksumCRC32></Part><Part><PartNumber>2</PartNumber><ETag>"%x"</ETag></Part></CompleteMultipartUpload>`, m1, m2)
	wantError(t, h.do("POST", "/b/crc.txt?uploadId="+u1.UploadId, []byte(badPartChkXML), nil), 400, "InvalidPart")

	goodXML := fmt.Sprintf(`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>"%x"</ETag><ChecksumCRC32>%s</ChecksumCRC32></Part><Part><PartNumber>2</PartNumber><ETag>"%x"</ETag><ChecksumCRC32>%s</ChecksumCRC32></Part></CompleteMultipartUpload>`,
		m1, crc32Of(p1), m2, crc32Of(p2))
	wantError(t, h.do("POST", "/b/crc.txt?uploadId="+u1.UploadId, []byte(goodXML), map[string]string{"X-Amz-Checksum-Sha256": b64(c256[:])}), 400, "InvalidRequest")
	wantError(t, h.do("POST", "/b/crc.txt?uploadId="+u1.UploadId, []byte(goodXML), map[string]string{"X-Amz-Checksum-Crc32": wantComp, "X-Amz-Checksum-Sha256": b64(c256[:])}), 400, "InvalidRequest")
	compResp := h.do("POST", "/b/crc.txt?uploadId="+u1.UploadId, []byte(goodXML), nil)
	compBody := read(t, compResp)
	var cout struct {
		ChecksumCRC32 string
		ChecksumType  string
	}
	if compResp.StatusCode != 200 || xml.Unmarshal([]byte(compBody), &cout) != nil || cout.ChecksumCRC32 != wantComp || cout.ChecksumType != "COMPOSITE" {
		t.Fatalf("composite complete: %d %s (want %s)", compResp.StatusCode, compBody, wantComp)
	}
	getResp := h.do("GET", "/b/crc.txt", nil, map[string]string{"X-Amz-Checksum-Mode": "ENABLED"})
	if got := read(t, getResp); got != p1+p2 || getResp.Header.Get("X-Amz-Checksum-Crc32") != wantComp || getResp.Header.Get("X-Amz-Checksum-Type") != "COMPOSITE" {
		t.Fatalf("get composite checksum: %q %v", got, getResp.Header)
	}

	var u2 struct{ UploadId string }
	_ = xml.Unmarshal([]byte(read(t, h.do("POST", "/b/full.txt?uploads", nil, map[string]string{"X-Amz-Checksum-Algorithm": "CRC64NVME"}))), &u2)
	read(t, h.do("PUT", "/b/full.txt?partNumber=1&uploadId="+u2.UploadId, []byte("1234"), nil))
	read(t, h.do("PUT", "/b/full.txt?partNumber=2&uploadId="+u2.UploadId, []byte("56789"), nil))
	ma, mb := md5.Sum([]byte("1234")), md5.Sum([]byte("56789"))
	nvme := crc64.New(crc64NVME)
	nvme.Write([]byte("123456789"))
	wantNVME := b64(nvme.Sum(nil))
	c2 := h.do("POST", "/b/full.txt?uploadId="+u2.UploadId, []byte(fmt.Sprintf(`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>"%x"</ETag></Part><Part><PartNumber>2</PartNumber><ETag>"%x"</ETag></Part></CompleteMultipartUpload>`, ma, mb)), nil)
	read(t, c2)
	g2 := h.do("GET", "/b/full.txt", nil, map[string]string{"X-Amz-Checksum-Mode": "ENABLED"})
	if read(t, g2); g2.Header.Get("X-Amz-Checksum-Crc64nvme") != wantNVME || g2.Header.Get("X-Amz-Checksum-Type") != "FULL_OBJECT" {
		t.Fatalf("full object nvme: %v", g2.Header)
	}
}

func TestMultipartErrorsAndAbort(t *testing.T) {
	h := start(t, t.TempDir(), "b")

	wantError(t, h.do("POST", "/nope/k?uploads", nil, nil), 404, "NoSuchBucket")
	wantError(t, h.do("GET", "/nope?uploads", nil, nil), 404, "NoSuchBucket")
	wantError(t, h.do("GET", "/b/k?uploadId=missing", nil, nil), 404, "NoSuchUpload")
	wantError(t, h.do("DELETE", "/b/k?uploadId=missing", nil, nil), 404, "NoSuchUpload")

	var u struct{ UploadId string }
	_ = xml.Unmarshal([]byte(read(t, h.do("POST", "/b/k?uploads", nil, nil))), &u)

	wantError(t, h.do("PUT", "/b/other?partNumber=1&uploadId="+u.UploadId, []byte("x"), nil), 404, "NoSuchUpload")
	wantError(t, h.do("PUT", "/b/k?partNumber=0&uploadId="+u.UploadId, []byte("x"), nil), 400, "InvalidArgument")
	wantError(t, h.do("PUT", "/b/k?partNumber=10001&uploadId="+u.UploadId, []byte("x"), nil), 400, "InvalidArgument")

	p1 := []byte("abc")
	p2 := []byte("def")
	m1, m2 := md5.Sum(p1), md5.Sum(p2)
	read(t, h.do("PUT", "/b/k?partNumber=1&uploadId="+u.UploadId, p1, nil))
	read(t, h.do("PUT", "/b/k?partNumber=2&uploadId="+u.UploadId, p2, nil))

	wantError(t, h.do("POST", "/b/k?uploadId="+u.UploadId, []byte(`<CompleteMultipartUpload></CompleteMultipartUpload>`), nil), 400, "MalformedXML")
	wantError(t, h.do("POST", "/b/k?uploadId="+u.UploadId, []byte(`not xml`), nil), 400, "MalformedXML")
	wantError(t, h.do("POST", "/b/k?uploadId="+u.UploadId, []byte(fmt.Sprintf(`<CompleteMultipartUpload><Part><PartNumber>2</PartNumber><ETag>"%x"</ETag></Part><Part><PartNumber>1</PartNumber><ETag>"%x"</ETag></Part></CompleteMultipartUpload>`, m2, m1)), nil), 400, "InvalidPartOrder")
	wantError(t, h.do("POST", "/b/k?uploadId="+u.UploadId, []byte(fmt.Sprintf(`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>"%x"</ETag></Part><Part><PartNumber>3</PartNumber><ETag>"%x"</ETag></Part></CompleteMultipartUpload>`, m1, m2)), nil), 400, "InvalidPart")
	wantError(t, h.do("POST", "/b/k?uploadId="+u.UploadId, []byte(fmt.Sprintf(`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>"deadbeef"</ETag></Part></CompleteMultipartUpload>`)), nil), 400, "InvalidPart")

	if resp := h.do("DELETE", "/b/k?uploadId="+u.UploadId, nil, nil); read(t, resp) != "" || resp.StatusCode != 204 {
		t.Fatalf("abort: %d", resp.StatusCode)
	}
	wantError(t, h.do("PUT", "/b/k?partNumber=1&uploadId="+u.UploadId, p1, nil), 404, "NoSuchUpload")
	wantError(t, h.do("GET", "/b/k?uploadId="+u.UploadId, nil, nil), 404, "NoSuchUpload")
	if resp := h.do("DELETE", "/b", nil, nil); read(t, resp) != "" || resp.StatusCode != 204 {
		t.Fatalf("delete bucket after abort: %d", resp.StatusCode)
	}

	read(t, h.do("PUT", "/big", nil, nil))
	var bigUpload struct{ UploadId string }
	_ = xml.Unmarshal([]byte(read(t, h.do("POST", "/big/huge?uploads", nil, nil))), &bigUpload)
	halfPlus := bytes.Repeat([]byte{'a'}, BodyLimit/2+1)
	mh := md5.Sum(halfPlus)
	read(t, h.do("PUT", "/big/huge?partNumber=1&uploadId="+bigUpload.UploadId, halfPlus, nil))
	read(t, h.do("PUT", "/big/huge?partNumber=2&uploadId="+bigUpload.UploadId, halfPlus, nil))
	wantError(t, h.do("POST", "/big/huge?uploadId="+bigUpload.UploadId, []byte(fmt.Sprintf(`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>"%x"</ETag></Part><Part><PartNumber>2</PartNumber><ETag>"%x"</ETag></Part></CompleteMultipartUpload>`, mh, mh)), nil), 400, "EntityTooLarge")
}

func TestMultipartPersistenceAndGC(t *testing.T) {
	dir := t.TempDir()
	h := start(t, dir, "b")

	var keepUpload, abortUpload struct{ UploadId string }
	_ = xml.Unmarshal([]byte(read(t, h.do("POST", "/b/keep.txt?uploads", nil, nil))), &keepUpload)
	_ = xml.Unmarshal([]byte(read(t, h.do("POST", "/b/abort.txt?uploads", nil, nil))), &abortUpload)

	keepBytes := []byte("keep-part-data")
	abortBytes := []byte("abort-only-data")
	read(t, h.do("PUT", "/b/keep.txt?partNumber=1&uploadId="+keepUpload.UploadId, keepBytes, nil))
	read(t, h.do("PUT", "/b/abort.txt?partNumber=1&uploadId="+abortUpload.UploadId, abortBytes, nil))
	read(t, h.do("DELETE", "/b/abort.txt?uploadId="+abortUpload.UploadId, nil, nil))
	h.stop()

	blobs, err := os.ReadDir(filepath.Join(dir, "blobs"))
	if err != nil || len(blobs) != 1 {
		t.Fatalf("only active upload blob should survive GC: %v %v", blobs, err)
	}
	objsDuring, err := Objects(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := objsDuring["s3-upload://b/keep.txt/"+keepUpload.UploadId]; !ok {
		t.Fatalf("expected active upload marker in Objects: %v", objsDuring)
	}
	if partFile, ok := objsDuring["s3-upload://b/keep.txt/"+keepUpload.UploadId+"/part-00001"]; !ok || !partFile.Text {
		t.Fatalf("expected active part 1 in Objects: %v", objsDuring)
	}
	if _, abortedPresent := objsDuring["s3-upload://b/abort.txt/"+abortUpload.UploadId]; abortedPresent {
		t.Fatalf("aborted upload must not be exported in Objects: %v", objsDuring)
	}

	again := start(t, dir)
	mk := md5.Sum(keepBytes)
	comp := fmt.Sprintf(`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>"%x"</ETag></Part></CompleteMultipartUpload>`, mk)
	if resp := again.do("POST", "/b/keep.txt?uploadId="+keepUpload.UploadId, []byte(comp), nil); read(t, resp) == "" || resp.StatusCode != 200 {
		t.Fatalf("complete after reopen: %d", resp.StatusCode)
	}
	if got := read(t, again.do("GET", "/b/keep.txt", nil, nil)); got != string(keepBytes) {
		t.Fatalf("get after reopen: %q", got)
	}
	again.stop()
	objsAfter, err := Objects(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, activeLeft := objsAfter["s3-upload://b/keep.txt/"+keepUpload.UploadId]; activeLeft {
		t.Fatalf("completed upload must leave Objects s3-upload entries: %v", objsAfter)
	}
	if _, objPresent := objsAfter["s3://b/keep.txt"]; !objPresent || len(objsAfter) != 1 {
		t.Fatalf("expected only completed object after complete: %v", objsAfter)
	}
	if objsAfter["s3://b/keep.txt"].ETag == "" {
		t.Fatalf("completed multipart object must export ETag in Objects: %+v", objsAfter["s3://b/keep.txt"])
	}

	dSingle := t.TempDir()
	hSingle := start(t, dSingle, "b")
	putSingle := hSingle.do("PUT", "/b/keep.txt", keepBytes, nil)
	if read(t, putSingle); putSingle.StatusCode != 200 {
		t.Fatalf("single put: %d", putSingle.StatusCode)
	}
	hSingle.stop()
	objsSingle, err := Objects(dSingle)
	if err != nil {
		t.Fatal(err)
	}
	if objsSingle["s3://b/keep.txt"].ETag != "" {
		t.Fatalf("single-part object should not populate multipart ETag: %+v", objsSingle["s3://b/keep.txt"])
	}

	dChk := t.TempDir()
	hChk := start(t, dChk, "b")
	var chkInit struct{ UploadId string }
	chkResp := hChk.do("POST", "/b/pending.txt?uploads", nil, map[string]string{"X-Amz-Checksum-Algorithm": "SHA256"})
	if xml.Unmarshal([]byte(read(t, chkResp)), &chkInit) != nil || chkResp.StatusCode != 200 {
		t.Fatalf("init chk upload: %d", chkResp.StatusCode)
	}
	hChk.stop()
	objsChk, err := Objects(dChk)
	if err != nil {
		t.Fatal(err)
	}
	if got := objsChk["s3-upload://b/pending.txt/"+chkInit.UploadId].Checksum; got != "SHA256/COMPOSITE" {
		t.Fatalf("expected upload Checksum SHA256/COMPOSITE, got %q", got)
	}
}

func TestCompleteMultipartRejectsConcurrentPartReplacement(t *testing.T) {
	h := start(t, t.TempDir(), "b")
	var initOut struct{ UploadId string }
	initResp := h.do("POST", "/b/race.txt?uploads", nil, nil)
	if xml.Unmarshal([]byte(read(t, initResp)), &initOut) != nil || initResp.StatusCode != 200 {
		t.Fatalf("init: %d", initResp.StatusCode)
	}

	v1 := []byte("part-v1")
	v2 := []byte("part-v2-replaced")
	m1 := md5.Sum(v1)
	m2 := md5.Sum(v2)
	if r1 := h.do("PUT", "/b/race.txt?partNumber=1&uploadId="+initOut.UploadId, v1, nil); read(t, r1) != "" || r1.StatusCode != 200 {
		t.Fatalf("put v1: %d", r1.StatusCode)
	}

	var once sync.Once
	paused := make(chan struct{})
	resume := make(chan struct{})
	beforeCompletePublishHook = func() {
		once.Do(func() {
			close(paused)
			<-resume
		})
	}
	defer func() { beforeCompletePublishHook = nil }()

	compDone := make(chan *http.Response, 1)
	go func() {
		compXML := fmt.Sprintf(`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>"%x"</ETag></Part></CompleteMultipartUpload>`, m1)
		compDone <- h.do("POST", "/b/race.txt?uploadId="+initOut.UploadId, []byte(compXML), nil)
	}()

	<-paused
	if r2 := h.do("PUT", "/b/race.txt?partNumber=1&uploadId="+initOut.UploadId, v2, nil); read(t, r2) != "" || r2.StatusCode != 200 {
		close(resume)
		t.Fatalf("put v2: %d", r2.StatusCode)
	}
	close(resume)

	wantError(t, <-compDone, 400, "InvalidPart")
	wantError(t, h.do("GET", "/b/race.txt", nil, nil), 404, "NoSuchKey")

	compV2 := fmt.Sprintf(`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>"%x"</ETag></Part></CompleteMultipartUpload>`, m2)
	if rc := h.do("POST", "/b/race.txt?uploadId="+initOut.UploadId, []byte(compV2), nil); read(t, rc) == "" || rc.StatusCode != 200 {
		t.Fatalf("complete v2: %d", rc.StatusCode)
	}
	if got := read(t, h.do("GET", "/b/race.txt", nil, nil)); got != string(v2) {
		t.Fatalf("expected replaced part content %q, got %q", v2, got)
	}
}

func TestMultipartObjectWriteClassification(t *testing.T) {
	cases := []struct {
		name string
		call record.Call
		want bool
	}{
		{"put_object", record.Call{Service: "s3", Kind: record.Request, Method: "PUT", Path: "/b/k", Status: 200}, true},
		{"upload_part", record.Call{Service: "s3", Kind: record.Request, Method: "PUT", Path: "/b/k", Query: map[string]any{"partNumber": "1", "uploadId": "u1"}, Status: 200}, true},
		{"create_multipart", record.Call{Service: "s3", Kind: record.Request, Method: "POST", Path: "/b/k", Query: map[string]any{"uploads": ""}, Status: 200}, true},
		{"complete_multipart", record.Call{Service: "s3", Kind: record.Request, Method: "POST", Path: "/b/k", Query: map[string]any{"uploadId": "u1"}, Status: 200}, true},
		{"delete_object", record.Call{Service: "s3", Kind: record.Request, Method: "DELETE", Path: "/b/k", Status: 204}, true},
		{"abort_multipart", record.Call{Service: "s3", Kind: record.Request, Method: "DELETE", Path: "/b/k", Query: map[string]any{"uploadId": "u1"}, Status: 204}, false},
		{"list_parts", record.Call{Service: "s3", Kind: record.Request, Method: "GET", Path: "/b/k", Query: map[string]any{"uploadId": "u1"}, Status: 200}, false},
		{"list_uploads", record.Call{Service: "s3", Kind: record.Request, Method: "GET", Path: "/b", Query: map[string]any{"uploads": ""}, Status: 200}, false},
		{"failed_create", record.Call{Service: "s3", Kind: record.Request, Method: "POST", Path: "/b/k", Query: map[string]any{"uploads": ""}, Status: 404}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, got := Kind.Entries(tc.call); got != tc.want {
				t.Fatalf("got %v, want %v for %+v", got, tc.want, tc.call)
			}
		})
	}
}

func TestCompleteMultipartChecksumTypeValidation(t *testing.T) {
	h := start(t, t.TempDir(), "b")
	partBody := []byte("hello multipart")
	md := md5.Sum(partBody)
	completeXML := fmt.Sprintf(`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>"%x"</ETag></Part></CompleteMultipartUpload>`, md)

	var initComp struct{ UploadId string }
	resp := h.do("POST", "/b/comp.txt?uploads", nil, map[string]string{
		"X-Amz-Checksum-Algorithm": "CRC32",
		"X-Amz-Checksum-Type":      "COMPOSITE",
	})
	if err := xml.Unmarshal([]byte(read(t, resp)), &initComp); err != nil || resp.StatusCode != 200 {
		t.Fatalf("init composite: %d %v", resp.StatusCode, err)
	}
	if up := h.do("PUT", "/b/comp.txt?partNumber=1&uploadId="+initComp.UploadId, partBody, nil); read(t, up) != "" || up.StatusCode != 200 {
		t.Fatalf("upload composite part: %d", up.StatusCode)
	}
	wantError(t, h.do("POST", "/b/comp.txt?uploadId="+initComp.UploadId, []byte(completeXML), map[string]string{
		"X-Amz-Checksum-Type": "FULL_OBJECT",
	}), 400, "BadDigest")
	wantError(t, h.do("GET", "/b/comp.txt", nil, nil), 404, "NoSuchKey")

	okComp := h.do("POST", "/b/comp.txt?uploadId="+initComp.UploadId, []byte(completeXML), map[string]string{
		"X-Amz-Checksum-Type": "COMPOSITE",
	})
	if read(t, okComp) == "" || okComp.StatusCode != 200 || okComp.Header.Get("X-Amz-Checksum-Type") != "COMPOSITE" {
		t.Fatalf("complete composite match: %d %v", okComp.StatusCode, okComp.Header)
	}

	var initFull struct{ UploadId string }
	resp = h.do("POST", "/b/full.txt?uploads", nil, map[string]string{
		"X-Amz-Checksum-Algorithm": "CRC32",
		"X-Amz-Checksum-Type":      "FULL_OBJECT",
	})
	if err := xml.Unmarshal([]byte(read(t, resp)), &initFull); err != nil || resp.StatusCode != 200 {
		t.Fatalf("init full: %d %v", resp.StatusCode, err)
	}
	if up := h.do("PUT", "/b/full.txt?partNumber=1&uploadId="+initFull.UploadId, partBody, nil); read(t, up) != "" || up.StatusCode != 200 {
		t.Fatalf("upload full part: %d", up.StatusCode)
	}
	wantError(t, h.do("POST", "/b/full.txt?uploadId="+initFull.UploadId, []byte(completeXML), map[string]string{
		"X-Amz-Checksum-Type": "COMPOSITE",
	}), 400, "BadDigest")
	wantError(t, h.do("POST", "/b/full.txt?uploadId="+initFull.UploadId, []byte(completeXML), map[string]string{
		"X-Amz-Checksum-Type": "BOGUS",
	}), 400, "InvalidArgument")

	dNone := t.TempDir()
	hNone := start(t, dNone, "b")
	for _, tc := range []struct {
		key string
		chk string
	}{
		{"late-wrong.txt", "AAAAAA=="},
		{"late-valid.txt", crc32Of(string(partBody))},
	} {
		var initNone struct{ UploadId string }
		resp := hNone.do("POST", "/b/"+tc.key+"?uploads", nil, nil)
		if err := xml.Unmarshal([]byte(read(t, resp)), &initNone); err != nil || resp.StatusCode != 200 {
			t.Fatalf("init %s: %d %v", tc.key, resp.StatusCode, err)
		}
		if up := hNone.do("PUT", "/b/"+tc.key+"?partNumber=1&uploadId="+initNone.UploadId, partBody, nil); read(t, up) != "" || up.StatusCode != 200 {
			t.Fatalf("upload %s part: %d", tc.key, up.StatusCode)
		}
		wantError(t, hNone.do("POST", "/b/"+tc.key+"?uploadId="+initNone.UploadId, []byte(completeXML), map[string]string{
			"X-Amz-Checksum-Type": "FULL_OBJECT",
		}), 400, "BadDigest")
		wantError(t, hNone.do("POST", "/b/"+tc.key+"?uploadId="+initNone.UploadId, []byte(completeXML), map[string]string{
			"X-Amz-Checksum-Type":  "COMPOSITE",
			"X-Amz-Checksum-Crc32": tc.chk,
		}), 400, "BadDigest")
		okNone := hNone.do("POST", "/b/"+tc.key+"?uploadId="+initNone.UploadId, []byte(completeXML), map[string]string{
			"X-Amz-Checksum-Crc32": tc.chk,
		})
		if read(t, okNone) == "" || okNone.StatusCode != 200 ||
			okNone.Header.Get("X-Amz-Checksum-Crc32") != "" ||
			okNone.Header.Get("X-Amz-Checksum-Type") != "" {
			t.Fatalf("complete %s late checksum: %d %v", tc.key, okNone.StatusCode, okNone.Header)
		}
		hd := hNone.do("HEAD", "/b/"+tc.key, nil, map[string]string{"X-Amz-Checksum-Mode": "ENABLED"})
		if read(t, hd) != "" || hd.StatusCode != 200 ||
			hd.Header.Get("X-Amz-Checksum-Crc32") != "" ||
			hd.Header.Get("X-Amz-Checksum-Type") != "" {
			t.Fatalf("head %s late checksum: %d %v", tc.key, hd.StatusCode, hd.Header)
		}
	}
	hNone.stop()
	objsNone, err := Objects(dNone)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"s3://b/late-wrong.txt", "s3://b/late-valid.txt"} {
		if objsNone[k].Checksum != "" {
			t.Fatalf("%s unexpectedly persisted late checksum: %+v", k, objsNone[k])
		}
	}
}

func TestCompleteMultipartCompositeConsecutiveParts(t *testing.T) {
	h := start(t, t.TempDir(), "b")
	p1 := []byte("first-")
	p3 := []byte("third")
	e1 := fmt.Sprintf(`"%x"`, md5.Sum(p1))
	e3 := fmt.Sprintf(`"%x"`, md5.Sum(p3))

	var initComp struct{ UploadId string }
	resp := h.do("POST", "/b/comp-gap.txt?uploads", nil, map[string]string{
		"X-Amz-Checksum-Algorithm": "CRC32",
		"X-Amz-Checksum-Type":      "COMPOSITE",
	})
	if err := xml.Unmarshal([]byte(read(t, resp)), &initComp); err != nil || resp.StatusCode != 200 {
		t.Fatalf("init comp gap: %d %v", resp.StatusCode, err)
	}
	if up := h.do("PUT", "/b/comp-gap.txt?partNumber=1&uploadId="+initComp.UploadId, p1, nil); read(t, up) != "" || up.StatusCode != 200 {
		t.Fatalf("put part 1: %d", up.StatusCode)
	}
	if up := h.do("PUT", "/b/comp-gap.txt?partNumber=3&uploadId="+initComp.UploadId, p3, nil); read(t, up) != "" || up.StatusCode != 200 {
		t.Fatalf("put part 3: %d", up.StatusCode)
	}
	wantError(t, h.do("POST", "/b/comp-gap.txt?uploadId="+initComp.UploadId, []byte(fmt.Sprintf(
		`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>%s</ETag></Part><Part><PartNumber>3</PartNumber><ETag>%s</ETag></Part></CompleteMultipartUpload>`,
		e1, e3,
	)), nil), 400, "InvalidPartOrder")
	wantError(t, h.do("POST", "/b/comp-gap.txt?uploadId="+initComp.UploadId, []byte(fmt.Sprintf(
		`<CompleteMultipartUpload><Part><PartNumber>3</PartNumber><ETag>%s</ETag></Part></CompleteMultipartUpload>`,
		e3,
	)), nil), 400, "InvalidPartOrder")
	wantError(t, h.do("GET", "/b/comp-gap.txt", nil, nil), 404, "NoSuchKey")

	var initStd struct{ UploadId string }
	resp = h.do("POST", "/b/std-gap.txt?uploads", nil, nil)
	if err := xml.Unmarshal([]byte(read(t, resp)), &initStd); err != nil || resp.StatusCode != 200 {
		t.Fatalf("init std gap: %d %v", resp.StatusCode, err)
	}
	if up := h.do("PUT", "/b/std-gap.txt?partNumber=1&uploadId="+initStd.UploadId, p1, nil); read(t, up) != "" || up.StatusCode != 200 {
		t.Fatalf("put std part 1: %d", up.StatusCode)
	}
	if up := h.do("PUT", "/b/std-gap.txt?partNumber=3&uploadId="+initStd.UploadId, p3, nil); read(t, up) != "" || up.StatusCode != 200 {
		t.Fatalf("put std part 3: %d", up.StatusCode)
	}
	okStd := h.do("POST", "/b/std-gap.txt?uploadId="+initStd.UploadId, []byte(fmt.Sprintf(
		`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>%s</ETag></Part><Part><PartNumber>3</PartNumber><ETag>%s</ETag></Part></CompleteMultipartUpload>`,
		e1, e3,
	)), nil)
	if read(t, okStd) == "" || okStd.StatusCode != 200 {
		t.Fatalf("complete std gap: %d", okStd.StatusCode)
	}
	if got := read(t, h.do("GET", "/b/std-gap.txt", nil, nil)); got != "first-third" {
		t.Fatalf("std gap body = %q", got)
	}

	var initFull struct{ UploadId string }
	resp = h.do("POST", "/b/full-gap.txt?uploads", nil, map[string]string{
		"X-Amz-Checksum-Algorithm": "CRC32",
		"X-Amz-Checksum-Type":      "FULL_OBJECT",
	})
	if err := xml.Unmarshal([]byte(read(t, resp)), &initFull); err != nil || resp.StatusCode != 200 {
		t.Fatalf("init full gap: %d %v", resp.StatusCode, err)
	}
	if up := h.do("PUT", "/b/full-gap.txt?partNumber=1&uploadId="+initFull.UploadId, p1, nil); read(t, up) != "" || up.StatusCode != 200 {
		t.Fatalf("put full part 1: %d", up.StatusCode)
	}
	if up := h.do("PUT", "/b/full-gap.txt?partNumber=3&uploadId="+initFull.UploadId, p3, nil); read(t, up) != "" || up.StatusCode != 200 {
		t.Fatalf("put full part 3: %d", up.StatusCode)
	}
	okFull := h.do("POST", "/b/full-gap.txt?uploadId="+initFull.UploadId, []byte(fmt.Sprintf(
		`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>%s</ETag></Part><Part><PartNumber>3</PartNumber><ETag>%s</ETag></Part></CompleteMultipartUpload>`,
		e1, e3,
	)), nil)
	if read(t, okFull) == "" || okFull.StatusCode != 200 ||
		okFull.Header.Get("X-Amz-Checksum-Type") != "FULL_OBJECT" ||
		okFull.Header.Get("X-Amz-Checksum-Crc32") != crc32Of("first-third") {
		t.Fatalf("complete full gap: %d %v", okFull.StatusCode, okFull.Header)
	}
}

func TestListMultipartUploadsDelimiterKeyMarker(t *testing.T) {
	h := start(t, t.TempDir(), "b")
	for _, k := range []string{"a/1", "a/2", "b/1"} {
		resp := h.do("POST", "/b/"+k+"?uploads", nil, nil)
		if read(t, resp) == "" || resp.StatusCode != 200 {
			t.Fatalf("init %s: %d", k, resp.StatusCode)
		}
	}

	type listOut struct {
		Upload         []struct{ Key string }
		CommonPrefixes []struct{ Prefix string }
	}
	list := func(marker string) listOut {
		resp := h.do("GET", "/b?uploads&delimiter=/&key-marker="+marker, nil, nil)
		var out listOut
		if err := xml.Unmarshal([]byte(read(t, resp)), &out); err != nil || resp.StatusCode != 200 {
			t.Fatalf("list marker=%s: %d %v", marker, resp.StatusCode, err)
		}
		return out
	}

	gotPrefixMarker := list("a/")
	if len(gotPrefixMarker.Upload) != 0 || len(gotPrefixMarker.CommonPrefixes) != 1 || gotPrefixMarker.CommonPrefixes[0].Prefix != "b/" {
		t.Fatalf("marker=a/: got %+v, want only CommonPrefixes=[b/]", gotPrefixMarker)
	}
	gotKeyMarker := list("a/1")
	if len(gotKeyMarker.Upload) != 0 || len(gotKeyMarker.CommonPrefixes) != 1 || gotKeyMarker.CommonPrefixes[0].Prefix != "b/" {
		t.Fatalf("marker=a/1: got %+v, want only CommonPrefixes=[b/]", gotKeyMarker)
	}
	gotBefore := list("a")
	if len(gotBefore.Upload) != 0 || len(gotBefore.CommonPrefixes) != 2 || gotBefore.CommonPrefixes[0].Prefix != "a/" || gotBefore.CommonPrefixes[1].Prefix != "b/" {
		t.Fatalf("marker=a: got %+v, want [a/ b/]", gotBefore)
	}
}

func TestListPartsPreservesUploadTimestamp(t *testing.T) {
	dir := t.TempDir()
	var clockMu sync.Mutex
	now := clock
	getClock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	setClock := func(ts time.Time) {
		clockMu.Lock()
		now = ts
		clockMu.Unlock()
	}

	openFake := func() *harness {
		log := filepath.Join(t.TempDir(), "calls.jsonl")
		rec, err := record.Create(log)
		if err != nil {
			t.Fatal(err)
		}
		f, err := New(dir, []string{"b"}, getClock, rec, record.NewActivity())
		if err != nil {
			t.Fatal(err)
		}
		h := &harness{t: t, dir: dir, f: f, srv: httptest.NewServer(f), rec: rec, log: log}
		t.Cleanup(h.stop)
		return h
	}

	h1 := openFake()
	var initOut struct{ UploadId string }
	resp := h1.do("POST", "/b/ts.txt?uploads", nil, nil)
	if err := xml.Unmarshal([]byte(read(t, resp)), &initOut); err != nil || resp.StatusCode != 200 {
		t.Fatalf("init: %d %v", resp.StatusCode, err)
	}
	if up := h1.do("PUT", "/b/ts.txt?partNumber=1&uploadId="+initOut.UploadId, []byte("part-one"), nil); read(t, up) != "" || up.StatusCode != 200 {
		t.Fatalf("put part 1: %d", up.StatusCode)
	}

	type partsOut struct {
		Part []struct {
			PartNumber   int
			LastModified string
		}
	}
	listParts := func(h *harness) partsOut {
		r := h.do("GET", "/b/ts.txt?uploadId="+initOut.UploadId, nil, nil)
		var out partsOut
		if err := xml.Unmarshal([]byte(read(t, r)), &out); err != nil || r.StatusCode != 200 {
			t.Fatalf("listParts: %d %v", r.StatusCode, err)
		}
		return out
	}

	p1 := listParts(h1)
	if len(p1.Part) != 1 || p1.Part[0].LastModified != "2026-01-05T09:00:00.000Z" {
		t.Fatalf("initial listParts = %+v", p1)
	}

	setClock(clock.Add(5 * time.Minute))
	p1Later := listParts(h1)
	if len(p1Later.Part) != 1 || p1Later.Part[0].LastModified != "2026-01-05T09:00:00.000Z" {
		t.Fatalf("listParts after clock advance changed part 1 timestamp: %+v", p1Later)
	}

	if up := h1.do("PUT", "/b/ts.txt?partNumber=2&uploadId="+initOut.UploadId, []byte("part-two"), nil); read(t, up) != "" || up.StatusCode != 200 {
		t.Fatalf("put part 2: %d", up.StatusCode)
	}
	h1.stop()

	setClock(clock.Add(10 * time.Minute))
	h2 := openFake()
	reopened := listParts(h2)
	if len(reopened.Part) != 2 ||
		reopened.Part[0].LastModified != "2026-01-05T09:00:00.000Z" ||
		reopened.Part[1].LastModified != "2026-01-05T09:05:00.000Z" {
		t.Fatalf("reopened listParts = %+v", reopened)
	}
}
