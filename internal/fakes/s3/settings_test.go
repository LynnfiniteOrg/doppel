package s3

import (
	"crypto/md5"
	"crypto/sha512"
	"encoding/xml"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var everySetting = map[string]string{
	"Cache-Control":                                   "private, max-age=60",
	"Content-Disposition":                             `attachment; filename="invoice.csv"`,
	"Content-Encoding":                                "gzip",
	"Content-Language":                                "de",
	"Expires":                                         "Thu, 01 Dec 2033 16:00:00 GMT",
	"X-Amz-Storage-Class":                             "STANDARD_IA",
	"X-Amz-Tagging":                                   "team=billing&kind=a%20b",
	"X-Amz-Website-Redirect-Location":                 "/new",
	"X-Amz-Server-Side-Encryption":                    "aws:kms",
	"X-Amz-Server-Side-Encryption-Aws-Kms-Key-Id":     "alias/invoices",
	"X-Amz-Server-Side-Encryption-Context":            b64([]byte(`{"b":"2","a":"1"}`)),
	"X-Amz-Server-Side-Encryption-Bucket-Key-Enabled": "true",
	"X-Amz-Object-Lock-Mode":                          "COMPLIANCE",
	"X-Amz-Object-Lock-Retain-Until-Date":             "2033-01-01T02:00:00+02:00",
	"X-Amz-Object-Lock-Legal-Hold":                    "ON",
	"X-Amz-Object-Lock-Event-Hold":                    "ON",
	"X-Amz-Object-Lock-Event-Hold-Duration-Days":      "30",
}

var everySettingCompared = map[string]string{
	"CacheControl":                    "private, max-age=60",
	"ContentDisposition":              `attachment; filename="invoice.csv"`,
	"ContentEncoding":                 "gzip",
	"ContentLanguage":                 "de",
	"Expires":                         "Thu, 01 Dec 2033 16:00:00 GMT",
	"StorageClass":                    "STANDARD_IA",
	"Tagging team":                    "billing",
	"Tagging kind":                    "a b",
	"WebsiteRedirectLocation":         "/new",
	"ServerSideEncryption":            "aws:kms",
	"SSEKMSKeyId":                     "alias/invoices",
	"SSEKMSEncryptionContext":         `{"a":"1","b":"2"}`,
	"BucketKeyEnabled":                "true",
	"ObjectLockMode":                  "COMPLIANCE",
	"ObjectLockRetainUntilDate":       "2033-01-01T00:00:00.000Z",
	"ObjectLockLegalHoldStatus":       "ON",
	"ObjectLockEventHold":             "ON",
	"ObjectLockEventHoldDurationDays": "30",
	"who":                             "me",
}

func (h *harness) multipart(path, body string, header map[string]string) [3]*http.Response {
	h.t.Helper()
	created := h.do("POST", path+"?uploads", nil, header)
	var out struct{ UploadId string }
	if text := read(h.t, created); created.StatusCode != 200 || xml.Unmarshal([]byte(text), &out) != nil {
		h.t.Fatalf("create: %d %s", created.StatusCode, text)
	}
	part := h.do("PUT", path+"?partNumber=1&uploadId="+out.UploadId, []byte(body), nil)
	read(h.t, part)
	done := h.do("POST", path+"?uploadId="+out.UploadId, []byte(fmt.Sprintf(
		`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>"%x"</ETag></Part></CompleteMultipartUpload>`, md5.Sum([]byte(body)))), nil)
	if text := read(h.t, done); done.StatusCode != 200 {
		h.t.Fatalf("complete: %d %s", done.StatusCode, text)
	}
	return [3]*http.Response{created, part, done}
}

func TestUploadSettings(t *testing.T) {
	dir := t.TempDir()
	h := start(t, dir, "b")
	sent := maps.Clone(everySetting)
	sent["X-Amz-Meta-Who"] = "me"
	put := h.do("PUT", "/b/put", []byte("x"), sent)
	if text := read(t, put); put.StatusCode != 200 {
		t.Fatalf("put: %d %s", put.StatusCode, text)
	}
	many := h.multipart("/b/many", "x", sent)
	read(t, h.do("POST", "/b/open?uploads", nil, sent))

	const sse = "X-Amz-Server-Side-Encryption"
	for name, resp := range map[string]*http.Response{"put": put, "create": many[0], "part": many[1], "complete": many[2]} {
		for _, header := range []string{sse, sse + "-Aws-Kms-Key-Id", sse + "-Bucket-Key-Enabled"} {
			if got := resp.Header.Get(header); got != everySetting[header] {
				t.Errorf("%s answers %s: %q", name, header, got)
			}
		}
	}
	if put.Header.Get(sse+"-Context") == "" || many[0].Header.Get(sse+"-Context") == "" || put.Header.Get("Cache-Control") != "" {
		t.Errorf("put: %v, create: %v", put.Header, many[0].Header)
	}

	h.stop()
	h = start(t, dir)
	for _, key := range []string{"put", "many"} {
		for _, method := range []string{"GET", "HEAD"} {
			resp := h.do(method, "/b/"+key, nil, map[string]string{"Accept-Encoding": "identity"})
			read(t, resp)
			for header, want := range everySetting {
				switch header {
				case "X-Amz-Tagging", sse + "-Context":
					want = ""
				case "X-Amz-Object-Lock-Retain-Until-Date":
					want = "2033-01-01T00:00:00.000Z"
				}
				if got := resp.Header.Get(header); got != want {
					t.Errorf("%s %s: %s is %q, want %q", method, key, header, got, want)
				}
			}
			if got := resp.Header.Get("X-Amz-Tagging-Count"); got != "2" {
				t.Errorf("%s %s: %q tags", method, key, got)
			}
		}
		if got := read(t, h.do("GET", "/b/"+key+"?tagging", nil, nil)); !strings.HasSuffix(got,
			"<Tagging><TagSet><Tag><Key>kind</Key><Value>a b</Value></Tag><Tag><Key>team</Key><Value>billing</Value></Tag></TagSet></Tagging>") {
			t.Errorf("tags of %s: %s", key, got)
		}
	}
	id := expectedUploadID("b", "open", 1)
	for _, path := range []string{"/b?list-type=2", "/b?uploads", "/b/open?uploadId=" + id} {
		if got := read(t, h.do("GET", path, nil, nil)); !strings.Contains(got, "<StorageClass>STANDARD_IA</StorageClass>") || strings.Contains(got, ">STANDARD<") {
			t.Errorf("%s: %s", path, got)
		}
	}
	h.stop()

	objects, err := Objects(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"s3://b/put", "s3://b/many", "s3-upload://b/open/" + id} {
		if got := objects[path].Metadata; !maps.Equal(got, everySettingCompared) {
			t.Errorf("%s compares\n%v\nwant\n%v", path, got, everySettingCompared)
		}
	}
}

func TestCustomerKey(t *testing.T) {
	dir := t.TempDir()
	h := start(t, dir, "b")
	const prefix = "X-Amz-Server-Side-Encryption-Customer-"
	key := strings.Repeat("k", 32)
	sum := md5.Sum([]byte(key))
	sent := map[string]string{prefix + "Algorithm": "AES256", prefix + "Key": b64([]byte(key)), prefix + "Key-Md5": b64(sum[:])}
	resp := h.do("PUT", "/b/k", []byte("x"), sent)
	read(t, resp)
	head := h.do("HEAD", "/b/k", nil, sent)
	for _, r := range []*http.Response{resp, head} {
		if r.StatusCode != 200 || r.Header.Get(prefix+"Algorithm") != "AES256" || r.Header.Get(prefix+"Key-Md5") != b64(sum[:]) ||
			r.Header.Get(prefix+"Key") != "" || r.Header.Get("X-Amz-Server-Side-Encryption") != "" {
			t.Errorf("%d %v", r.StatusCode, r.Header)
		}
	}
	delete(sent, prefix+"Key-Md5")
	wantError(t, h.do("PUT", "/b/k", []byte("x"), sent), 400, "InvalidArgument")
	h.stop()
	index, err := os.ReadFile(filepath.Join(dir, indexName))
	if err != nil || strings.Contains(string(index), b64([]byte(key))) {
		t.Fatalf("the key itself must not be kept: %v %s", err, index)
	}
}

func TestDefaultSettingsAreNoDifference(t *testing.T) {
	dir := t.TempDir()
	h := start(t, dir, "b")
	defaults := map[string]string{
		"X-Amz-Storage-Class": "STANDARD", "X-Amz-Server-Side-Encryption": "AES256", "X-Amz-Object-Lock-Legal-Hold": "OFF",
		"X-Amz-Server-Side-Encryption-Bucket-Key-Enabled": "false", "Content-Encoding": "",
	}
	for key, header := range map[string]map[string]string{"plain": nil, "defaults": defaults} {
		read(t, h.do("PUT", "/b/"+key, []byte("x"), header))
		resp := h.do("HEAD", "/b/"+key, nil, nil)
		if resp.Header.Get("X-Amz-Server-Side-Encryption") != "AES256" || resp.Header.Get("X-Amz-Storage-Class") != "" || resp.Header.Get("X-Amz-Tagging-Count") != "" {
			t.Errorf("%s: %v", key, resp.Header)
		}
	}
	if got := read(t, h.do("GET", "/b/plain?tagging", nil, nil)); !strings.HasSuffix(got, "<Tagging><TagSet></TagSet></Tagging>") {
		t.Errorf("no tags: %s", got)
	}
	wantError(t, h.do("GET", "/b/none?tagging", nil, nil), 404, "NoSuchKey")
	h.stop()
	objects, err := Objects(dir)
	if err != nil {
		t.Fatal(err)
	}
	if a, b := objects["s3://b/plain"], objects["s3://b/defaults"]; !a.Same(b) || len(b.Metadata) != 0 {
		t.Fatalf("defaults compare as a difference: %+v %+v", a, b)
	}
}

func TestStoredContentEncoding(t *testing.T) {
	h := start(t, t.TempDir(), "b")
	for sent, want := range map[string]string{"aws-chunked": "", "gzip,aws-chunked": "gzip", "aws-chunked, gzip": "gzip"} {
		read(t, h.do("PUT", "/b/k", []byte(chunk("hello", true)+chunk("", true)+"\r\n"), map[string]string{
			"Content-Encoding": sent, "X-Amz-Content-Sha256": "STREAMING-AWS4-HMAC-SHA256-PAYLOAD", "X-Amz-Decoded-Content-Length": "5",
		}))
		if resp := h.do("HEAD", "/b/k", nil, nil); resp.Header.Get("Content-Encoding") != want || resp.Header.Get("Content-Length") != "5" {
			t.Errorf("%q: %v", sent, resp.Header)
		}
	}
}

func TestSettingBytesThatAreNotUTF8(t *testing.T) {
	dir := t.TempDir()
	h := start(t, dir, "b")
	sent := map[string]string{
		"e9": "a; filename=\"\xe9.csv\"", "e8": "a; filename=\"\xe8.csv\"",
		"utf8": "a; filename=\"é.csv\"", "text": `a; filename="\xe9.csv"`, "mixed": "é\\\xe9",
	}
	for key, value := range sent {
		if resp := h.do("PUT", "/b/"+key, []byte("x"), map[string]string{"Content-Disposition": value}); resp.StatusCode != 200 {
			t.Fatalf("%s: %d %s", key, resp.StatusCode, read(t, resp))
		}
	}
	h.multipart("/b/many", "x", map[string]string{"Content-Disposition": sent["e9"]})
	sent["many"] = sent["e9"]
	h.stop()
	h = start(t, dir)
	for key, want := range sent {
		for _, method := range []string{"GET", "HEAD"} {
			if got := h.do(method, "/b/"+key, nil, nil).Header.Get("Content-Disposition"); got != want {
				t.Errorf("%s %s after a restart: %q, want %q", method, key, got, want)
			}
		}
	}
	h.stop()
	objects, err := Objects(dir)
	if err != nil {
		t.Fatal(err)
	}
	const raw = "ContentDisposition (not UTF-8)"
	for key, want := range map[string]map[string]string{
		"e9": {raw: `a; filename="\xe9.csv"`}, "e8": {raw: `a; filename="\xe8.csv"`}, "mixed": {raw: `é\\\xe9`},
		"utf8": {"ContentDisposition": sent["utf8"]}, "text": {"ContentDisposition": sent["text"]},
	} {
		if got := objects["s3://b/"+key].Metadata; !maps.Equal(got, want) {
			t.Errorf("%s compares %q, want %q", key, got, want)
		}
	}
	if index, err := os.ReadFile(filepath.Join(dir, indexName)); err != nil || !strings.Contains(string(index), `filename=\"é.csv\"`) {
		t.Errorf("a UTF-8 value is stored as text: %v %s", err, index)
	}
}

func TestResponseOverridesReplaceStoredSettings(t *testing.T) {
	h := start(t, t.TempDir(), "b")
	read(t, h.do("PUT", "/b/k", []byte("x"), map[string]string{"Cache-Control": "private", "Content-Disposition": "attachment"}))
	for _, method := range []string{"GET", "HEAD"} {
		resp := h.do(method, "/b/k?response-content-disposition=inline&response-expires=never", nil, nil)
		read(t, resp)
		if resp.Header.Get("Content-Disposition") != "inline" || resp.Header.Get("Expires") != "never" || resp.Header.Get("Cache-Control") != "private" {
			t.Errorf("%s: %v", method, resp.Header)
		}
	}
	resp := h.do("GET", "/b/missing?response-content-type=text/plain", nil, nil)
	if read(t, resp); resp.StatusCode != 404 || resp.Header.Get("Content-Type") != "application/xml" {
		t.Errorf("overrides are for successful answers: %d %v", resp.StatusCode, resp.Header)
	}
}

func TestRefusedSettings(t *testing.T) {
	h := start(t, t.TempDir(), "b")
	const lock = "X-Amz-Object-Lock-"
	tags := func(n int) string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf("k%d=v", i))
		}
		return strings.Join(out, "&")
	}
	for _, c := range []struct {
		header, value string
		status        int
		code          string
	}{
		{"X-Amz-Storage-Class", "CHEAP", 400, "InvalidStorageClass"},
		{"X-Amz-Storage-Class", "EXPRESS_ONEZONE", 501, "NotImplemented"},
		{"X-Amz-Server-Side-Encryption", "rot13", 400, "InvalidEncryptionAlgorithmError"},
		{"X-Amz-Server-Side-Encryption", "aws:fsx", 501, "NotImplemented"},
		{"X-Amz-Server-Side-Encryption", "aws:backup", 501, "NotImplemented"},
		{"X-Amz-Server-Side-Encryption-Context", "{}", 400, "InvalidArgument"},
		{"X-Amz-Server-Side-Encryption-Bucket-Key-Enabled", "yes", 400, "InvalidArgument"},
		{lock + "Mode", "FOREVER", 400, "InvalidArgument"},
		{lock + "Retain-Until-Date", "tomorrow", 400, "InvalidArgument"},
		{lock + "Legal-Hold", "on", 400, "InvalidArgument"},
		{lock + "Event-Hold-Duration-Days", "0", 400, "InvalidArgument"},
		{"X-Amz-Tagging", "a=1&a=2", 400, "InvalidTag"},
		{"X-Amz-Tagging", "=1", 400, "InvalidTag"},
		{"X-Amz-Tagging", "aws:x=1", 400, "InvalidTag"},
		{"X-Amz-Tagging", tags(11), 400, "InvalidTag"},
		{"X-Amz-Tagging", strings.Repeat("k", 129) + "=v", 400, "InvalidTag"},
		{"X-Amz-Tagging", "k=" + strings.Repeat("v", 257), 400, "InvalidTag"},
		{"X-Amz-Write-Offset-Bytes", "0", 501, "NotImplemented"},
		{"X-Amz-Acl", "private", 501, "NotImplemented"},
		{"X-Amz-Grant-Read", "id=x", 501, "NotImplemented"},
	} {
		header := map[string]string{c.header: c.value}
		wantError(t, h.do("PUT", "/b/k", []byte("x"), header), c.status, c.code)
		wantError(t, h.do("POST", "/b/k?uploads", nil, header), c.status, c.code)
	}
	both := map[string]string{lock + "Event-Hold-Duration-Days": "1", lock + "Event-Hold-Duration-Years": "1"}
	wantError(t, h.do("PUT", "/b/k", []byte("x"), both), 400, "InvalidArgument")
	for _, header := range []string{"If-Match", "If-None-Match", "X-Amz-Checksum-Xxhash64", "X-Amz-Checksum-Xxhash3", "X-Amz-Checksum-Xxhash128"} {
		wantError(t, h.do("PUT", "/b/k", []byte("x"), map[string]string{header: "*"}), 501, "NotImplemented")
	}
	wantError(t, h.do("POST", "/b/k?uploads", nil, map[string]string{"X-Amz-Checksum-Algorithm": "XXHASH3"}), 501, "NotImplemented")
	wantError(t, h.do("GET", "/b/k", nil, nil), 404, "NoSuchKey")
	if resp := h.do("PUT", "/b/k", []byte("x"), map[string]string{"X-Amz-Tagging": tags(10), "X-Amz-Meta-Xxhash": "own"}); resp.StatusCode != 200 {
		t.Errorf("ten tags: %d %s", resp.StatusCode, read(t, resp))
	}
}

