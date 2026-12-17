package postmark

import (
	"encoding/json"
	"fmt"
	"sort"
)

func validateShapes(m map[string]any) *apiError {
	for _, field := range []string{"Headers", "Attachments"} {
		v, present := m[field]
		if !present || v == nil {
			continue
		}
		list, ok := v.([]any)
		if !ok {
			return invalid(field + " must be a list.")
		}
		for _, v := range list {
			item, ok := v.(map[string]any)
			if !ok {
				return invalid(field + " entries must be objects.")
			}
			known := map[string]bool{"Name": true, "Value": true}
			if field == "Attachments" {
				known = map[string]bool{"Name": true, "Content": true, "ContentType": true, "ContentID": true, "ContentLength": true, "Disposition": true}
			}
			if e := unknown(item, known); e != nil {
				e.msg = field + ": " + e.msg
				return e
			}
			for _, k := range sortedKeys(item) {
				v := item[k]
				switch {
				case v == nil && k != "Name":
				case k == "ContentLength":
					if _, ok := v.(json.Number); !ok {
						return invalid(fmt.Sprintf("%s.%s must be a number.", field, k))
					}
				case k == "Disposition":
					if v != "inline" && v != "attachment" {
						return invalid(fmt.Sprintf("%s.Disposition must be inline or attachment, not %v.", field, v))
					}
				default:
					if _, ok := v.(string); !ok {
						return invalid(fmt.Sprintf("%s.%s must be a string.", field, k))
					}
				}
			}
		}
	}
	if md, ok := m["Metadata"].(map[string]any); ok {
		for _, v := range md {
			if _, ok := v.(string); !ok {
				return invalid("Metadata must be an object of string values.")
			}
		}
	}
	for _, k := range []string{"TrackOpens", "InlineCss"} {
		if v, ok := m[k]; ok && v != nil {
			if _, ok := v.(bool); !ok {
				return invalid(k + " must be a boolean.")
			}
		}
	}
	return nil
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
