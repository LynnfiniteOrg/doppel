package diff

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"strings"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/credential"
)

const (
	fieldTextLimit  = 1 << 20
	keepValuesLimit = 1 << 10
)

type Omitted struct {
	A OmittedValue `json:"a"`
	B OmittedValue `json:"b"`
}

type OmittedValue struct {
	Bytes  int    `json:"bytes"`
	SHA256 string `json:"sha256"`
}

func omittedValue(s string) OmittedValue {
	h := sha256.New()
	_, _ = io.WriteString(h, s)
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return OmittedValue{Bytes: len(s), SHA256: hex.EncodeToString(sum[:])}
}

func (v OmittedValue) marker() string {
	return credential.LeftOut(v.Bytes, v.SHA256)
}

func isTextValue(s string) bool {
	return len(s) <= fieldTextLimit && utf8.ValidString(s) && strings.IndexByte(s, 0) < 0
}

func withText(f Field) Field {
	as, aok := f.A.(string)
	bs, bok := f.B.(string)
	if !aok || !bok || as == bs || !(strings.Contains(as, "\n") || strings.Contains(bs, "\n")) || !isTextValue(as) || !isTextValue(bs) {
		return f
	}
	f.Text = unified("a/"+f.Path, "b/"+f.Path, as, bs)
	if max(len(as), len(bs)) > keepValuesLimit {
		f.Omitted = &Omitted{A: omittedValue(as), B: omittedValue(bs)}
		f.A, f.B = nil, nil
	}
	return f
}

func omissions(fields []Field, side string) map[string]string {
	var out map[string]string
	for _, f := range fields {
		if f.Omitted == nil {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		v := f.Omitted.A
		if side == "b" {
			v = f.Omitted.B
		}
		out[f.Path] = v.marker()
	}
	return out
}

func omitLeaves(v any, prefix string, omit map[string]string) any {
	if len(omit) == 0 {
		return v
	}
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, child := range v {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			if prefix == "" && k == "path" {
				out[k] = child
				continue
			}
			out[k] = omitLeaves(child, p, omit)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, child := range v {
			out[i] = omitLeaves(child, fmt.Sprintf("%s[%d]", prefix, i), omit)
		}
		return out
	case string:
		if m, ok := omit[prefix]; ok && v != noiseValue {
			return m
		}
	}
	return v
}

func omitItem(v map[string]any, fields []Field, side string) map[string]any {
	omit := omissions(fields, side)
	if len(omit) == 0 {
		return v
	}
	return omitLeaves(v, "", omit).(map[string]any)
}

func omitRow(v *ChangeView, fields []Field, side string) *ChangeView {
	omit := omissions(fields, side)
	if v == nil || len(omit) == 0 {
		return v
	}
	out := *v
	if v.Row != nil {
		top := "after"
		if v.Kind == "delete" {
			top = "before"
		}
		out.Row = omitLeaves(map[string]any{top: map[string]any(v.Row)}, "", omit).(map[string]any)[top].(map[string]any)
	}
	if v.Columns != nil {
		out.Columns = maps.Clone(v.Columns)
		for col, ft := range v.Columns {
			to := omitLeaves(map[string]any{"after": map[string]any{col: ft.To}}, "", omit).(map[string]any)["after"].(map[string]any)[col]
			if canonical(to) == canonical(ft.To) {
				continue
			}
			ft.To = to
			if s, ok := ft.From.(string); ok && len(s) > keepValuesLimit {
				ft.From = omittedValue(s).marker()
			}
			out.Columns[col] = ft
		}
	}
	return &out
}

func (f Field) WithMarkers() any {
	if f.Omitted != nil {
		f.A, f.B, f.Omitted = f.Omitted.A.marker(), f.Omitted.B.marker(), nil
	}
	return f
}

type fieldJSON struct {
	Path string `json:"path"`
	A    any    `json:"a"`
	B    any    `json:"b"`
	Text string `json:"text,omitempty"`
}

type omittedFieldJSON struct {
	Path    string   `json:"path"`
	Text    string   `json:"text,omitempty"`
	Omitted *Omitted `json:"omitted"`
}

func (f Field) MarshalJSON() ([]byte, error) {
	if f.Omitted != nil {
		return marshal(omittedFieldJSON{f.Path, f.Text, f.Omitted})
	}
	return marshal(fieldJSON{f.Path, f.A, f.B, f.Text})
}

func (f *Field) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if raw == nil {
		return fmt.Errorf("a field must be an object")
	}
	if err := checkFieldKeys(raw); err != nil {
		return err
	}
	decode := func(key string, out any) error {
		d := json.NewDecoder(bytes.NewReader(raw[key]))
		d.UseNumber()
		d.DisallowUnknownFields()
		if err := d.Decode(out); err != nil {
			return fmt.Errorf("field %s: %w", key, err)
		}
		return nil
	}
	*f = Field{}
	if err := decode("path", &f.Path); err != nil {
		return err
	}
	if _, ok := raw["text"]; ok {
		if err := decode("text", &f.Text); err != nil {
			return err
		}
	}
	if _, ok := raw["omitted"]; ok {
		f.Omitted = &Omitted{}
		return decode("omitted", f.Omitted)
	}
	if err := decode("a", &f.A); err != nil {
		return err
	}
	return decode("b", &f.B)
}

func checkFieldKeys[V any](m map[string]V) error {
	if err := onlyKeys(m, "path", "a", "b", "text", "omitted"); err != nil {
		return err
	}
	has := func(k string) bool { _, ok := m[k]; return ok }
	switch {
	case !has("path"):
		return fmt.Errorf("a field needs path")
	case has("omitted") && (has("a") || has("b") || !has("text")):
		return fmt.Errorf("a field that leaves its values out has path, text and omitted, and no a or b")
	case !has("omitted") && (!has("a") || !has("b")):
		return fmt.Errorf("a field needs a and b, or text and omitted")
	}
	return nil
}
