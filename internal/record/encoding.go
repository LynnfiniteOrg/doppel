package record

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const MaxDecoded = 64 << 20

func Codings(values []string) []string {
	var out []string
	for _, v := range values {
		for _, c := range strings.Split(v, ",") {
			c = strings.ToLower(strings.TrimSpace(c))
			if c != "" && c != "identity" {
				out = append(out, c)
			}
		}
	}
	return out
}

func Decodable(coding string) bool {
	switch strings.ToLower(coding) {
	case "gzip", "x-gzip", "deflate", "identity":
		return true
	}
	return false
}

func Decode(contentEncoding []string, body []byte) ([]byte, string) {
	codings := Codings(contentEncoding)
	if len(codings) == 0 || len(body) == 0 {
		return body, ""
	}
	out := body
	for i := len(codings) - 1; i >= 0; i-- {
		c := codings[i]
		if !Decodable(c) {
			return body, fmt.Sprintf("content coding %q is not one doppel can decode (gzip, deflate)", c)
		}
		decoded, err := decodeOne(c, out)
		if err != nil {
			return body, fmt.Sprintf("the body does not decode as %s: %v", c, err)
		}
		out = decoded
	}
	return out, ""
}

var errTooLarge = fmt.Errorf("it decodes to more than %d MiB", MaxDecoded>>20)

func decodeOne(coding string, body []byte) ([]byte, error) {
	if coding == "deflate" {
		out, err := readZlib(body)
		if err == nil || errors.Is(err, errTooLarge) {
			return out, err
		}
		if raw, rerr := readLimited(flate.NewReader(bytes.NewReader(body))); rerr == nil || errors.Is(rerr, errTooLarge) {
			return raw, rerr
		}
		return nil, err
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	return readLimited(zr)
}

func readZlib(body []byte) ([]byte, error) {
	zr, err := zlib.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	return readLimited(zr)
}

func readLimited(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxDecoded+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxDecoded {
		return nil, errTooLarge
	}
	return b, nil
}

func DecodedBody(h http.Header, body []byte) (v any, problem string) {
	decoded, problem := Decode(h.Values("Content-Encoding"), body)
	return parseBody(h.Get("Content-Type"), decoded, true), problem
}

func AcceptDecodable(values []string) (header string, changed bool) {
	var kept []string
	acceptable := false
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			coding, params, _ := strings.Cut(part, ";")
			if !Decodable(strings.TrimSpace(coding)) {
				changed = true
				continue
			}
			kept = append(kept, part)
			if !zeroQ(params) {
				acceptable = true
			}
		}
	}
	if !changed {
		return strings.Join(values, ", "), false
	}
	if !acceptable {
		return "identity", true
	}
	return strings.Join(kept, ", "), true
}

func zeroQ(params string) bool {
	for _, p := range strings.Split(params, ";") {
		name, value, ok := strings.Cut(strings.TrimSpace(p), "=")
		if ok && strings.EqualFold(strings.TrimSpace(name), "q") {
			value = strings.TrimSpace(value)
			return strings.Trim(strings.TrimPrefix(value, "0"), ".0") == "" && strings.HasPrefix(value, "0")
		}
	}
	return false
}
