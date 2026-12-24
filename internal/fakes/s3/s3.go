package s3

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"hash/crc64"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/awsauth"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/ownfile"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const BodyLimit = 64 << 20

const (
	indexName   = "index.json"
	blobsDir    = "blobs"
	service     = "s3"
	defaultType = "binary/octet-stream"
)

type Object struct {
	Size         int64             `json:"size"`
	SHA256       string            `json:"sha256"`
	MD5          string            `json:"md5"`
	ETag         string            `json:"etag,omitempty"`
	Text         bool              `json:"text,omitempty"`
	ContentType  string            `json:"content_type"`
	Metadata     map[string]string `json:"metadata,omitempty"`
	Settings     headerValues      `json:"settings,omitempty"`
	Checksum     *Checksum         `json:"checksum,omitempty"`
	ChecksumType string            `json:"checksum_type,omitempty"`
}

type uploadPart struct {
	PartNumber   int       `json:"part_number"`
	Size         int64     `json:"size"`
	SHA256       string    `json:"sha256"`
	MD5          string    `json:"md5"`
	Text         bool      `json:"text,omitempty"`
	LastModified string    `json:"last_modified,omitempty"`
	Checksum     *Checksum `json:"checksum,omitempty"`
}

type multipartUpload struct {
	UploadID          string              `json:"upload_id"`
	Bucket            string              `json:"bucket"`
	Key               string              `json:"key"`
	ContentType       string              `json:"content_type"`
	Metadata          map[string]string   `json:"metadata,omitempty"`
	Settings          headerValues        `json:"settings,omitempty"`
	ChecksumAlgorithm string              `json:"checksum_algorithm,omitempty"`
	ChecksumType      string              `json:"checksum_type,omitempty"`
	Initiated         string              `json:"initiated"`
	Parts             map[int]*uploadPart `json:"parts,omitempty"`
}

type Checksum struct {
	Algorithm string `json:"algorithm"`
	Value     string `json:"value"`
}

type bucket struct {
	Objects map[string]*Object `json:"objects"`
}

type index struct {
	Buckets    map[string]*bucket          `json:"buckets"`
	KeyUploads map[string]int              `json:"key_uploads,omitempty"`
	Uploads    map[string]*multipartUpload `json:"uploads,omitempty"`
}

type Fake struct {
	mu    sync.Mutex
	dir   string
	data  index
	clock func() time.Time
	rec   *record.Recorder
	act   *record.Activity
}

func New(dir string, buckets []string, clock func() time.Time, rec *record.Recorder, act *record.Activity) (*Fake, error) {
	data, err := load(dir)
	if err != nil {
		return nil, err
	}
	for _, name := range buckets {
		if data.Buckets[name] == nil {
			data.Buckets[name] = &bucket{Objects: map[string]*Object{}}
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, blobsDir), 0o755); err != nil {
		return nil, err
	}
	return &Fake{dir: dir, data: data, clock: func() time.Time { return clock().UTC() }, rec: rec, act: act}, nil
}

func load(dir string) (index, error) {
	data := index{Buckets: map[string]*bucket{}, KeyUploads: map[string]int{}, Uploads: map[string]*multipartUpload{}}
	b, err := os.ReadFile(filepath.Join(dir, indexName))
	if errors.Is(err, os.ErrNotExist) {
		return data, nil
	}
	if err != nil {
		return data, err
	}
	if err := json.Unmarshal(b, &data); err != nil {
		return data, fmt.Errorf("s3 fake state: %w", err)
	}
	if data.Buckets == nil {
		data.Buckets = map[string]*bucket{}
	}
	for _, bk := range data.Buckets {
		if bk.Objects == nil {
			bk.Objects = map[string]*Object{}
		}
	}
	if data.KeyUploads == nil {
		data.KeyUploads = map[string]int{}
	}
	if data.Uploads == nil {
		data.Uploads = map[string]*multipartUpload{}
	}
	for _, u := range data.Uploads {
		if u.Parts == nil {
			u.Parts = map[int]*uploadPart{}
		}
	}
	return data, nil
}

func (f *Fake) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, err := json.MarshalIndent(f.data, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(f.dir, indexName), append(b, '\n'), 0o644); err != nil {
		return err
	}
	used := map[string]bool{}
	for _, bk := range f.data.Buckets {
		for _, o := range bk.Objects {
			used[o.SHA256] = true
		}
	}
	for _, u := range f.data.Uploads {
		for _, p := range u.Parts {
			used[p.SHA256] = true
		}
	}
	entries, err := os.ReadDir(filepath.Join(f.dir, blobsDir))
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if !used[e.Name()] && fake.OwnBlob(e.Name()) {
			errs = append(errs, os.Remove(filepath.Join(f.dir, blobsDir, e.Name())))
		}
	}
	return errors.Join(errs...)
}

func Objects(dir string) (map[string]files.File, error) {
	data, err := load(dir)
	if err != nil {
		return nil, err
	}
	out := map[string]files.File{}
	for name, bk := range data.Buckets {
		for key, o := range bk.Objects {
			out["s3://"+name+"/"+key] = files.File{
				Size:        o.Size,
				SHA256:      o.SHA256,
				Text:        o.Text,
				Blob:        filepath.Join(dir, blobsDir, o.SHA256),
				ContentType: o.ContentType,
				ETag:        o.ETag,
				Checksum:    formatObjectChecksum(o.Checksum, o.ChecksumType),
				Metadata:    comparedMetadata(o.Metadata, o.Settings),
			}
		}
	}
	emptySum := sha256.Sum256(nil)
	emptyHex := hex.EncodeToString(emptySum[:])
	for _, u := range data.Uploads {
		prefix := "s3-upload://" + u.Bucket + "/" + u.Key + "/" + u.UploadID
		out[prefix] = files.File{
			Size:        0,
			SHA256:      emptyHex,
			ContentType: u.ContentType,
			Checksum:    formatUploadChecksum(u.ChecksumAlgorithm, u.ChecksumType),
			Metadata:    comparedMetadata(u.Metadata, u.Settings),
		}
		for _, p := range u.Parts {
			out[fmt.Sprintf("%s/part-%05d", prefix, p.PartNumber)] = files.File{
				Size:     p.Size,
				SHA256:   p.SHA256,
				Text:     p.Text,
				Blob:     filepath.Join(dir, blobsDir, p.SHA256),
				Checksum: formatObjectChecksum(p.Checksum, ""),
			}
		}
	}
	return out, nil
}

func formatObjectChecksum(c *Checksum, chkType string) string {
	if c == nil && chkType == "" {
		return ""
	}
	if c == nil {
		return chkType
	}
	if chkType != "" {
		return c.Algorithm + "/" + chkType + ":" + c.Value
	}
	return c.Algorithm + ":" + c.Value
}

func formatUploadChecksum(alg, chkType string) string {
	if alg == "" {
		return chkType
	}
	if chkType != "" {
		return alg + "/" + chkType
	}
	return alg
}

type apiError struct {
	status  int
	code    string
	message string
	bucket  string
	key     string
}

func (e *apiError) Error() string { return e.code + ": " + e.message }

func failure(status int, code, message string) *apiError {
	return &apiError{status: status, code: code, message: message}
}

func notImplemented(what string) *apiError {
	return failure(501, "NotImplemented", "doppel's fake S3 does not implement "+what+".")
}

func noSuchBucket(name string) *apiError {
	return &apiError{status: 404, code: "NoSuchBucket", message: "The specified bucket does not exist", bucket: name}
}

func noSuchKey() *apiError {
	return failure(404, "NoSuchKey", "The specified key does not exist.")
}

func noSuchUpload() *apiError {
	return failure(404, "NoSuchUpload", "The specified upload does not exist. The upload ID may be invalid, or the upload may have been aborted or completed.")
}

