package sendgrid

import "fmt"

func validateShapes(body map[string]any) []apiError {
	var errs []apiError
	object := func(v any, path string, keys ...string) map[string]any {
		m, ok := v.(map[string]any)
		if !ok {
			errs = append(errs, fieldError(path, "The field must be an object."))
			return nil
		}
		if len(keys) > 0 {
			allowed := map[string]bool{}
			for _, k := range keys {
				allowed[k] = true
			}
			for _, k := range sortedKeys(m) {
				if !allowed[k] {
					errs = append(errs, fieldError(path+"."+k, fmt.Sprintf("doppel's fake SendGrid does not support the field %q", path+"."+k)))
				}
			}
		}
		return m
	}
	stringsMap := func(v any, path string) {
		m := object(v, path)
		for _, k := range sortedKeys(m) {
			if _, ok := m[k].(string); !ok {
				errs = append(errs, fieldError(path+"."+k, "The value must be a string."))
			}
		}
	}
	list := func(v any, path string) []any {
		xs, ok := v.([]any)
		if !ok {
			errs = append(errs, fieldError(path, "The field must be an array."))
		}
		return xs
	}
	for _, k := range []string{"from", "reply_to"} {
		if v, ok := body[k]; ok {
			object(v, k, "email", "name")
		}
	}
	if v, ok := body["reply_to_list"]; ok {
		for i, a := range list(v, "reply_to_list") {
			object(a, fmt.Sprintf("reply_to_list.%d", i), "email", "name")
		}
	}
	for _, k := range []string{"headers", "custom_args"} {
		if v, ok := body[k]; ok {
			stringsMap(v, k)
		}
	}
	if v, ok := body["personalizations"]; ok {
		for i, p := range list(v, "personalizations") {
			path := fmt.Sprintf("personalizations.%d", i)
			pm, ok := p.(map[string]any)
			if !ok {
				continue
			}
			for _, k := range []string{"headers", "custom_args"} {
				if v, ok := pm[k]; ok {
					stringsMap(v, path+"."+k)
				}
			}
			for _, k := range []string{"substitutions", "dynamic_template_data"} {
				if v, ok := pm[k]; ok {
					object(v, path+"."+k)
				}
			}
			if v, ok := pm["from"]; ok {
				object(v, path+".from", "email", "name")
			}
			for _, k := range []string{"to", "cc", "bcc"} {
				if xs, ok := pm[k].([]any); ok {
					for j, a := range xs {
						object(a, fmt.Sprintf("%s.%s.%d", path, k, j), "email", "name")
					}
				}
			}
		}
	}
	if v, ok := body["content"]; ok {
		for i, c := range list(v, "content") {
			object(c, fmt.Sprintf("content.%d", i), "type", "value")
		}
	}
	if v, ok := body["attachments"]; ok {
		for i, a := range list(v, "attachments") {
			object(a, fmt.Sprintf("attachments.%d", i), "content", "type", "filename", "disposition", "content_id", "size", "sha256")
		}
	}
	if v, ok := body["categories"]; ok {
		for i, c := range list(v, "categories") {
			if _, ok := c.(string); !ok {
				errs = append(errs, fieldError(fmt.Sprintf("categories.%d", i), "The category must be a string."))
			}
		}
	}
	if v, ok := body["mail_settings"]; ok {
		m := object(v, "mail_settings")
		for _, k := range sortedKeys(m) {
			if !mailSettings[k] {
				continue
			}
			keys := []string{"enable"}
			if k == "footer" {
				keys = append(keys, "text", "html")
			}
			s := object(m[k], "mail_settings."+k, keys...)
			if enable, ok := s["enable"]; ok {
				if _, ok := enable.(bool); !ok {
					errs = append(errs, fieldError("mail_settings."+k+".enable", "The enable field must be a boolean."))
				}
			}
		}
	}
	if v, ok := body["tracking_settings"]; ok {
		m := object(v, "tracking_settings", "click_tracking", "open_tracking", "subscription_tracking", "ganalytics")
		for _, k := range sortedKeys(m) {
			keys := map[string][]string{"click_tracking": {"enable", "enable_text"}, "open_tracking": {"enable", "substitution_tag"}, "subscription_tracking": {"enable", "text", "html", "substitution_tag"}, "ganalytics": {"enable", "utm_source", "utm_medium", "utm_term", "utm_content", "utm_campaign"}}[k]
			if keys != nil {
				object(m[k], "tracking_settings."+k, keys...)
			}
		}
	}
	if v, ok := body["asm"]; ok {
		object(v, "asm", "group_id", "groups_to_display")
	}
	return errs
}
