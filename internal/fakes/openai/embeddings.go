package openai

import (
	"fmt"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/llm"
)

var Dimensions = map[string]int{"text-embedding-3-small": 1536, "text-embedding-3-large": 3072, "text-embedding-ada-002": 1536}

const maxModerated = 10_000

func inputs(v any, tokens bool) ([]string, *apiError) {
	bad := invalid("input", "'$.input' is invalid. Please check the API reference: https://platform.openai.com/docs/api-reference.")
	switch in := v.(type) {
	case nil:
		return nil, invalid("input", "Missing required parameter: 'input'.")
	case string:
		return []string{in}, nil
	case []any:
		if len(in) == 0 {
			return nil, bad
		}
		if _, isNum := in[0].(interface{ Int64() (int64, error) }); isNum && tokens {
			return []string{fmt.Sprint(in...)}, nil
		}
		var out []string
		for _, x := range in {
			switch e := x.(type) {
			case string:
				out = append(out, e)
			case []any:
				if !tokens {
					return nil, bad
				}
				out = append(out, fmt.Sprint(e...))
			case map[string]any:
				if tokens || e["type"] != "text" {
					return nil, unsupported("input", "moderating input of type '%v' (images are out of scope)", e["type"])
				}
				t, _ := e["text"].(string)
				out = append(out, t)
			default:
				return nil, bad
			}
		}
		return out, nil
	}
	return nil, bad
}

func (f *Fake) embeddings(x *exchange, m object) {
	if e := checkKeys(m, []string{"model", "input", "dimensions", "encoding_format", "user"}, nil); e != nil {
		x.fail(e)
		return
	}
	model, e := str(m, "model", "model")
	if e == nil && model == "" {
		e = invalid(nil, "you must provide a model parameter")
	}
	if e != nil {
		x.fail(e)
		return
	}
	texts, e := inputs(m["input"], true)
	if e != nil {
		x.fail(e)
		return
	}
	for _, t := range texts {
		if t == "" {
			x.fail(invalid("input", "'$.input' is invalid. Please check the API reference: https://platform.openai.com/docs/api-reference."))
			return
		}
	}
	dims := 1536
	if d, ok := Dimensions[model]; ok {
		dims = d
	}
	if d, has, e := integer(m, "dimensions", "dimensions"); e != nil {
		x.fail(e)
		return
	} else if has {
		if d < 1 {
			x.fail(invalid("dimensions", "Invalid 'dimensions': integer below minimum value. Expected a value >= 1, but got %d instead.", d))
			return
		}
		dims = d
	}
	if err := llm.CheckEmbeddings(texts, dims); err != nil {
		x.fail(unsupported("input", "%s", err))
		return
	}
	encoding, e := str(m, "encoding_format", "encoding_format")
	if e != nil {
		x.fail(e)
		return
	}
	if encoding == "" {
		encoding = "float"
	}
	if encoding != "float" && encoding != "base64" {
		x.fail(invalid("encoding_format", "Invalid value: '%s'. Supported values are: 'float' and 'base64'.", encoding))
		return
	}
	req := &llm.Request{Endpoint: "embeddings", Model: model, Inputs: texts}
	if rule := f.policy.Match(req); rule != nil && rule.Response.Error != nil {
		x.fail(ruleError(rule.Response.Error))
		return
	}
	data, digests := []any{}, []any{}
	tokens := 0
	for i, t := range texts {
		v := llm.Embedding(model, t, dims)
		var emb any = v
		if encoding == "base64" {
			emb = llm.Base64Floats(v)
		}
		data = append(data, object{"object": "embedding", "index": i, "embedding": emb})
		digests = append(digests, object{"object": "embedding", "index": i, "embedding": llm.VectorDigest(v)})
		tokens += llm.Tokens(t)
	}
	usage := object{"prompt_tokens": tokens, "total_tokens": tokens}
	x.json(200, object{"object": "list", "data": data, "model": model, "usage": usage})
	x.record(object{"object": "list", "data": digests, "model": model, "usage": usage})
}

func (f *Fake) moderations(x *exchange, m object) {
	if e := checkKeys(m, []string{"model", "input"}, nil); e != nil {
		x.fail(e)
		return
	}
	model, e := str(m, "model", "model")
	if e != nil {
		x.fail(e)
		return
	}
	if model == "" {
		model = "omni-moderation-latest"
	}
	texts, e := inputs(m["input"], false)
	if e != nil {
		x.fail(e)
		return
	}
	if len(texts) > maxModerated {
		x.fail(unsupported("input", "more than %d inputs in one request", maxModerated))
		return
	}
	results := []any{}
	for _, t := range texts {
		flagged := map[string]bool{}
		if rule := f.policy.Match(&llm.Request{Endpoint: "moderations", Model: model, Inputs: []string{t}}); rule != nil {
			if rule.Response.Error != nil {
				x.fail(ruleError(rule.Response.Error))
				return
			}
			for _, c := range rule.Response.Flagged {
				flagged[c] = true
			}
		}
		categories, scores, applied := object{}, object{}, object{}
		for _, c := range llm.ModerationCategories {
			categories[c] = flagged[c]
			scores[c] = 0.0
			if flagged[c] {
				scores[c] = 0.99
			}
			applied[c] = []any{"text"}
		}
		results = append(results, object{"flagged": len(flagged) > 0, "categories": categories, "category_scores": scores, "category_applied_input_types": applied})
	}
	x.json(200, object{"id": f.next("modr-"), "model": model, "results": results})
}
