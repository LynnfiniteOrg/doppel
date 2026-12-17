package mailmsg

import (
	"mime"
	"strings"
)

func Addresses(values ...string) []any {
	var out []string
	for _, v := range values {
		if strings.TrimSpace(v) == "" {
			continue
		}
		out = append(out, FormatAddresses(v)...)
	}
	if len(out) == 0 {
		return nil
	}
	return Strs(out)
}

func ValidAddresses(v string) bool {
	list, err := addressParser.ParseList(v)
	return err == nil && len(list) > 0
}

func Bare(v string) string {
	a, err := addressParser.Parse(v)
	if err != nil {
		return ""
	}
	return strings.ToLower(a.Address)
}

func Attachment(filename, contentType string, content []byte) map[string]any {
	a := map[string]any{"content_type": ContentType(contentType), "size": len(content), "sha256": Digest(content)}
	if filename != "" {
		a["filename"] = filename
	}
	return a
}

func ContentType(v string) string {
	media, _, err := mime.ParseMediaType(v)
	if err != nil || media == "" {
		return "application/octet-stream"
	}
	return media
}
