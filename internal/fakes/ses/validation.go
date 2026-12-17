package ses

import "fmt"

func validateShapes(body map[string]any) *apiError {
	var first *apiError
	fail := func(msg string) {
		if first == nil {
			first = badRequest(msg)
		}
	}
	object := func(v any, path string, keys ...string) map[string]any {
		m, ok := v.(map[string]any)
		if !ok {
			fail(path + " must be an object.")
			return nil
		}
		known := map[string]bool{}
		for _, k := range keys {
			known[k] = true
		}
		for _, k := range sortedKeys(m) {
			if !known[k] {
				fail(fmt.Sprintf("doppel's fake SES does not support the field %q", path+"."+k))
			}
		}
		return m
	}
	list := func(v any, path string) []any {
		xs, ok := v.([]any)
		if !ok {
			fail(path + " must be a list.")
		}
		return xs
	}
	addresses := func(v any, path string) {
		for _, x := range list(v, path) {
			if _, ok := x.(string); !ok {
				fail(path + " must contain strings.")
			}
		}
	}
	if v, ok := body["Destination"]; ok {
		m := object(v, "Destination", "ToAddresses", "CcAddresses", "BccAddresses")
		for _, k := range sortedKeys(m) {
			addresses(m[k], "Destination."+k)
		}
	}
	if v, ok := body["ReplyToAddresses"]; ok {
		addresses(v, "ReplyToAddresses")
	}
	if v, ok := body["EmailTags"]; ok {
		for _, tag := range list(v, "EmailTags") {
			m := object(tag, "EmailTags", "Name", "Value")
			for _, k := range []string{"Name", "Value"} {
				if _, ok := m[k].(string); !ok {
					fail("EmailTags." + k + " must be a string.")
				}
			}
		}
	}
	if v, ok := body["ListManagementOptions"]; ok {
		object(v, "ListManagementOptions", "ContactListName", "TopicName")
	}
	content, ok := body["Content"].(map[string]any)
	if !ok {
		return first
	}
	for _, kind := range sortedKeys(content) {
		path := "Content." + kind
		if kind == "Raw" {
			object(content[kind], path, "Data")
			continue
		}
		keys := []string{"Subject", "Body", "Headers", "Attachments"}
		if kind == "Template" {
			keys = []string{"TemplateName", "TemplateArn", "TemplateData", "TemplateContent", "Headers", "Attachments"}
		} else if kind != "Simple" {
			continue
		}
		m := object(content[kind], path, keys...)
		if v, ok := m["Subject"]; ok {
			object(v, path+".Subject", "Data", "Charset")
		}
		if v, ok := m["Body"]; ok {
			b := object(v, path+".Body", "Text", "Html")
			for _, k := range sortedKeys(b) {
				object(b[k], path+".Body."+k, "Data", "Charset")
			}
		}
		if v, ok := m["TemplateContent"]; ok {
			object(v, path+".TemplateContent", "Subject", "Text", "Html")
		}
		if v, ok := m["Headers"]; ok {
			for _, h := range list(v, path+".Headers") {
				hm := object(h, path+".Headers", "Name", "Value")
				for _, k := range []string{"Name", "Value"} {
					if _, ok := hm[k].(string); !ok {
						fail(path + ".Headers." + k + " must be a string.")
					}
				}
			}
		}
		if v, ok := m["Attachments"]; ok {
			for _, a := range list(v, path+".Attachments") {
				am := object(a, path+".Attachments", "RawContent", "FileName", "ContentDisposition", "ContentDescription", "ContentId", "ContentTransferEncoding", "ContentType")
				if v, ok := am["ContentDisposition"]; ok && v != "INLINE" && v != "ATTACHMENT" {
					fail("ContentDisposition must be INLINE or ATTACHMENT.")
				}
				if v, ok := am["ContentTransferEncoding"]; ok && v != "BASE64" && v != "QUOTED_PRINTABLE" && v != "SEVEN_BIT" {
					fail("ContentTransferEncoding must be BASE64, QUOTED_PRINTABLE or SEVEN_BIT.")
				}
			}
		}
	}
	return first
}