type response struct {
	status int
	header http.Header
	body   []byte
	record any
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.act.Begin()
	defer f.act.End()
	origHost := fake.RequestHost(r)
	origPath := r.URL.EscapedPath()
	location := fake.RequestScheme(r) + "://" + origHost + origPath
	pathStyle(r)
	query := r.URL.Query()
	call := record.Call{Service: service, Kind: record.Request, Method: r.Method, Path: r.URL.Path}
	if q := recordedQuery(query); len(q) > 0 {
		call.Query = record.Form(q)
	}
	if !awsauth.Signed(r, query) {
		e := failure(403, "AccessDenied", "Access Denied")
		call.Status = e.status
		call.Response = map[string]any{"code": e.code, "message": e.message}
		f.write(w, r, f.errorResponse(e, r))
		f.rec.AddStray(call)
		return
	}
	resp, request := f.handle(r, query, location)
	call.Status = resp.status
	call.Request = request
	call.Response = resp.record
	if call.Response == nil {
		call.Response = map[string]any{}
	}
	f.write(w, r, resp)
	f.rec.Add(call)
}

func pathStyle(r *http.Request) {
	labels := strings.Split(fake.RequestHost(r), ".")
	n := len(labels)
	if (n != 4 && n != 5) || labels[1] != "s3" || labels[n-2] != "amazonaws" || labels[n-1] != "com" || !ValidBucket(labels[0]) {
		return
	}
	prefix := "/" + labels[0]
	if r.URL.Path == "/" {
		r.URL.Path = prefix
	} else {
		r.URL.Path = prefix + r.URL.Path
	}
	if r.URL.RawPath != "" {
		r.URL.RawPath = prefix + r.URL.RawPath
	}
}

func recordedQuery(q url.Values) url.Values {
	out := url.Values{}
	for k, v := range q {
		if k == "x-id" || strings.HasPrefix(strings.ToLower(k), "x-amz-") {
			continue
		}
		out[k] = v
	}
	return out
}

func (f *Fake) write(w http.ResponseWriter, r *http.Request, resp response) {
	h := w.Header()
	for k, v := range resp.header {
		h[k] = v
	}
	h.Set("Date", f.clock().Format(http.TimeFormat))
	h.Set("Server", "AmazonS3")
	h.Set("X-Amz-Request-Id", "DOPPEL0000000000")
	h.Set("X-Amz-Id-2", "doppel")
	h.Set("Doppel-Service", "fake s3")
	if r.Method == http.MethodHead {
		w.WriteHeader(resp.status)
		return
	}
	if h.Get("Content-Length") == "" && len(resp.body) > 0 {
		h.Set("Content-Length", strconv.Itoa(len(resp.body)))
	}
	w.WriteHeader(resp.status)
	w.Write(resp.body)
}

func (f *Fake) errorResponse(e *apiError, r *http.Request) response {
	body := struct {
		XMLName    xml.Name `xml:"Error"`
		Code       string
		Message    string
		BucketName string `xml:",omitempty"`
		Key        string `xml:",omitempty"`
		RequestId  string
		HostId     string
	}{Code: e.code, Message: e.message, BucketName: e.bucket, Key: e.key, RequestId: "DOPPEL0000000000", HostId: "doppel"}
	resp := response{status: e.status, header: http.Header{"Content-Type": {"application/xml"}}, record: map[string]any{"code": e.code, "message": e.message}}
	if r.Method != http.MethodHead {
		resp.body = xmlBody(body)
	}
	return resp
}

func xmlBody(v any) []byte {
	b, _ := xml.Marshal(v)
	return append([]byte(xml.Header), b...)
}

func ok(v any) response {
	b, _ := json.Marshal(v)
	var rec any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	dec.Decode(&rec)
	return response{status: 200, header: http.Header{"Content-Type": {"application/xml"}}, body: xmlBody(v), record: rec}
}

