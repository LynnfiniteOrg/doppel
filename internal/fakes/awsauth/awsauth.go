package awsauth

import (
	"net/http"
	"net/url"
	"strings"
)

func Signed(r *http.Request, query url.Values) bool {
	if strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
		return true
	}
	return query.Get("X-Amz-Algorithm") == "AWS4-HMAC-SHA256" && query.Get("X-Amz-Signature") != ""
}
