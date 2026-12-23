package s3

import (
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	storageClass     = "X-Amz-Storage-Class"
	encryption       = "X-Amz-Server-Side-Encryption"
	kmsKey           = "X-Amz-Server-Side-Encryption-Aws-Kms-Key-Id"
	kmsContext       = "X-Amz-Server-Side-Encryption-Context"
	bucketKey        = "X-Amz-Server-Side-Encryption-Bucket-Key-Enabled"
	customerAlg      = "X-Amz-Server-Side-Encryption-Customer-Algorithm"
	customerKey      = "X-Amz-Server-Side-Encryption-Customer-Key"
	customerKeyMD5   = "X-Amz-Server-Side-Encryption-Customer-Key-Md5"
	tagging          = "X-Amz-Tagging"
	eventHoldDays    = "X-Amz-Object-Lock-Event-Hold-Duration-Days"
	eventHoldYears   = "X-Amz-Object-Lock-Event-Hold-Duration-Years"
	defaultClass     = "STANDARD"
	defaultAlgorithm = "AES256"
)

// Where S3 sends a setting back, besides GET and HEAD of the object.
const (
	onRead   = 1 << iota // GET and HEAD
	onUpload             // PutObject and CreateMultipartUpload
	onPart               // UploadPart
	onFinish             // CompleteMultipartUpload
)

// setting is an upload header that S3 keeps with the object. The report shows it under name, its
// name in Amazon's API model. That has capitals, which the app's own metadata names never have.
type setting struct {
	header, name string
	returned     int
	// standard is what S3 uses when the header isn't sent, so sending it is not a difference.
	standard string
	check    func(string) (string, *apiError)
}

var settings = []setting{
	{header: "Cache-Control", name: "CacheControl", returned: onRead},
	{header: "Content-Disposition", name: "ContentDisposition", returned: onRead},
	{header: "Content-Encoding", name: "ContentEncoding", returned: onRead, check: storedEncoding},
	{header: "Content-Language", name: "ContentLanguage", returned: onRead},
	{header: "Expires", name: "Expires", returned: onRead},
	{header: "X-Amz-Website-Redirect-Location", name: "WebsiteRedirectLocation", returned: onRead},
	{header: storageClass, name: "StorageClass", returned: onRead, standard: defaultClass, check: checkStorageClass},
	{header: tagging, name: "Tagging", check: checkTags},
	{header: encryption, name: "ServerSideEncryption", returned: onRead | onUpload | onPart | onFinish, standard: defaultAlgorithm,
		check: oneOf("InvalidEncryptionAlgorithmError", defaultAlgorithm, "aws:kms", "aws:kms:dsse")},
	{header: kmsKey, name: "SSEKMSKeyId", returned: onRead | onUpload | onPart | onFinish, standard: "alias/aws/s3"},
	{header: kmsContext, name: "SSEKMSEncryptionContext", returned: onUpload, check: checkContext},
	{header: bucketKey, name: "BucketKeyEnabled", returned: onRead | onUpload | onPart | onFinish, standard: "false", check: oneOf("InvalidArgument", "true", "false")},
	{header: customerAlg, name: "SSECustomerAlgorithm", returned: onRead | onUpload | onPart, check: oneOf("InvalidEncryptionAlgorithmError", defaultAlgorithm)},
	{header: customerKeyMD5, name: "SSECustomerKeyMD5", returned: onRead | onUpload | onPart},
	{header: "X-Amz-Object-Lock-Mode", name: "ObjectLockMode", returned: onRead, check: oneOf("InvalidArgument", "GOVERNANCE", "COMPLIANCE")},
	{header: "X-Amz-Object-Lock-Retain-Until-Date", name: "ObjectLockRetainUntilDate", returned: onRead, check: checkDate},
	{header: "X-Amz-Object-Lock-Legal-Hold", name: "ObjectLockLegalHoldStatus", returned: onRead, standard: "OFF", check: oneOf("InvalidArgument", "ON", "OFF")},
	{header: "X-Amz-Object-Lock-Event-Hold", name: "ObjectLockEventHold", returned: onRead, standard: "OFF", check: oneOf("InvalidArgument", "ON", "OFF")},
	{header: eventHoldDays, name: "ObjectLockEventHoldDurationDays", returned: onRead, check: checkCount},
	{header: eventHoldYears, name: "ObjectLockEventHoldDurationYears", returned: onRead, check: checkCount},
}

