package llm

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"path"
	"strings"
	"time"
	"unicode/utf8"
)

type Request struct {
	Endpoint  string
	Model     string
	System    string
	Messages  []Message
	Tools     []Tool
	Choice    Choice
	Format    Format
	MaxTokens int
	Stop      []string
	Inputs    []string

	budget budget
	seed   hash.Hash // of everything a default reply depends on but the choice
	reply  string    // the rest of that reply
}

type Message struct {
	Role       string      `json:"role"`
	Text       string      `json:"text,omitempty"`
	ToolCalls  []ToolCall  `json:"tool_calls,omitempty"`
	ToolResult *ToolResult `json:"tool_result,omitempty"`
}

type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ToolResult struct {
	CallID  string `json:"call_id"`
	Name    string `json:"name,omitempty"`
	Content string `json:"content"`
}

type Tool struct {
	Name   string
	Schema any
}

type Choice struct {
	Mode string
	Name string
}

type Format struct {
	Kind   string
	Schema any
}

const (
	StopEnd           = "end"
	StopLength        = "length"
	StopSequence      = "stop_sequence"
	StopToolCalls     = "tool_calls"
	StopContentFilter = "content_filter"
	StopRefusal       = "refusal"
)

type Answer struct {
	Text         string
	HasText      bool
	JSON         bool
	ToolCalls    []Call
	Refusal      string
	Stop         string
	StopSequence string
	Error        *RuleError
	Flagged      []string
	OutputTokens int
}

type Call struct {
	Name      string
	Arguments string
}

type Policy struct {
	Rules []Rule
	Hits  map[string]int
	Clock func() time.Time
}

func (p *Policy) Match(req *Request) *Rule {
	for i := range p.Rules {
		r := &p.Rules[i]
		if !matches(r.Match, req) {
			continue
		}
		key := ruleKey(*r)
		if r.Times > 0 && p.Hits[key] >= r.Times {
			continue
		}
		if r.Times > 0 {
			if p.Hits == nil {
				p.Hits = map[string]int{}
			}
			p.Hits[key]++
		}
		return r
	}
	return nil
}

