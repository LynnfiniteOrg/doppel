package llm

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

type Config struct {
	Rules  []Rule   `json:"rules,omitempty"`
	Models []string `json:"models,omitempty"`

	dir string
}

type Rule struct {
	Match    Match    `json:"match"`
	Response Response `json:"response"`
	Times    int      `json:"times,omitempty"`
}

type Match struct {
	Endpoint   string           `json:"endpoint,omitempty"`
	Model      string           `json:"model,omitempty"`
	User       string           `json:"user,omitempty"`
	System     string           `json:"system,omitempty"`
	Tool       string           `json:"tool,omitempty"`
	ToolResult *ToolResultMatch `json:"tool_result,omitempty"`
}

type ToolResultMatch struct {
	Name     string `json:"name,omitempty"`
	Contains string `json:"contains,omitempty"`
}

type Response struct {
	Text      *string         `json:"text,omitempty"`
	JSON      json.RawMessage `json:"json,omitempty"`
	ToolCalls []RuleToolCall  `json:"tool_calls,omitempty"`
	Refusal   *string         `json:"refusal,omitempty"`
	Error     *RuleError      `json:"error,omitempty"`
	Flagged   []string        `json:"flagged,omitempty"`
	Stop      string          `json:"stop,omitempty"`
	File      string          `json:"file,omitempty"`
}

type RuleToolCall struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

type RuleError struct {
	Status     int    `json:"status"`
	Type       string `json:"type,omitempty"`
	Code       string `json:"code,omitempty"`
	Message    string `json:"message,omitempty"`
	RetryAfter *int   `json:"retry_after,omitempty"`
}

func (c *Config) SetDir(dir string) { c.dir = dir }

var ModerationCategories = []string{
	"harassment", "harassment/threatening", "hate", "hate/threatening", "illicit", "illicit/violent",
	"self-harm", "self-harm/intent", "self-harm/instructions", "sexual", "sexual/minors", "violence", "violence/graphic",
}

func (c *Config) Check(name string, endpoints []string) error {
	for i := range c.Rules {
		key := fmt.Sprintf("fakes.%s.rules[%d]", name, i)
		r := &c.Rules[i]
		if err := r.Response.load(key+".response", c.dir); err != nil {
			return err
		}
		m := r.Match
		if m.Endpoint != "" && !slices.Contains(endpoints, m.Endpoint) {
			return fmt.Errorf("%s.match.endpoint %q is not supported (%s)", key, m.Endpoint, strings.Join(endpoints, ", "))
		}
		if m.Model != "" {
			if _, err := path.Match(m.Model, ""); err != nil {
				return fmt.Errorf("%s.match.model %q is not a valid glob", key, m.Model)
			}
		}
		if r.Times < 0 {
			return fmt.Errorf("%s.times must not be negative", key)
		}
		if err := r.Response.check(key+".response", m.Endpoint); err != nil {
			return err
		}
	}
	for i, m := range c.Models {
		if strings.TrimSpace(m) == "" {
			return fmt.Errorf("fakes.%s.models[%d] must not be empty", name, i)
		}
	}
	return nil
}

func (r *Response) load(key, dir string) error {
	if r.File == "" {
		return nil
	}
	file := r.File
	if filepath.IsAbs(file) || strings.HasPrefix(file, "/") || !filepath.IsLocal(filepath.FromSlash(file)) {
		return fmt.Errorf("%s.file %q must be a relative path inside the config's directory", key, file)
	}
	if dir == "" {
		return fmt.Errorf("%s.file %q: the config's directory is unknown", key, file)
	}
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(file)))
	if err != nil {
		return fmt.Errorf("%s.file %q: %w", key, file, unwrapPath(err))
	}
	if strings.HasSuffix(strings.ToLower(file), ".json") {
		if r.Text != nil || r.JSON != nil || r.ToolCalls != nil || r.Refusal != nil || r.Error != nil || r.Flagged != nil || r.Stop != "" {
			return fmt.Errorf("%s.file %q holds the whole response; give no other keys with it", key, file)
		}
		var loaded Response
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&loaded); err != nil {
			return fmt.Errorf("%s.file %q: %w", key, file, err)
		}
		if loaded.File != "" {
			return fmt.Errorf("%s.file %q: a response file must not name another file", key, file)
		}
		*r = loaded
		return nil
	}
	if r.Text != nil || r.JSON != nil || r.Refusal != nil || r.Error != nil || r.Flagged != nil {
		return fmt.Errorf("%s.file %q is the response's text; give no text, json, refusal, error or flagged with it", key, file)
	}
	text := string(b)
	r.Text, r.File = &text, ""
	return nil
}

func unwrapPath(err error) error {
	if pe, ok := err.(*os.PathError); ok {
		return pe.Err
	}
	return err
}

func (r *Response) check(key, endpoint string) error {
	kinds := 0
	for _, set := range []bool{r.Text != nil || len(r.ToolCalls) > 0, r.JSON != nil, r.Refusal != nil, r.Error != nil, r.Flagged != nil} {
		if set {
			kinds++
		}
	}
	if kinds != 1 {
		return fmt.Errorf("%s needs exactly one of text (with or without tool_calls), json, refusal, error, flagged", key)
	}
	if r.JSON != nil {
		var v any
		if err := decodeJSON(r.JSON, &v); err != nil {
			return fmt.Errorf("%s.json: %w", key, err)
		}
		r.JSON, _ = json.Marshal(v)
	}
	for i, tc := range r.ToolCalls {
		if tc.Name == "" {
			return fmt.Errorf("%s.tool_calls[%d].name is required", key, i)
		}
		if tc.Arguments != nil {
			var v any
			if err := decodeJSON(tc.Arguments, &v); err != nil {
				return fmt.Errorf("%s.tool_calls[%d].arguments: %w", key, i, err)
			}
			if _, ok := v.(map[string]any); !ok {
				return fmt.Errorf("%s.tool_calls[%d].arguments must be an object", key, i)
			}
			r.ToolCalls[i].Arguments, _ = json.Marshal(v)
		}
	}
	if r.Stop != "" && r.Stop != "length" && r.Stop != "content_filter" {
		return fmt.Errorf("%s.stop %q is not supported (length, content_filter)", key, r.Stop)
	}
	if r.Stop != "" && r.Text == nil && r.JSON == nil {
		return fmt.Errorf("%s.stop goes with a text or json response", key)
	}
	if e := r.Error; e != nil {
		if e.Status < 400 || e.Status > 599 {
			return fmt.Errorf("%s.error.status %d must be an HTTP error status (400-599)", key, e.Status)
		}
		if e.RetryAfter != nil && *e.RetryAfter < 0 {
			return fmt.Errorf("%s.error.retry_after must not be negative", key)
		}
	}
	for _, cat := range r.Flagged {
		if !slices.Contains(ModerationCategories, cat) {
			return fmt.Errorf("%s.flagged %q is not a moderation category (%s)", key, cat, strings.Join(ModerationCategories, ", "))
		}
	}
	switch {
	case r.Flagged != nil && endpoint != "moderations":
		return fmt.Errorf("%s.flagged needs match.endpoint \"moderations\"", key)
	case (endpoint == "embeddings" || endpoint == "moderations") && r.Error == nil && r.Flagged == nil:
		return fmt.Errorf("%s: a rule for %s answers with error%s", key, endpoint, map[bool]string{true: " or flagged"}[endpoint == "moderations"])
	}
	return nil
}

func decodeJSON(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	return dec.Decode(v)
}

func ruleKey(r Rule) string {
	b, _ := json.Marshal(r)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}