func (f *Fake) handle(r *http.Request, query url.Values, location string) (response, any) {
	name, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	var request any
	resp, err := func() (response, *apiError) {
		switch {
		case name == "":
			if r.Method != http.MethodGet {
				return response{}, notImplemented(r.Method + " /")
			}
			if err := allow(query, "prefix", "bucket-region"); err != nil {
				return response{}, err
			}
			return f.listBuckets(query.Get("prefix")), nil
		case key == "":
			return f.bucketCall(r, name, query)
		}
		if len(key) > 1024 {
			return response{}, failure(400, "KeyTooLongError", "Your key is too long")
		}
		if r.Header.Get("X-Amz-Copy-Source") != "" {
			if r.Method == http.MethodPut && (query.Has("uploadId") || query.Has("partNumber")) {
				return response{}, notImplemented("UploadPartCopy")
			}
			return response{}, notImplemented("CopyObject")
		}
		for _, h := range []string{"Range", "If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since"} {
			if r.Header.Get(h) != "" {
				return response{}, notImplemented("the " + h + " header")
			}
		}
		if err := noACL(r); err != nil {
			return response{}, err
		}
		switch r.Method {
		case http.MethodPost:
			if query.Has("uploads") {
				if err := allow(query, "uploads"); err != nil {
					return response{}, err
				}
				return f.createMultipartUpload(r, name, key, &request)
			}
			if query.Has("uploadId") {
				if err := allow(query, "uploadId"); err != nil {
					return response{}, err
				}
				return f.completeMultipartUpload(r, name, key, query.Get("uploadId"), location, &request)
			}
			return response{}, notImplemented("POST on an object")
		case http.MethodPut:
			if query.Has("uploadId") || query.Has("partNumber") {
				if err := allow(query, "partNumber", "uploadId"); err != nil {
					return response{}, err
				}
				p, stored, err := f.uploadPart(r, name, key, query)
				if p != nil {
					request = map[string]any{"part_number": p.PartNumber, "size": p.Size, "sha256": p.SHA256}
				}
				if err != nil {
					return response{}, err
				}
				h := http.Header{"Etag": {`"` + p.MD5 + `"`}}
				if p.Checksum != nil {
					h.Set("X-Amz-Checksum-"+p.Checksum.Algorithm, p.Checksum.Value)
				}
				returnSettings(h, stored, onPart)
				return response{status: 200, header: h, record: map[string]any{"etag": `"` + p.MD5 + `"`}}, nil
			}
			if err := allow(query); err != nil {
				return response{}, err
			}
			o, err := f.putObject(r, name, key)
			if o != nil {
				request = objectRecord(o)
			}
			if err != nil {
				return response{}, err
			}
			h := http.Header{"Etag": {etag(o)}}
			if o.Checksum != nil {
				h.Set("X-Amz-Checksum-"+o.Checksum.Algorithm, o.Checksum.Value)
				h.Set("X-Amz-Checksum-Type", checksumType(o))
			}
			returnSettings(h, o.Settings, onUpload)
			return response{status: 200, header: h, record: map[string]any{"etag": etag(o)}}, nil
		case http.MethodGet:
			if query.Has("uploadId") {
				if err := allow(query, "uploadId", "max-parts", "part-number-marker", "encoding-type"); err != nil {
					return response{}, err
				}
				return f.listParts(name, key, query)
			}
			if query.Has("tagging") {
				if err := allow(query, "tagging"); err != nil {
					return response{}, err
				}
				return f.getObjectTagging(name, key)
			}
			if err := allow(query, "response-content-type", "response-content-language", "response-expires", "response-cache-control", "response-content-disposition", "response-content-encoding"); err != nil {
				return response{}, err
			}
			return f.getObject(r, name, key, query)
		case http.MethodHead:
			if err := allow(query, "response-content-type", "response-content-language", "response-expires", "response-cache-control", "response-content-disposition", "response-content-encoding"); err != nil {
				return response{}, err
			}
			return f.getObject(r, name, key, query)
		case http.MethodDelete:
			if query.Has("uploadId") {
				if err := allow(query, "uploadId"); err != nil {
					return response{}, err
				}
				return f.abortMultipartUpload(name, key, query.Get("uploadId"))
			}
			if err := allow(query); err != nil {
				return response{}, err
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			bk := f.data.Buckets[name]
			if bk == nil {
				return response{}, noSuchBucket(name)
			}
			delete(bk.Objects, key)
			return response{status: 204}, nil
		}
		return response{}, notImplemented(r.Method + " on an object")
	}()
	if err != nil {
		if err.code == "NoSuchKey" {
			err.key = key
		}
		return f.errorResponse(err, r), request
	}
	return resp, request
}

func allow(query url.Values, names ...string) *apiError {
	for k := range recordedQuery(query) {
		found := false
		for _, n := range names {
			found = found || n == k
		}
		if !found {
			return notImplemented("the " + k + " parameter")
		}
	}
	return nil
}

func etag(o *Object) string {
	if o.ETag != "" {
		return `"` + o.ETag + `"`
	}
	return `"` + o.MD5 + `"`
}

func checksumType(o *Object) string {
	if o.ChecksumType != "" {
		return o.ChecksumType
	}
	return "FULL_OBJECT"
}

func objectRecord(o *Object) map[string]any {
	m := map[string]any{"size": o.Size, "sha256": o.SHA256, "content_type": o.ContentType}
	if len(o.Metadata) > 0 {
		m["metadata"] = o.Metadata
	}
	return m
}

func noACL(r *http.Request) *apiError {
	for k := range r.Header {
		if k = strings.ToLower(k); k == "x-amz-acl" || strings.HasPrefix(k, "x-amz-grant-") {
			return notImplemented("access control lists (the " + k + " header)")
		}
	}
	return nil
}

func (f *Fake) bucketCall(r *http.Request, name string, query url.Values) (response, *apiError) {
	if err := noACL(r); err != nil {
		return response{}, err
	}
	switch r.Method {
	case http.MethodGet:
		if query.Has("uploads") {
			if err := allow(query, "uploads", "prefix", "delimiter", "max-uploads", "key-marker", "upload-id-marker", "encoding-type"); err != nil {
				return response{}, err
			}
			return f.listMultipartUploads(name, query)
		}
		if query.Get("list-type") != "2" {
			return response{}, notImplemented("this bucket request (only ListObjectsV2, list-type=2)")
		}
		if err := allow(query, "list-type", "prefix", "delimiter", "max-keys", "continuation-token", "start-after", "encoding-type", "fetch-owner"); err != nil {
			return response{}, err
		}
		return f.listObjects(name, query)
	case http.MethodHead:
		if err := allow(query); err != nil {
			return response{}, err
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.data.Buckets[name] == nil {
			return response{}, noSuchBucket(name)
		}
		return response{status: 200, header: http.Header{"X-Amz-Bucket-Region": {"us-east-1"}}}, nil
	case http.MethodPut:
		if err := allow(query); err != nil {
			return response{}, err
		}
		if !ValidBucket(name) {
			return response{}, &apiError{status: 400, code: "InvalidBucketName", message: "The specified bucket is not valid.", bucket: name}
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.data.Buckets[name] != nil {
			return response{}, &apiError{status: 409, code: "BucketAlreadyOwnedByYou", message: "Your previous request to create the named bucket succeeded and you already own it.", bucket: name}
		}
		f.data.Buckets[name] = &bucket{Objects: map[string]*Object{}}
		return response{status: 200, header: http.Header{"Location": {"/" + name}}}, nil
	case http.MethodDelete:
		if err := allow(query); err != nil {
			return response{}, err
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		bk := f.data.Buckets[name]
		if bk == nil {
			return response{}, noSuchBucket(name)
		}
		if len(bk.Objects) > 0 || f.hasActiveUploadsLocked(name) {
			return response{}, &apiError{status: 409, code: "BucketNotEmpty", message: "The bucket you tried to delete is not empty", bucket: name}
		}
		delete(f.data.Buckets, name)
		return response{status: 204}, nil
	}
	return response{}, notImplemented(r.Method + " on a bucket")
}

type owner struct {
	ID          string
	DisplayName string
}

var theOwner = owner{ID: "doppel", DisplayName: "doppel"}

func (f *Fake) listBuckets(prefix string) response {
	type entry struct {
		Name         string
		CreationDate string
		BucketRegion string
	}
	out := struct {
		XMLName xml.Name `xml:"ListAllMyBucketsResult" json:"-"`
		Owner   owner
		Buckets []entry `xml:"Buckets>Bucket"`
		Prefix  string  `xml:",omitempty" json:",omitempty"`
	}{Owner: theOwner, Buckets: []entry{}, Prefix: prefix}
	f.mu.Lock()
	names := make([]string, 0, len(f.data.Buckets))
	for name := range f.data.Buckets {
		if strings.HasPrefix(name, prefix) {
			names = append(names, name)
		}
	}
	f.mu.Unlock()
	sort.Strings(names)
	for _, name := range names {
		out.Buckets = append(out.Buckets, entry{Name: name, CreationDate: f.timestamp(), BucketRegion: "us-east-1"})
	}
	return ok(out)
}

func (f *Fake) timestamp() string { return f.clock().Format("2006-01-02T15:04:05.000Z") }

func (f *Fake) listObjects(name string, q url.Values) (response, *apiError) {
	maxKeys := 1000
	if v := q.Get("max-keys"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return response{}, failure(400, "InvalidArgument", "Provided max-keys not an integer or within integer range")
		}
		maxKeys = min(n, 1000)
	}
	encoding := q.Get("encoding-type")
	if encoding != "" && encoding != "url" {
		return response{}, failure(400, "InvalidArgument", "Invalid Encoding Method specified in Request")
	}
	prefix, delimiter, startAfter := q.Get("prefix"), q.Get("delimiter"), q.Get("start-after")
	var after string
	isPrefix := false
	if token := q.Get("continuation-token"); token != "" {
		b, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil || len(b) == 0 || (b[0] != 'k' && b[0] != 'p') {
			return response{}, failure(400, "InvalidArgument", "The continuation token provided is incorrect")
		}
		after, isPrefix = string(b[1:]), b[0] == 'p'
	}
	f.mu.Lock()
	bk := f.data.Buckets[name]
	if bk == nil {
		f.mu.Unlock()
		return response{}, noSuchBucket(name)
	}
	keys := make([]string, 0, len(bk.Objects))
	objects := map[string]Object{}
	for k, o := range bk.Objects {
		keys = append(keys, k)
		objects[k] = *o
	}
	f.mu.Unlock()
	sort.Strings(keys)

	type content struct {
		Key               string
		LastModified      string
		ETag              string
		ChecksumAlgorithm string `xml:",omitempty" json:",omitempty"`
		ChecksumType      string `xml:",omitempty" json:",omitempty"`
		Size              int64
		StorageClass      string
		Owner             *owner `xml:",omitempty" json:",omitempty"`
	}
	type common struct{ Prefix string }
	enc := func(s string) string {
		if encoding == "url" {
			return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
		}
		return s
	}
	out := struct {
		XMLName               xml.Name `xml:"ListBucketResult" json:"-"`
		Name                  string
		Prefix                string
		Delimiter             string `xml:",omitempty" json:",omitempty"`
		MaxKeys               int
		EncodingType          string `xml:",omitempty" json:",omitempty"`
		KeyCount              int
		IsTruncated           bool
		ContinuationToken     string    `xml:",omitempty" json:",omitempty"`
		NextContinuationToken string    `xml:",omitempty" json:",omitempty"`
		StartAfter            string    `xml:",omitempty" json:",omitempty"`
		Contents              []content `json:",omitempty"`
		CommonPrefixes        []common  `json:",omitempty"`
	}{Name: name, Prefix: enc(prefix), Delimiter: enc(delimiter), MaxKeys: maxKeys, EncodingType: encoding, ContinuationToken: q.Get("continuation-token"), StartAfter: enc(startAfter)}
	last, lastIsPrefix := "", false
	for _, k := range keys {
		if !strings.HasPrefix(k, prefix) || (startAfter != "" && k <= startAfter) {
			continue
		}
		if after != "" && (k <= after || (isPrefix && strings.HasPrefix(k, after))) {
			continue
		}
		item, cp := k, false
		if delimiter != "" {
			if i := strings.Index(k[len(prefix):], delimiter); i >= 0 {
				item, cp = k[:len(prefix)+i+len(delimiter)], true
			}
		}
		if cp && item == last {
			continue
		}
		if out.KeyCount == maxKeys {
			out.IsTruncated = true
			break
		}
		last, lastIsPrefix = item, cp
		out.KeyCount++
		if cp {
			out.CommonPrefixes = append(out.CommonPrefixes, common{enc(item)})
			continue
		}
		o := objects[k]
		c := content{Key: enc(k), LastModified: f.timestamp(), ETag: etag(&o), Size: o.Size, StorageClass: classOf(o.Settings)}
		if o.Checksum != nil {
			c.ChecksumAlgorithm, c.ChecksumType = o.Checksum.Algorithm, checksumType(&o)
		}
		if q.Get("fetch-owner") == "true" {
			c.Owner = &theOwner
		}
		out.Contents = append(out.Contents, c)
	}
	if out.IsTruncated {
		kind := "k"
		if lastIsPrefix {
			kind = "p"
		}
		out.NextContinuationToken = base64.RawURLEncoding.EncodeToString([]byte(kind + last))
	}
	return ok(out), nil
}

func (f *Fake) getObject(r *http.Request, name, key string, q url.Values) (response, *apiError) {
	f.mu.Lock()
	bk := f.data.Buckets[name]
	var o Object
	found := false
	if bk != nil {
		if p := bk.Objects[key]; p != nil {
			o, found = *p, true
		}
	}
	f.mu.Unlock()
	if bk == nil {
		return response{}, noSuchBucket(name)
	}
	if !found {
		return response{}, noSuchKey()
	}
	if class := classOf(o.Settings); r.Method == http.MethodGet && (class == "GLACIER" || class == "DEEP_ARCHIVE") {
		return response{}, failure(403, "InvalidObjectState", "The operation is not valid for the object's storage class")
	}
	h := http.Header{
		"Content-Type":   {o.ContentType},
		"Content-Length": {strconv.FormatInt(o.Size, 10)},
		"Etag":           {etag(&o)},
		"Last-Modified":  {f.clock().Format(http.TimeFormat)},
		"Accept-Ranges":  {"bytes"},
	}
	for k, v := range o.Metadata {
		h["X-Amz-Meta-"+k] = []string{v}
	}
	returnSettings(h, o.Settings, onRead)
	if o.Checksum != nil && strings.EqualFold(r.Header.Get("X-Amz-Checksum-Mode"), "ENABLED") {
		h.Set("X-Amz-Checksum-"+o.Checksum.Algorithm, o.Checksum.Value)
		h.Set("X-Amz-Checksum-Type", checksumType(&o))
	}
	for param, header := range map[string]string{
		"response-content-type": "Content-Type", "response-content-language": "Content-Language", "response-expires": "Expires",
		"response-cache-control": "Cache-Control", "response-content-disposition": "Content-Disposition", "response-content-encoding": "Content-Encoding",
	} {
		if v := q.Get(param); v != "" {
			h.Set(header, v)
		}
	}
	resp := response{status: 200, header: h, record: objectRecord(&o)}
	if r.Method == http.MethodGet {
		body, err := os.ReadFile(filepath.Join(f.dir, blobsDir, o.SHA256))
		if err != nil {
			return response{}, failure(500, "InternalError", "doppel: read object: "+err.Error())
		}
		resp.body = body
	}
	return resp, nil
}

var checksums = []struct {
	name string
	new  func() hash.Hash
}{
	{"CRC32", func() hash.Hash { return crc32.NewIEEE() }},
	{"CRC32C", func() hash.Hash { return crc32.New(crc32.MakeTable(crc32.Castagnoli)) }},
	{"CRC64NVME", func() hash.Hash { return crc64.New(crc64NVME) }},
	{"SHA1", sha1.New},
	{"SHA256", sha256.New},
	{"SHA512", sha512.New},
	{"MD5", md5.New},
}

var unsupportedChecksums = []string{"XXHASH64", "XXHASH3", "XXHASH128"}

var crc64NVME = crc64.MakeTable(0x9a6c9329ac4bc9b5)

func extractMetadata(h http.Header) map[string]string {
	var meta map[string]string
	for k, v := range h {
		if m, ok := strings.CutPrefix(strings.ToLower(k), "x-amz-meta-"); ok && len(v) > 0 {
			if meta == nil {
				meta = map[string]string{}
			}
			meta[m] = strings.Join(v, ",")
		}
	}
	return meta
}

func (f *Fake) putObject(r *http.Request, name, key string) (*Object, *apiError) {
	body, trailer, err := readBody(r)
	if err != nil {
		return nil, err
	}
	stored, err := readSettings(r.Header)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body)
	md := md5.Sum(body)
	o := &Object{
		Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:]), MD5: hex.EncodeToString(md[:]),
		Text: len(body) <= files.NoiseLimit && files.IsText(body), ContentType: r.Header.Get("Content-Type"),
		Metadata: extractMetadata(r.Header), Settings: stored,
	}
	if o.ContentType == "" {
		o.ContentType = defaultType
	}
	f.mu.Lock()
	exists := f.data.Buckets[name] != nil
	f.mu.Unlock()
	if !exists {
		return o, noSuchBucket(name)
	}
	chk, err := verifyDigests(r, body, trailer, md, sum)
	if err != nil {
		return o, err
	}
	o.Checksum = chk
	if err := f.writeBlob(o.SHA256, body); err != nil {
		return o, failure(500, "InternalError", "doppel: store object: "+err.Error())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	bk := f.data.Buckets[name]
	if bk == nil {
		return o, noSuchBucket(name)
	}
	bk.Objects[key] = o
	return o, nil
}

func verifyDigests(r *http.Request, body []byte, trailer map[string]string, md [16]byte, sum [32]byte) (*Checksum, *apiError) {
	if v := r.Header.Get("Content-Md5"); v != "" {
		want, err := base64.StdEncoding.DecodeString(v)
		if err != nil || len(want) != md5.Size {
			return nil, failure(400, "InvalidDigest", "The Content-MD5 you specified was invalid.")
		}
		if !bytes.Equal(want, md[:]) {
			return nil, failure(400, "BadDigest", "The Content-MD5 you specified did not match what we received.")
		}
	}
	if v := r.Header.Get("X-Amz-Content-Sha256"); len(v) == 64 {
		if want, err := hex.DecodeString(v); err == nil && !bytes.Equal(want, sum[:]) {
			return nil, failure(400, "XAmzContentSHA256Mismatch", "The provided 'x-amz-content-sha256' header does not match what was computed.")
		}
	}
	for _, alg := range unsupportedChecksums {
		if header := "x-amz-checksum-" + strings.ToLower(alg); r.Header.Get(header) != "" || trailer[header] != "" {
			return nil, notImplemented("the " + header + " header")
		}
	}
	var chk *Checksum
	for _, c := range checksums {
		alg := c.name
		header := "x-amz-checksum-" + strings.ToLower(alg)
		v := r.Header.Get(header)
		if v == "" {
			v = trailer[header]
		}
		if v == "" {
			continue
		}
		h := c.new()
		h.Write(body)
		want, err := base64.StdEncoding.DecodeString(v)
		if err != nil || len(want) != h.Size() {
			return nil, failure(400, "InvalidRequest", "Value for "+header+" header is invalid.")
		}
		if !bytes.Equal(want, h.Sum(nil)) {
			return nil, failure(400, "BadDigest", "The "+alg+" you specified did not match the calculated checksum.")
		}
		if chk != nil {
			return nil, failure(400, "InvalidRequest", "Expecting a single x-amz-checksum- header. Multiple checksum Types are not allowed.")
		}
		chk = &Checksum{Algorithm: alg, Value: v}
	}
	return chk, nil
}

func (f *Fake) writeBlob(sum string, body []byte) error {
	path := filepath.Join(f.dir, blobsDir, sum)
	if err := errors.Join(ownfile.Check(f.dir), ownfile.Check(path)); err != nil {
		return err
	}
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Join(f.dir, blobsDir), ".upload-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(body)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

func readBody(r *http.Request) ([]byte, map[string]string, *apiError) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, BodyLimit+1<<20))
	if err != nil {
		return nil, nil, failure(400, "IncompleteBody", "You did not provide the number of bytes specified by the Content-Length HTTP header.")
	}
	sha := r.Header.Get("X-Amz-Content-Sha256")
	chunked := strings.HasPrefix(sha, "STREAMING-")
	for _, enc := range strings.Split(r.Header.Get("Content-Encoding"), ",") {
		chunked = chunked || strings.TrimSpace(enc) == "aws-chunked"
	}
	if !chunked {
		if len(raw) > BodyLimit {
			return nil, nil, tooLarge()
		}
		return raw, nil, nil
	}
	body, trailer, err := decodeChunked(raw)
	if err != nil {
		return nil, nil, failure(400, "IncompleteBody", "doppel: bad aws-chunked body: "+err.Error())
	}
	if len(body) > BodyLimit {
		return nil, nil, tooLarge()
	}
	if v := r.Header.Get("X-Amz-Decoded-Content-Length"); v != "" && v != strconv.Itoa(len(body)) {
		return nil, nil, failure(400, "IncompleteBody", "You did not provide the number of bytes specified by the x-amz-decoded-content-length header.")
	}
	for _, name := range strings.Split(r.Header.Get("X-Amz-Trailer"), ",") {
		if name = strings.ToLower(strings.TrimSpace(name)); name != "" && trailer[name] == "" {
			return nil, nil, failure(400, "InvalidRequest", "The trailer "+name+" was declared but not sent.")
		}
	}
	return body, trailer, nil
}