// readSettings returns what the upload asked S3 to keep, by header name.
func readSettings(h http.Header) (map[string]string, *apiError) {
	if h.Get("X-Amz-Write-Offset-Bytes") != "" {
		return nil, notImplemented("appending to an object (the x-amz-write-offset-bytes header)")
	}
	out := map[string]string{}
	for _, s := range settings {
		v := strings.Join(h.Values(s.header), ",")
		if v == "" {
			continue
		}
		if s.check != nil {
			var err *apiError
			if v, err = s.check(v); err != nil {
				err.message += " (" + strings.ToLower(s.header) + ")"
				return nil, err
			}
		}
		if v != "" {
			out[s.header] = v
		}
	}
	if sent := h.Get(customerKey) != ""; sent != (out[customerAlg] != "") || sent != (out[customerKeyMD5] != "") {
		return nil, failure(400, "InvalidArgument", "Encryption with a customer-provided key needs the algorithm, the key and the key's MD5.")
	}
	if out[eventHoldDays] != "" && out[eventHoldYears] != "" {
		return nil, failure(400, "InvalidArgument", "An event hold's duration can be in days or in years, not both.")
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// returnSettings adds the headers S3 answers with at one of the places above.
func returnSettings(h http.Header, stored map[string]string, where int) {
	for _, s := range settings {
		if v := stored[s.header]; v != "" && s.returned&where != 0 {
			h.Set(s.header, v)
		}
	}
	// S3 encrypts every object, with its own keys unless told otherwise, and says so.
	if stored[encryption] == "" && stored[customerAlg] == "" {
		h.Set(encryption, defaultAlgorithm)
	}
	if where != onRead {
		return
	}
	if h.Get(storageClass) == defaultClass {
		h.Del(storageClass)
	}
	if n := len(tagsOf(stored)); n > 0 {
		h.Set("X-Amz-Tagging-Count", strconv.Itoa(n))
	}
}

// comparedMetadata is an object's own metadata and its settings, as the report shows them. A
// setting sent with S3's default value is left out, like one that wasn't sent.
func comparedMetadata(own, stored map[string]string) map[string]string {
	if len(stored) == 0 {
		return own
	}
	out := maps.Clone(own)
	if out == nil {
		out = map[string]string{}
	}
	for _, s := range settings {
		v := stored[s.header]
		switch {
		case v == "" || v == s.standard:
		case s.header == tagging:
			for _, t := range tagsOf(stored) {
				out[s.name+" "+t.Key] = t.Value
			}
		case s.header == kmsContext:
			out[s.name] = contextText(v)
		default:
			out[s.name] = v
		}
	}
	return out
}

func classOf(stored map[string]string) string {
	if v := stored[storageClass]; v != "" {
		return v
	}
	return defaultClass
}

func oneOf(code string, values ...string) func(string) (string, *apiError) {
	return func(v string) (string, *apiError) {
		if !slices.Contains(values, v) {
			return "", failure(400, code, fmt.Sprintf("%q is not valid. Valid values: %s", v, strings.Join(values, ", ")))
		}
		return v, nil
	}
}

func checkStorageClass(v string) (string, *apiError) {
	switch v {
	case defaultClass, "REDUCED_REDUNDANCY", "STANDARD_IA", "ONEZONE_IA", "INTELLIGENT_TIERING", "GLACIER", "GLACIER_IR", "DEEP_ARCHIVE":
		return v, nil
	case "OUTPOSTS", "SNOW", "EXPRESS_ONEZONE", "FSX_OPENZFS", "FSX_ONTAP", "AWS_BACKUP_WARM", "AWS_BACKUP_LOW_COST_WARM":
		return "", notImplemented("the " + v + " storage class, which general purpose buckets don't have")
	}
	return "", failure(400, "InvalidStorageClass", "The storage class you specified is not valid")
}

// storedEncoding drops aws-chunked, which describes the request and is not kept with the object.
func storedEncoding(v string) (string, *apiError) {
	if !strings.Contains(v, "aws-chunked") {
		return v, nil
	}
	var kept []string
	for _, enc := range strings.Split(v, ",") {
		if enc = strings.TrimSpace(enc); enc != "" && enc != "aws-chunked" {
			kept = append(kept, enc)
		}
	}
	return strings.Join(kept, ","), nil
}

func checkDate(v string) (string, *apiError) {
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return "", failure(400, "InvalidArgument", "The date must be in ISO 8601 format")
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z"), nil
}

func checkCount(v string) (string, *apiError) {
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return "", failure(400, "InvalidArgument", "The duration must be a positive integer")
	}
	return strconv.Itoa(n), nil
}

func checkContext(v string) (string, *apiError) {
	var context map[string]string
	b, err := base64.StdEncoding.DecodeString(v)
	if err != nil || json.Unmarshal(b, &context) != nil {
		return "", failure(400, "InvalidArgument", "The encryption context must be Base64-encoded JSON with string values")
	}
	return v, nil
}

// contextText is the context as JSON with sorted keys, since their order has no meaning.
func contextText(v string) string {
	var context map[string]string
	b, err := base64.StdEncoding.DecodeString(v)
	if err != nil || json.Unmarshal(b, &context) != nil {
		return v
	}
	b, _ = json.Marshal(context)
	return string(b)
}

type tag struct{ Key, Value string }

func checkTags(v string) (string, *apiError) {
	tags, err := url.ParseQuery(v)
	if err != nil {
		return "", failure(400, "InvalidArgument", "The tags must be encoded as URL query parameters")
	}
	if len(tags) > 10 {
		return "", failure(400, "InvalidTag", "An object can have at most 10 tags")
	}
	size := func(s string) int { return len(utf16.Encode([]rune(s))) }
	for k, values := range tags {
		switch {
		case len(values) > 1:
			return "", failure(400, "InvalidTag", "Cannot provide multiple Tags with the same key")
		case k == "" || size(k) > 128 || !utf8.ValidString(k):
			return "", failure(400, "InvalidTag", "A tag key must have 1 to 128 characters")
		case size(values[0]) > 256 || !utf8.ValidString(values[0]):
			return "", failure(400, "InvalidTag", "A tag value can have at most 256 characters")
		case strings.HasPrefix(strings.ToLower(k), "aws:"):
			return "", failure(400, "InvalidTag", "Tag keys can't start with aws:, which is reserved for system tags")
		}
	}
	return tags.Encode(), nil
}

func tagsOf(stored map[string]string) []tag {
	values, _ := url.ParseQuery(stored[tagging])
	out := make([]tag, 0, len(values))
	for _, k := range slices.Sorted(maps.Keys(values)) {
		out = append(out, tag{k, values.Get(k)})
	}
	return out
}

func (f *Fake) getObjectTagging(name, key string) (response, *apiError) {
	f.mu.Lock()
	defer f.mu.Unlock()
	bk := f.data.Buckets[name]
	if bk == nil {
		return response{}, noSuchBucket(name)
	}
	o := bk.Objects[key]
	if o == nil {
		return response{}, noSuchKey()
	}
	return ok(struct {
		XMLName xml.Name `xml:"Tagging" json:"-"`
		TagSet  struct{ Tag []tag }
	}{TagSet: struct{ Tag []tag }{tagsOf(o.Settings)}}), nil
}