func matches(m Match, req *Request) bool {
	switch {
	case m.Endpoint == "" && (req.Endpoint == "embeddings" || req.Endpoint == "moderations"):
		return false
	case m.Endpoint != "" && m.Endpoint != req.Endpoint:
		return false
	}
	if m.Model != "" {
		if ok, _ := path.Match(m.Model, req.Model); !ok {
			return false
		}
	}
	if m.User != "" {
		texts := req.Inputs
		if req.Endpoint != "embeddings" && req.Endpoint != "moderations" {
			texts = []string{req.LastUserText()}
		}
		found := false
		for _, t := range texts {
			found = found || containsFold(t, m.User)
		}
		if !found {
			return false
		}
	}
	if m.System != "" && !containsFold(req.System, m.System) {
		return false
	}
	if m.Tool != "" {
		found := false
		for _, t := range req.Tools {
			found = found || t.Name == m.Tool
		}
		if !found {
			return false
		}
	}
	if tr := m.ToolResult; tr != nil {
		last := req.LastToolResult()
		if last == nil || (tr.Name != "" && last.Name != tr.Name) || (tr.Contains != "" && !containsFold(last.Content, tr.Contains)) {
			return false
		}
	}
	return true
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

func (r *Request) LastUserText() string {
	for i := len(r.Messages) - 1; i >= 0; i-- {
		if m := r.Messages[i]; m.Role == "user" && m.Text != "" {
			return m.Text
		}
	}
	return ""
}

func (r *Request) LastToolResult() *ToolResult {
	if n := len(r.Messages); n > 0 && r.Messages[n-1].Role == "tool" {
		return r.Messages[n-1].ToolResult
	}
	return nil
}

func (r *Request) ResolveToolNames() {
	names := map[string]string{}
	for i := range r.Messages {
		m := &r.Messages[i]
		for _, c := range m.ToolCalls {
			names[c.ID] = c.Name
		}
		if m.ToolResult != nil && m.ToolResult.Name == "" {
			m.ToolResult.Name = names[m.ToolResult.CallID]
		}
	}
}

func (r *Request) tool(name string) *Tool {
	for i := range r.Tools {
		if r.Tools[i].Name == name {
			return &r.Tools[i]
		}
	}
	return nil
}

type SynthesisError struct {
	Msg   string
	Tools bool
}

func (e *SynthesisError) Error() string { return e.Msg }

func (p *Policy) Respond(req *Request, rule *Rule, choice int) (Answer, error) {
	var a Answer
	if rule != nil {
		r := rule.Response
		switch {
		case r.Error != nil:
			a.Error = r.Error
			return a, nil
		case r.Flagged != nil:
			a.Flagged = r.Flagged
			return a, nil
		case r.Refusal != nil:
			a.Refusal, a.Stop = *r.Refusal, StopRefusal
			a.OutputTokens = Tokens(a.Refusal)
			return a, nil
		case r.JSON != nil:
			a.Text, a.HasText, a.JSON = string(r.JSON), true, true
		default:
			if r.Text != nil {
				a.Text, a.HasText = *r.Text, true
			}
			for _, tc := range r.ToolCalls {
				args := string(tc.Arguments)
				if tc.Arguments == nil {
					var err error
					if args, err = p.arguments(req, tc.Name); err != nil {
						return a, err
					}
				}
				a.ToolCalls = append(a.ToolCalls, Call{Name: tc.Name, Arguments: args})
			}
		}
		p.finish(req, &a, r.Stop)
		return a, nil
	}

	switch {
	case req.Choice.Mode == "tool" || (req.Choice.Mode == "required" && len(req.Tools) > 0):
		name := req.Choice.Name
		if req.Choice.Mode == "required" {
			name = req.Tools[0].Name
		}
		args, err := p.arguments(req, name)
		if err != nil {
			return a, err
		}
		a.ToolCalls = []Call{{Name: name, Arguments: args}}
	case req.Format.Kind == "json_schema":
		v, err := synthesize(req.Format.Schema, p.Clock(), &req.budget)
		if err != nil {
			return a, &SynthesisError{Msg: "doppel's fake can't synthesize a value for this response format's schema: " + err.Error() + "; add a rule with a json response"}
		}
		b, _ := json.Marshal(v)
		a.Text, a.HasText, a.JSON = string(b), true, true
	case req.Format.Kind == "json_object":
		a.Text, a.HasText, a.JSON = "{}", true, true
	default:
		a.Text, a.HasText = DefaultText(req, choice), true
	}
	p.finish(req, &a, "")
	return a, nil
}

func (p *Policy) arguments(req *Request, name string) (string, error) {
	var schema any = map[string]any{"type": "object"}
	if t := req.tool(name); t != nil && t.Schema != nil {
		schema = t.Schema
	}
	v, err := synthesize(schema, p.Clock(), &req.budget)
	if err != nil {
		return "", &SynthesisError{Msg: fmt.Sprintf("doppel's fake can't synthesize arguments for tool %q: %s; add a rule with a tool call and its arguments", name, err), Tools: true}
	}
	b, _ := json.Marshal(v)
	return string(b), nil
}

func (p *Policy) finish(req *Request, a *Answer, forced string) {
	a.Stop = StopEnd
	if len(a.ToolCalls) > 0 {
		a.Stop = StopToolCalls
	}
	if a.HasText {
		cut := -1
		for _, s := range req.Stop {
			if i := strings.Index(a.Text, s); s != "" && i >= 0 && (cut < 0 || i < cut) {
				cut, a.StopSequence = i, s
			}
		}
		if cut >= 0 {
			a.Text, a.Stop, a.ToolCalls = a.Text[:cut], StopSequence, nil
		}
		if req.MaxTokens > 0 && Tokens(a.Text) > req.MaxTokens {
			a.Text, a.Stop, a.StopSequence, a.ToolCalls = TruncateTokens(a.Text, req.MaxTokens), StopLength, "", nil
		}
	}
	if forced != "" {
		a.Stop = forced
	}
	a.OutputTokens = Tokens(a.Text)
	for _, c := range a.ToolCalls {
		a.OutputTokens += Tokens(c.Name) + Tokens(c.Arguments)
	}
	if a.OutputTokens == 0 {
		a.OutputTokens = 1
	}
}

func DefaultText(req *Request, choice int) string {
	if choice == 0 || req.seed == nil {
		b, _ := json.Marshal([]any{req.Model, req.System, req.Messages})
		req.seed = sha256.New()
		req.seed.Write(b[:len(b)-1])
		req.reply = replyTo(req)
	}
	h, _ := req.seed.(hash.Cloner).Clone()
	fmt.Fprintf(h, ",%d]\n", choice)
	return "doppel reply " + hex.EncodeToString(h.Sum(nil))[:8] + req.reply
}

func replyTo(req *Request) string {
	if tr := req.LastToolResult(); tr != nil {
		name := tr.Name
		if name == "" {
			name = "the tool"
		}
		return fmt.Sprintf(" after %s returned %q", name, Clip(tr.Content, 60))
	}
	if t := req.LastUserText(); t != "" {
		return fmt.Sprintf(" to %q", Clip(t, 60))
	}
	return ""
}

func Clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "..."
}

func Tokens(s string) int { return (utf8.RuneCountInString(s) + 3) / 4 }

func TruncateTokens(s string, n int) string {
	r := []rune(s)
	if len(r) > 4*n {
		r = r[:4*n]
	}
	return string(r)
}

func InputTokens(req *Request) int {
	n := 3 + Tokens(req.System)
	for _, m := range req.Messages {
		n += 3 + Tokens(m.Text)
		for _, c := range m.ToolCalls {
			n += Tokens(c.Name) + Tokens(c.Arguments)
		}
		if m.ToolResult != nil {
			n += Tokens(m.ToolResult.Content)
		}
	}
	for _, t := range req.Tools {
		b, _ := json.Marshal(t.Schema)
		n += Tokens(t.Name) + Tokens(string(b))
	}
	if req.Format.Schema != nil {
		b, _ := json.Marshal(req.Format.Schema)
		n += Tokens(string(b))
	}
	for _, in := range req.Inputs {
		n += Tokens(in)
	}
	return n
}