func tooLarge() *apiError {
	return failure(400, "EntityTooLarge", fmt.Sprintf("Your proposed upload exceeds the maximum allowed size of doppel's fake S3 (%d bytes).", BodyLimit))
}

func decodeChunked(raw []byte) ([]byte, map[string]string, error) {
	br := bufio.NewReader(bytes.NewReader(raw))
	var body []byte
	line := func() (string, error) {
		s, err := br.ReadString('\n')
		if err != nil && !(errors.Is(err, io.EOF) && s != "") {
			return "", err
		}
		return strings.TrimRight(s, "\r\n"), nil
	}
	for {
		header, err := line()
		if err != nil {
			return nil, nil, fmt.Errorf("chunk header: %w", err)
		}
		sizeText, _, _ := strings.Cut(header, ";")
		size, err := strconv.ParseInt(strings.TrimSpace(sizeText), 16, 64)
		if err != nil || size < 0 || size > BodyLimit {
			return nil, nil, fmt.Errorf("chunk size %q", sizeText)
		}
		if size == 0 {
			break
		}
		chunk := make([]byte, size)
		if _, err := io.ReadFull(br, chunk); err != nil {
			return nil, nil, fmt.Errorf("chunk data: %w", err)
		}
		body = append(body, chunk...)
		if end, err := line(); err != nil || end != "" {
			return nil, nil, fmt.Errorf("chunk does not end with CRLF")
		}
	}
	trailer := map[string]string{}
	for {
		s, err := line()
		if err != nil || s == "" {
			break
		}
		k, v, found := strings.Cut(s, ":")
		if !found {
			return nil, nil, fmt.Errorf("trailer line %q", s)
		}
		trailer[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	return body, trailer, nil
}

func (f *Fake) hasActiveUploadsLocked(bucketName string) bool {
	for _, u := range f.data.Uploads {
		if u.Bucket == bucketName {
			return true
		}
	}
	return false
}

func checksumSpec(alg string) (string, func() hash.Hash, bool) {
	upper := strings.ToUpper(strings.TrimSpace(alg))
	for _, c := range checksums {
		if c.name == upper {
			return c.name, c.new, true
		}
	}
	return "", nil, false
}

func checksumValue(alg string, data []byte) string {
	_, mk, ok := checksumSpec(alg)
	if !ok {
		return ""
	}
	h := mk()
	h.Write(data)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func urlEncode(s, encoding string) string {
	if encoding == "url" {
		return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
	}
	return s
}

func (f *Fake) createMultipartUpload(r *http.Request, name, key string, reqOut *any) (response, *apiError) {
	_, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return response{}, failure(400, "IncompleteBody", "Unable to read request body.")
	}
	alg := strings.ToUpper(strings.TrimSpace(r.Header.Get("X-Amz-Checksum-Algorithm")))
	chkType := strings.ToUpper(strings.TrimSpace(r.Header.Get("X-Amz-Checksum-Type")))
	if chkType != "" && alg == "" {
		return response{}, failure(400, "InvalidArgument", "x-amz-checksum-type requires x-amz-checksum-algorithm.")
	}
	if slices.Contains(unsupportedChecksums, alg) {
		return response{}, notImplemented("the " + alg + " checksum")
	}
	if alg != "" {
		canon, _, ok := checksumSpec(alg)
		if !ok {
			return response{}, failure(400, "InvalidArgument", "Unsupported x-amz-checksum-algorithm: "+alg)
		}
		alg = canon
		if chkType == "" {
			if alg == "CRC64NVME" {
				chkType = "FULL_OBJECT"
			} else {
				chkType = "COMPOSITE"
			}
		}
		switch chkType {
		case "COMPOSITE":
			if alg == "CRC64NVME" {
				return response{}, failure(400, "InvalidRequest", "CRC64NVME checksum type must be FULL_OBJECT.")
			}
		case "FULL_OBJECT":
			if alg != "CRC32" && alg != "CRC32C" && alg != "CRC64NVME" {
				return response{}, failure(400, "InvalidRequest", alg+" checksum type must be COMPOSITE.")
			}
		default:
			return response{}, failure(400, "InvalidArgument", "Unsupported x-amz-checksum-type: "+chkType)
		}
	}
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		ct = defaultType
	}
	stored, aerr := readSettings(r.Header)
	if aerr != nil {
		return response{}, aerr
	}
	meta := extractMetadata(r.Header)
	recMeta := map[string]any{"content_type": ct}
	if len(meta) > 0 {
		recMeta["metadata"] = meta
	}
	if alg != "" {
		recMeta["checksum_algorithm"] = alg
		recMeta["checksum_type"] = chkType
	}
	*reqOut = recMeta

	f.mu.Lock()
	if f.data.Buckets[name] == nil {
		f.mu.Unlock()
		return response{}, noSuchBucket(name)
	}
	slot := name + "/" + key
	f.data.KeyUploads[slot]++
	slotHash := sha256.Sum256([]byte(slot))
	id := fmt.Sprintf("doppel-upload-%s-%06d", hex.EncodeToString(slotHash[:6]), f.data.KeyUploads[slot])
	f.data.Uploads[id] = &multipartUpload{
		UploadID:          id,
		Bucket:            name,
		Key:               key,
		ContentType:       ct,
		Metadata:          meta,
		Settings:          stored,
		ChecksumAlgorithm: alg,
		ChecksumType:      chkType,
		Initiated:         f.timestamp(),
		Parts:             map[int]*uploadPart{},
	}
	f.mu.Unlock()

	resp := ok(struct {
		XMLName  xml.Name `xml:"InitiateMultipartUploadResult" json:"-"`
		Bucket   string
		Key      string
		UploadId string
	}{Bucket: name, Key: key, UploadId: id})
	if alg != "" {
		resp.header.Set("X-Amz-Checksum-Algorithm", alg)
		resp.header.Set("X-Amz-Checksum-Type", chkType)
	}
	returnSettings(resp.header, stored, onUpload)
	return resp, nil
}

func (f *Fake) uploadPart(r *http.Request, name, key string, query url.Values) (*uploadPart, map[string]string, *apiError) {
	uploadID := query.Get("uploadId")
	if uploadID == "" {
		return nil, nil, failure(400, "InvalidArgument", "Missing uploadId.")
	}
	partNum, err := strconv.Atoi(query.Get("partNumber"))
	if err != nil || partNum < 1 || partNum > 10000 {
		return nil, nil, failure(400, "InvalidArgument", "Part number must be an integer between 1 and 10000, inclusive")
	}
	body, trailer, aerr := readBody(r)
	if aerr != nil {
		return nil, nil, aerr
	}
	sum := sha256.Sum256(body)
	md := md5.Sum(body)
	p := &uploadPart{
		PartNumber: partNum,
		Size:       int64(len(body)),
		SHA256:     hex.EncodeToString(sum[:]),
		MD5:        hex.EncodeToString(md[:]),
		Text:       len(body) <= files.NoiseLimit && files.IsText(body),
	}

	f.mu.Lock()
	bk := f.data.Buckets[name]
	u := f.data.Uploads[uploadID]
	if bk == nil {
		f.mu.Unlock()
		return p, nil, noSuchBucket(name)
	}
	if u == nil || u.Bucket != name || u.Key != key {
		f.mu.Unlock()
		return p, nil, noSuchUpload()
	}
	wantAlg := u.ChecksumAlgorithm
	f.mu.Unlock()

	chk, aerr := verifyDigests(r, body, trailer, md, sum)
	if aerr != nil {
		return p, nil, aerr
	}
	if wantAlg != "" {
		if chk != nil && chk.Algorithm != wantAlg {
			return p, nil, failure(400, "InvalidRequest", "Checksum algorithm does not match multipart upload.")
		}
		if chk == nil {
			chk = &Checksum{Algorithm: wantAlg, Value: checksumValue(wantAlg, body)}
		}
	}
	p.Checksum = chk

	if err := f.writeBlob(p.SHA256, body); err != nil {
		return p, nil, failure(500, "InternalError", "doppel: store part: "+err.Error())
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.data.Buckets[name] == nil {
		return p, nil, noSuchBucket(name)
	}
	if f.data.Uploads[uploadID] != u {
		return p, nil, noSuchUpload()
	}
	p.LastModified = f.timestamp()
	u.Parts[partNum] = p
	return p, u.Settings, nil
}

type completePartXML struct {
	PartNumber        int
	ETag              string
	ChecksumCRC32     string
	ChecksumCRC32C    string
	ChecksumCRC64NVME string
	ChecksumSHA1      string
	ChecksumSHA256    string
	ChecksumSHA512    string
	ChecksumMD5       string
}

func completePartChecksums(p completePartXML) []Checksum {
	var out []Checksum
	for _, item := range []Checksum{
		{Algorithm: "CRC32", Value: p.ChecksumCRC32},
		{Algorithm: "CRC32C", Value: p.ChecksumCRC32C},
		{Algorithm: "CRC64NVME", Value: p.ChecksumCRC64NVME},
		{Algorithm: "SHA1", Value: p.ChecksumSHA1},
		{Algorithm: "SHA256", Value: p.ChecksumSHA256},
		{Algorithm: "SHA512", Value: p.ChecksumSHA512},
		{Algorithm: "MD5", Value: p.ChecksumMD5},
	} {
		if strings.TrimSpace(item.Value) != "" {
			out = append(out, Checksum{Algorithm: item.Algorithm, Value: strings.TrimSpace(item.Value)})
		}
	}
	return out
}

var beforeCompletePublishHook func()

func (f *Fake) completeMultipartUpload(r *http.Request, name, key, uploadID, location string, reqOut *any) (response, *apiError) {
	if uploadID == "" {
		return response{}, failure(400, "InvalidArgument", "Missing uploadId.")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, (4<<20)+1))
	if err != nil {
		return response{}, failure(400, "IncompleteBody", "Unable to read CompleteMultipartUpload body.")
	}
	if len(raw) > 4<<20 {
		return response{}, failure(400, "MalformedXML", "The XML you provided was not well-formed or did not validate against our published schema.")
	}
	rawSHA := sha256.Sum256(raw)
	if v := r.Header.Get("X-Amz-Content-Sha256"); len(v) == 64 {
		if want, herr := hex.DecodeString(v); herr == nil && !bytes.Equal(want, rawSHA[:]) {
			return response{}, failure(400, "XAmzContentSHA256Mismatch", "The provided 'x-amz-content-sha256' header does not match what was computed.")
		}
	}
	var body struct {
		XMLName xml.Name          `xml:"CompleteMultipartUpload"`
		Parts   []completePartXML `xml:"Part"`
	}
	if err := xml.Unmarshal(raw, &body); err != nil || len(body.Parts) == 0 {
		return response{}, failure(400, "MalformedXML", "The XML you provided was not well-formed or did not validate against our published schema.")
	}
	*reqOut = map[string]any{"upload_id": uploadID, "parts": len(body.Parts)}

	prev := 0
	for _, rp := range body.Parts {
		if rp.PartNumber < 1 || rp.PartNumber > 10000 {
			return response{}, failure(400, "InvalidPart", "One or more of the specified parts could not be found. The part may not have been uploaded, or the specified entity tag may not match the part's entity tag.")
		}
		if rp.PartNumber <= prev {
			return response{}, failure(400, "InvalidPartOrder", "The list of parts was not in ascending order. Parts list must be specified in order by part number.")
		}
		prev = rp.PartNumber
	}

	type pickedPart struct {
		orig      *uploadPart
		part      uploadPart
		requested []Checksum
	}

	f.mu.Lock()
	bk := f.data.Buckets[name]
	u := f.data.Uploads[uploadID]
	if bk == nil {
		f.mu.Unlock()
		return response{}, noSuchBucket(name)
	}
	if u == nil || u.Bucket != name || u.Key != key {
		f.mu.Unlock()
		return response{}, noSuchUpload()
	}
	if u.ChecksumAlgorithm != "" && u.ChecksumType == "COMPOSITE" {
		for i, rp := range body.Parts {
			if rp.PartNumber != i+1 {
				f.mu.Unlock()
				return response{}, failure(400, "InvalidPartOrder", "For multipart uploads with composite checksums, part numbers must start at 1 and be consecutive.")
			}
		}
	}
	var totalSize int64
	picked := make([]pickedPart, 0, len(body.Parts))
	for _, rp := range body.Parts {
		stored := u.Parts[rp.PartNumber]
		if stored == nil {
			f.mu.Unlock()
			return response{}, failure(400, "InvalidPart", "One or more of the specified parts could not be found. The part may not have been uploaded, or the specified entity tag may not match the part's entity tag.")
		}
		wantETag := strings.Trim(strings.TrimSpace(rp.ETag), `"`)
		if wantETag == "" || !strings.EqualFold(wantETag, stored.MD5) {
			f.mu.Unlock()
			return response{}, failure(400, "InvalidPart", "One or more of the specified parts could not be found. The part may not have been uploaded, or the specified entity tag may not match the part's entity tag.")
		}
		totalSize += stored.Size
		if totalSize > BodyLimit {
			f.mu.Unlock()
			return response{}, tooLarge()
		}
		cp := *stored
		picked = append(picked, pickedPart{orig: stored, part: cp, requested: completePartChecksums(rp)})
	}
	contentType := u.ContentType
	meta := make(map[string]string, len(u.Metadata))
	for k, v := range u.Metadata {
		meta[k] = v
	}
	alg, chkType, stored := u.ChecksumAlgorithm, u.ChecksumType, u.Settings
	f.mu.Unlock()

	reqChkType := strings.ToUpper(strings.TrimSpace(r.Header.Get("X-Amz-Checksum-Type")))
	if reqChkType != "" && reqChkType != "COMPOSITE" && reqChkType != "FULL_OBJECT" {
		return response{}, failure(400, "InvalidArgument", "Unsupported x-amz-checksum-type: "+reqChkType)
	}
	if reqChkType != "" && reqChkType != chkType {
		return response{}, failure(400, "BadDigest", "The checksum type you specified did not match the multipart upload's checksum type.")
	}

	assembled := make([]byte, 0, totalSize)
	partMD5s := make([]byte, 0, len(picked)*md5.Size)
	var compositeRaw []byte
	for _, item := range picked {
		partBytes, err := os.ReadFile(filepath.Join(f.dir, blobsDir, item.part.SHA256))
		if err != nil {
			return response{}, failure(500, "InternalError", "doppel: read part: "+err.Error())
		}
		for _, want := range item.requested {
			actual := ""
			if item.part.Checksum != nil && item.part.Checksum.Algorithm == want.Algorithm {
				actual = item.part.Checksum.Value
			} else {
				actual = checksumValue(want.Algorithm, partBytes)
			}
			if actual != want.Value {
				return response{}, failure(400, "InvalidPart", "One or more of the specified parts could not be found. The part may not have been uploaded, or the specified entity tag may not match the part's entity tag.")
			}
		}
		rawMD5, err := hex.DecodeString(item.part.MD5)
		if err != nil || len(rawMD5) != md5.Size {
			return response{}, failure(500, "InternalError", "doppel: invalid part md5")
		}
		partMD5s = append(partMD5s, rawMD5...)
		assembled = append(assembled, partBytes...)
		if alg != "" && chkType == "COMPOSITE" {
			val := ""
			if item.part.Checksum != nil && item.part.Checksum.Algorithm == alg {
				val = item.part.Checksum.Value
			} else {
				val = checksumValue(alg, partBytes)
			}
			dec, derr := base64.StdEncoding.DecodeString(val)
			if derr != nil {
				return response{}, failure(500, "InternalError", "doppel: invalid part checksum")
			}
			compositeRaw = append(compositeRaw, dec...)
		}
	}

	finalSHA := sha256.Sum256(assembled)
	finalMD5 := md5.Sum(assembled)
	etagMD5 := md5.Sum(partMD5s)
	mpETag := fmt.Sprintf("%x-%d", etagMD5, len(picked))

	var finalChecksum *Checksum
	var finalChecksumType string
	if alg != "" {
		finalChecksumType = chkType
		var val string
		if chkType == "FULL_OBJECT" {
			val = checksumValue(alg, assembled)
		} else {
			_, mk, _ := checksumSpec(alg)
			h := mk()
			h.Write(compositeRaw)
			val = fmt.Sprintf("%s-%d", base64.StdEncoding.EncodeToString(h.Sum(nil)), len(picked))
		}
		seenChkHeader := false
		for _, c := range checksums {
			header := "x-amz-checksum-" + strings.ToLower(c.name)
			hdrVal := strings.TrimSpace(r.Header.Get(header))
			if hdrVal == "" {
				continue
			}
			if seenChkHeader {
				return response{}, failure(400, "InvalidRequest", "Expecting a single x-amz-checksum- header. Multiple checksum Types are not allowed.")
			}
			seenChkHeader = true
			if c.name != alg {
				return response{}, failure(400, "InvalidRequest", "Checksum algorithm does not match multipart upload.")
			}
			baseOnly, _, _ := strings.Cut(val, "-")
			if hdrVal != val && (chkType != "COMPOSITE" || hdrVal != baseOnly) {
				return response{}, failure(400, "BadDigest", "The "+alg+" you specified did not match the calculated checksum.")
			}
		}
		finalChecksum = &Checksum{Algorithm: alg, Value: val}
	}

	if len(meta) == 0 {
		meta = nil
	}
	obj := &Object{
		Size:         int64(len(assembled)),
		SHA256:       hex.EncodeToString(finalSHA[:]),
		MD5:          hex.EncodeToString(finalMD5[:]),
		ETag:         mpETag,
		Text:         len(assembled) <= files.NoiseLimit && files.IsText(assembled),
		ContentType:  contentType,
		Metadata:     meta,
		Settings:     stored,
		Checksum:     finalChecksum,
		ChecksumType: finalChecksumType,
	}
	*reqOut = objectRecord(obj)

	if err := f.writeBlob(obj.SHA256, assembled); err != nil {
		return response{}, failure(500, "InternalError", "doppel: store object: "+err.Error())
	}

	if beforeCompletePublishHook != nil {
		beforeCompletePublishHook()
	}

	f.mu.Lock()
	bk = f.data.Buckets[name]
	if bk == nil {
		f.mu.Unlock()
		return response{}, noSuchBucket(name)
	}
	if f.data.Uploads[uploadID] != u {
		f.mu.Unlock()
		return response{}, noSuchUpload()
	}
	for _, item := range picked {
		if u.Parts[item.part.PartNumber] != item.orig {
			f.mu.Unlock()
			return response{}, failure(400, "InvalidPart", "One or more of the specified parts could not be found. The part may not have been uploaded, or the specified entity tag may not match the part's entity tag.")
		}
	}
	bk.Objects[key] = obj
	delete(f.data.Uploads, uploadID)
	f.mu.Unlock()

	out := struct {
		XMLName           xml.Name `xml:"CompleteMultipartUploadResult" json:"-"`
		Location          string
		Bucket            string
		Key               string
		ETag              string
		ChecksumCRC32     string `xml:",omitempty" json:",omitempty"`
		ChecksumCRC32C    string `xml:",omitempty" json:",omitempty"`
		ChecksumCRC64NVME string `xml:",omitempty" json:",omitempty"`
		ChecksumSHA1      string `xml:",omitempty" json:",omitempty"`
		ChecksumSHA256    string `xml:",omitempty" json:",omitempty"`
		ChecksumSHA512    string `xml:",omitempty" json:",omitempty"`
		ChecksumMD5       string `xml:",omitempty" json:",omitempty"`
		ChecksumType      string `xml:",omitempty" json:",omitempty"`
	}{
		Location:     location,
		Bucket:       name,
		Key:          key,
		ETag:         etag(obj),
		ChecksumType: obj.ChecksumType,
	}
	if obj.Checksum != nil {
		switch obj.Checksum.Algorithm {
		case "CRC32":
			out.ChecksumCRC32 = obj.Checksum.Value
		case "CRC32C":
			out.ChecksumCRC32C = obj.Checksum.Value
		case "CRC64NVME":
			out.ChecksumCRC64NVME = obj.Checksum.Value
		case "SHA1":
			out.ChecksumSHA1 = obj.Checksum.Value
		case "SHA256":
			out.ChecksumSHA256 = obj.Checksum.Value
		case "SHA512":
			out.ChecksumSHA512 = obj.Checksum.Value
		case "MD5":
			out.ChecksumMD5 = obj.Checksum.Value
		}
	}
	resp := ok(out)
	resp.header.Set("Etag", etag(obj))
	returnSettings(resp.header, stored, onFinish)
	if obj.Checksum != nil {
		resp.header.Set("X-Amz-Checksum-"+obj.Checksum.Algorithm, obj.Checksum.Value)
		resp.header.Set("X-Amz-Checksum-Type", checksumType(obj))
	}
	return resp, nil
}

func (f *Fake) abortMultipartUpload(name, key, uploadID string) (response, *apiError) {
	if uploadID == "" {
		return response{}, failure(400, "InvalidArgument", "Missing uploadId.")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.data.Buckets[name] == nil {
		return response{}, noSuchBucket(name)
	}
	u := f.data.Uploads[uploadID]
	if u == nil || u.Bucket != name || u.Key != key {
		return response{}, noSuchUpload()
	}
	delete(f.data.Uploads, uploadID)
	return response{status: 204}, nil
}

func (f *Fake) listParts(name, key string, q url.Values) (response, *apiError) {
	uploadID := q.Get("uploadId")
	if uploadID == "" {
		return response{}, failure(400, "InvalidArgument", "Missing uploadId.")
	}
	maxParts := 1000
	if v := q.Get("max-parts"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return response{}, failure(400, "InvalidArgument", "Provided max-parts not an integer or within integer range")
		}
		maxParts = min(n, 1000)
	}
	marker := 0
	if v := q.Get("part-number-marker"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return response{}, failure(400, "InvalidArgument", "Provided part-number-marker not an integer or within integer range")
		}
		marker = n
	}
	encoding := q.Get("encoding-type")
	if encoding != "" && encoding != "url" {
		return response{}, failure(400, "InvalidArgument", "Invalid Encoding Method specified in Request")
	}

	f.mu.Lock()
	if f.data.Buckets[name] == nil {
		f.mu.Unlock()
		return response{}, noSuchBucket(name)
	}
	u := f.data.Uploads[uploadID]
	if u == nil || u.Bucket != name || u.Key != key {
		f.mu.Unlock()
		return response{}, noSuchUpload()
	}
	alg, chkType, class := u.ChecksumAlgorithm, u.ChecksumType, classOf(u.Settings)
	parts := make([]uploadPart, 0, len(u.Parts))
	for _, p := range u.Parts {
		parts = append(parts, *p)
	}
	f.mu.Unlock()

	sort.Slice(parts, func(i, j int) bool { return parts[i].PartNumber < parts[j].PartNumber })

	type partOut struct {
		PartNumber        int
		LastModified      string
		ETag              string
		Size              int64
		ChecksumCRC32     string `xml:",omitempty" json:",omitempty"`
		ChecksumCRC32C    string `xml:",omitempty" json:",omitempty"`
		ChecksumCRC64NVME string `xml:",omitempty" json:",omitempty"`
		ChecksumSHA1      string `xml:",omitempty" json:",omitempty"`
		ChecksumSHA256    string `xml:",omitempty" json:",omitempty"`
		ChecksumSHA512    string `xml:",omitempty" json:",omitempty"`
		ChecksumMD5       string `xml:",omitempty" json:",omitempty"`
	}
	out := struct {
		XMLName              xml.Name `xml:"ListPartsResult" json:"-"`
		Bucket               string
		Key                  string
		UploadId             string
		PartNumberMarker     int
		NextPartNumberMarker int `xml:",omitempty" json:",omitempty"`
		MaxParts             int
		EncodingType         string `xml:",omitempty" json:",omitempty"`
		IsTruncated          bool
		ChecksumAlgorithm    string `xml:",omitempty" json:",omitempty"`
		ChecksumType         string `xml:",omitempty" json:",omitempty"`
		Initiator            owner
		Owner                owner
		StorageClass         string
		Part                 []partOut `xml:"Part" json:",omitempty"`
	}{
		Bucket:            name,
		Key:               urlEncode(key, encoding),
		UploadId:          uploadID,
		PartNumberMarker:  marker,
		MaxParts:          maxParts,
		EncodingType:      encoding,
		ChecksumAlgorithm: alg,
		ChecksumType:      chkType,
		Initiator:         theOwner,
		Owner:             theOwner,
		StorageClass:      class,
	}
	for _, p := range parts {
		if p.PartNumber <= marker {
			continue
		}
		if len(out.Part) == maxParts {
			out.IsTruncated = true
			if len(out.Part) > 0 {
				out.NextPartNumberMarker = out.Part[len(out.Part)-1].PartNumber
			} else {
				out.NextPartNumberMarker = marker
			}
			break
		}
		lm := p.LastModified
		if lm == "" {
			lm = f.timestamp()
		}
		entry := partOut{
			PartNumber:   p.PartNumber,
			LastModified: lm,
			ETag:         `"` + p.MD5 + `"`,
			Size:         p.Size,
		}
		if p.Checksum != nil {
			switch p.Checksum.Algorithm {
			case "CRC32":
				entry.ChecksumCRC32 = p.Checksum.Value
			case "CRC32C":
				entry.ChecksumCRC32C = p.Checksum.Value
			case "CRC64NVME":
				entry.ChecksumCRC64NVME = p.Checksum.Value
			case "SHA1":
				entry.ChecksumSHA1 = p.Checksum.Value
			case "SHA256":
				entry.ChecksumSHA256 = p.Checksum.Value
			case "SHA512":
				entry.ChecksumSHA512 = p.Checksum.Value
			case "MD5":
				entry.ChecksumMD5 = p.Checksum.Value
			}
		}
		out.Part = append(out.Part, entry)
	}
	return ok(out), nil
}