func TestArchivedObjects(t *testing.T) {
	h := start(t, t.TempDir(), "b")
	for class, archived := range map[string]bool{"GLACIER": true, "DEEP_ARCHIVE": true, "GLACIER_IR": false} {
		read(t, h.do("PUT", "/b/k", []byte("x"), map[string]string{"X-Amz-Storage-Class": class}))
		if resp := h.do("HEAD", "/b/k", nil, nil); resp.StatusCode != 200 || resp.Header.Get("X-Amz-Storage-Class") != class {
			t.Errorf("%s: %d %v", class, resp.StatusCode, resp.Header)
		}
		resp := h.do("GET", "/b/k", nil, nil)
		if archived {
			wantError(t, resp, 403, "InvalidObjectState")
		} else if read(t, resp) != "x" {
			t.Errorf("%s: %d", class, resp.StatusCode)
		}
	}
}

func TestNewerChecksums(t *testing.T) {
	h := start(t, t.TempDir(), "b")
	sha, md := sha512.Sum512([]byte("x")), md5.Sum([]byte("x"))
	for alg, sum := range map[string]string{"Sha512": b64(sha[:]), "Md5": b64(md[:])} {
		header := "X-Amz-Checksum-" + alg
		resp := h.do("PUT", "/b/k", []byte("x"), map[string]string{header: sum})
		if read(t, resp); resp.StatusCode != 200 || resp.Header.Get(header) != sum {
			t.Errorf("%s: %d %v", alg, resp.StatusCode, resp.Header)
		}
		wantError(t, h.do("PUT", "/b/k", []byte("y"), map[string]string{header: sum}), 400, "BadDigest")
		if resp := h.do("HEAD", "/b/k", nil, map[string]string{"X-Amz-Checksum-Mode": "ENABLED"}); resp.Header.Get(header) != sum {
			t.Errorf("%s: %v", alg, resp.Header)
		}
		h.multipart("/b/many", "x", map[string]string{"X-Amz-Checksum-Algorithm": strings.ToUpper(alg)})
		if resp := h.do("HEAD", "/b/many", nil, map[string]string{"X-Amz-Checksum-Mode": "ENABLED"}); !strings.HasSuffix(resp.Header.Get(header), "-1") {
			t.Errorf("%s multipart: %v", alg, resp.Header)
		}
	}
}

func TestStoreWithoutSettings(t *testing.T) {
	dir := t.TempDir()
	h := start(t, dir, "b")
	read(t, h.do("PUT", "/b/k", []byte("x"), map[string]string{"X-Amz-Meta-Who": "me"}))
	read(t, h.do("POST", "/b/open?uploads", nil, nil))
	h.stop()
	index, err := os.ReadFile(filepath.Join(dir, indexName))
	if err != nil || strings.Contains(string(index), "settings") {
		t.Fatalf("%v %s", err, index)
	}
	before, err := Objects(dir)
	if err != nil {
		t.Fatal(err)
	}
	h = start(t, dir)
	resp := h.do("GET", "/b/k", nil, nil)
	if read(t, resp) != "x" || resp.Header.Get("X-Amz-Meta-Who") != "me" || resp.Header.Get("Cache-Control") != "" {
		t.Errorf("%d %v", resp.StatusCode, resp.Header)
	}
	h.stop()
	after, err := Objects(dir)
	if err != nil || len(before) != 2 || len(after) != 2 {
		t.Fatalf("%v %v %v", err, before, after)
	}
	for path, f := range before {
		if !f.Same(after[path]) {
			t.Errorf("%s changed: %+v %+v", path, f, after[path])
		}
	}
}