func (f *Fake) listMultipartUploads(name string, q url.Values) (response, *apiError) {
	maxUploads := 1000
	if v := q.Get("max-uploads"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return response{}, failure(400, "InvalidArgument", "Provided max-uploads not an integer or within integer range")
		}
		maxUploads = min(n, 1000)
	}
	encoding := q.Get("encoding-type")
	if encoding != "" && encoding != "url" {
		return response{}, failure(400, "InvalidArgument", "Invalid Encoding Method specified in Request")
	}
	prefix := q.Get("prefix")
	delimiter := q.Get("delimiter")
	keyMarker := q.Get("key-marker")
	uploadIDMarker := q.Get("upload-id-marker")

	f.mu.Lock()
	if f.data.Buckets[name] == nil {
		f.mu.Unlock()
		return response{}, noSuchBucket(name)
	}
	var uploads []multipartUpload
	for _, u := range f.data.Uploads {
		if u.Bucket == name {
			uploads = append(uploads, *u)
		}
	}
	f.mu.Unlock()

	sort.Slice(uploads, func(i, j int) bool {
		if uploads[i].Key != uploads[j].Key {
			return uploads[i].Key < uploads[j].Key
		}
		return uploads[i].UploadID < uploads[j].UploadID
	})

	type uploadEntry struct {
		Key               string
		UploadId          string
		Initiator         owner
		Owner             owner
		StorageClass      string
		Initiated         string
		ChecksumAlgorithm string `xml:",omitempty" json:",omitempty"`
		ChecksumType      string `xml:",omitempty" json:",omitempty"`
	}
	type commonPrefix struct {
		Prefix string
	}
	out := struct {
		XMLName            xml.Name `xml:"ListMultipartUploadsResult" json:"-"`
		Bucket             string
		KeyMarker          string `xml:",omitempty" json:",omitempty"`
		UploadIdMarker     string `xml:",omitempty" json:",omitempty"`
		NextKeyMarker      string `xml:",omitempty" json:",omitempty"`
		NextUploadIdMarker string `xml:",omitempty" json:",omitempty"`
		Prefix             string `xml:",omitempty" json:",omitempty"`
		Delimiter          string `xml:",omitempty" json:",omitempty"`
		MaxUploads         int
		EncodingType       string `xml:",omitempty" json:",omitempty"`
		IsTruncated        bool
		Upload             []uploadEntry  `xml:"Upload" json:",omitempty"`
		CommonPrefixes     []commonPrefix `json:",omitempty"`
	}{
		Bucket:         name,
		KeyMarker:      urlEncode(keyMarker, encoding),
		UploadIdMarker: uploadIDMarker,
		Prefix:         urlEncode(prefix, encoding),
		Delimiter:      urlEncode(delimiter, encoding),
		MaxUploads:     maxUploads,
		EncodingType:   encoding,
	}

	emitted := 0
	lastPrefix := ""
	lastRawKey := ""
	lastUploadID := ""
	for _, u := range uploads {
		if !strings.HasPrefix(u.Key, prefix) {
			continue
		}
		if keyMarker != "" {
			if u.Key < keyMarker {
				continue
			}
			if u.Key == keyMarker && (uploadIDMarker == "" || u.UploadID <= uploadIDMarker) {
				continue
			}
		}
		if delimiter != "" {
			if idx := strings.Index(u.Key[len(prefix):], delimiter); idx >= 0 {
				cp := u.Key[:len(prefix)+idx+len(delimiter)]
				if keyMarker != "" && cp <= keyMarker {
					continue
				}
				if cp == lastPrefix {
					lastRawKey = u.Key
					continue
				}
				if emitted == maxUploads {
					out.IsTruncated = true
					break
				}
				lastPrefix = cp
				lastRawKey = u.Key
				lastUploadID = ""
				emitted++
				out.CommonPrefixes = append(out.CommonPrefixes, commonPrefix{Prefix: urlEncode(cp, encoding)})
				continue
			}
		}
		if emitted == maxUploads {
			out.IsTruncated = true
			break
		}
		lastPrefix = ""
		lastRawKey = u.Key
		lastUploadID = u.UploadID
		emitted++
		out.Upload = append(out.Upload, uploadEntry{
			Key:               urlEncode(u.Key, encoding),
			UploadId:          u.UploadID,
			Initiator:         theOwner,
			Owner:             theOwner,
			StorageClass:      classOf(u.Settings),
			Initiated:         u.Initiated,
			ChecksumAlgorithm: u.ChecksumAlgorithm,
			ChecksumType:      u.ChecksumType,
		})
	}
	if out.IsTruncated {
		out.NextKeyMarker = urlEncode(lastRawKey, encoding)
		out.NextUploadIdMarker = lastUploadID
	}
	return ok(out), nil
}
