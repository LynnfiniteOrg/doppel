# Fake OpenAI API

| | |
|---|---|
| Config | `fakes.openai`: optional `rules` and `models` (ids for `GET /v1/models`). `{}` runs defaults. |
| Variables | `DOPPEL_FAKE_OPENAI_URL` (base URL ending in `/v1`), `DOPPEL_FAKE_OPENAI_API_KEY` (any non-empty Bearer key works). |
| Real hosts | `api.openai.com` over HTTPS ([real host names](../config.md#real-host-names)). `"real_hosts": false` disables it. |
| Recordings | Service `openai`. Address `doppel-fake-openai`. Streams record assembled; embeddings record size/SHA-256 digests. |
| State | `fakes/openai.json`: counters, rule hit counts, stored Responses API conversations. |
| Diff | `calls` (`service: "openai"`, `kind: "request"`, `method`, `path`, e.g. `/v1/chat/completions`). |

`"fakes": {"openai": {}}` runs an offline fake of OpenAI's Chat Completions, Responses, Embeddings, Moderations, and Models APIs (and compatible OpenAI-shaped providers). Any non-empty `model` string is accepted. For recorded real model output, use [generic HTTP record/replay](http.md).

Stock SDKs reach `https://api.openai.com` unmodified. To configure explicitly (`"real_hosts": false` or clients [routing can't reach](../config.md#what-routing-cant-reach)):

```json
"env": {
  "OPENAI_BASE_URL": "${DOPPEL_FAKE_OPENAI_URL}",
  "OPENAI_API_KEY": "${DOPPEL_FAKE_OPENAI_API_KEY}"
}
```

Requests require `Authorization: Bearer <key>` (`401` stray otherwise). `OpenAI-Organization`, `OpenAI-Project`, and `OpenAI-Beta` are ignored.

## Defaults

Without a matching rule, requests return deterministic synthetic answers:
- **Text:** `doppel reply <hash> to "<last user message clipped to 60 chars>"`, or `doppel reply <hash> after <tool> returned "<result>"`. The 8-hex SHA-256 hash covers model, system prompt, conversation, and choice index `n`.
- **Structured output:** `response_format` (Chat) or `text.format` (Responses) `json_schema` synthesizes a minimal schema-valid value (`$ref`, `$defs`, `allOf`/`anyOf`/`oneOf`, `enum`, `const`, `pattern`, `format` including `date` from doppel's clock and `email`, length/item/numeric bounds); unsupported keywords or unsatisfiable schemas return `400`. A type that refers to itself ends as soon as it repeats: from there, a field that may be `null` is `null`. `json_object` returns `{}`.
- **Strict schemas:** With `strict: true` in `response_format`, `text.format` or a function tool, a schema outside OpenAI's [supported subset](https://developers.openai.com/api/docs/guides/structured-outputs#supported-schemas) returns `400`, before any rule is tried. The `code` is `invalid_json_schema` in Responses, `invalid_function_parameters` for Chat tools and `null` for `response_format`. The message names the place, the reason and where the rule comes from: OpenAI's guide or its [linter](https://github.com/openai/openai-python/blob/main/examples/check_job_inputs.py). Refused: a root that isn't an object, `additionalProperties` other than `false`, a property missing from `required`, `allOf`, `oneOf`, `not`, `if`, `dependentRequired`, `dependentSchemas`, formats outside the list, `uniqueItems`, an array without `items`, an object without `properties`, a schema without a type, a `$ref` beside other keywords or to a missing definition, and schemas over the size limits. Length, number and item limits are refused for `ft:` models only. Without `strict`, none of this is checked.
- **Tools:** `tool_choice` `"required"` (first tool) or named function synthesizes schema-valid arguments; `auto`/`none` return text unless matched by a rule.
- **Limits:** `max_tokens`/`max_completion_tokens` (Chat) and `max_output_tokens` (Responses) truncate text (`finish_reason: "length"` / `status: "incomplete"`); `stop` cuts before the first match (`finish_reason: "stop"`), dropping tool calls.
- **Embeddings:** Deterministic normalized word-sum unit vectors (`3072` dims for `text-embedding-3-large`, `1536` otherwise, or `dimensions`) as `float` or `base64`.
- **Moderations:** Unflagged, all `category_scores` `0`.
- **Token usage:** `ceil(runes / 4)` per text/schema plus 3 per message and 3 per request.

## Rules

First matching rule wins (`match` conditions AND together):

| `match` | Matches when |
|---|---|
| `endpoint` | `chat.completions`, `responses`, `embeddings`, or `moderations` (omitted = Chat and Responses only). |
| `model` | Glob on `model` (e.g. `gpt-4o*`). |
| `user` | Case-insensitive substring in last user message (or any input for embeddings/moderations). |
| `system` | Case-insensitive substring in system/developer messages and `instructions`. |
| `tool` | Named tool is offered in `tools`. |
| `tool_result` | Last message is a tool result: `{}`, `{"name": "..."}`, or `{"contains": "..."}`. |

`response` specifies one of:
- `{"text": "..."}` (optional `tool_calls` and `stop`)
- `{"json": ...}` (raw JSON content, not schema-checked; optional `stop`)
- `{"tool_calls": [{"name": "...", "arguments": {...}}]}` (`arguments` synthesized if omitted)
- `{"refusal": "..."}` (Chat `message.refusal` or Responses `refusal` part)
- `{"error": {"status": 429, "type": "...", "code": "...", "message": "...", "retry_after": 1}}` (`Retry-After` if set)
- `{"flagged": ["harassment"]}` (for `moderations`; scores `0.99`)
- `{"file": "responses/essay.md"}` (relative to config dir; `.json` loads full response object, else `text`; fingerprinted into snapshots and read from `--code` checkouts)

`"stop"` accepts `"length"` or `"content_filter"` on `text`/`json`. `"times": n` caps matches in state.

```json
"fakes": {"openai": {"rules": [
  {"match": {"tool_result": {"name": "lookup_order"}}, "response": {"file": "llm/order-answer.md"}},
  {"match": {"tool": "lookup_order", "user": "order"}, "response": {"tool_calls": [{"name": "lookup_order", "arguments": {"order_id": "A-1001"}}]}},
  {"match": {"user": "flaky"}, "times": 2, "response": {"error": {"status": 503}}}
]}}
```

## Endpoints and validation

| Endpoint | Behavior |
|---|---|
| `POST /v1/chat/completions` | `messages` (`system`, `developer`, `user`, `assistant`, `tool`), function `tools`, `tool_choice`, `parallel_tool_calls`, `response_format`, `n` (1–128), `stop` (max 4), `max_tokens`/`max_completion_tokens` (>= 1). SSE streams `chat.completion.chunk` + optional `stream_options.include_usage` + `[DONE]`. |
| `POST /v1/responses` | `input` (string or `message`/`function_call`/`function_call_output`/`reasoning` items), `instructions`, function `tools`, `tool_choice`, `text.format`, `max_output_tokens` (>= 16), `previous_response_id` (`store: false` skips persistence). Streams typed SSE events with `sequence_number`. |
| `GET /v1/responses/{id}` | Returns stored response. |
| `POST /v1/embeddings` | String, string array, or token arrays; `dimensions` (>= 1), `encoding_format` (`float`/`base64`), `user`. |
| `POST /v1/moderations` | String, string array, or text content parts; `model` defaults to `omni-moderation-latest`. |
| `GET /v1/models`, `/v1/models/{id}` | Lists `models` (or built-in defaults) and returns any model id. |

- **Accepted and ignored:** `temperature`, `top_p`, penalties, `seed`, `user`, `logit_bias`, `top_logprobs`, `metadata`, `store` (chat), `service_tier`, `reasoning_effort`, `reasoning`, `verbosity`, `prompt_cache_*`, `access_programs`, `safety_identifier`, `truncation`, `include`, `max_tool_calls`.
- **Enforced shape rules (`400`):** Chat `tool` messages must answer preceding `tool_calls` (`tool_call_id`); Responses `function_call_output` requires a matching prior/stored `call_id`; `json_object` requires `"json"` in context; `stream_options` requires `stream: true`.
- **Errors (`{"error": {"message", "type", "param", "code"}}`):** Unknown params, bad types, or invalid bounds return `400`. Image/audio/file content parts, `audio`, `prediction`, legacy `functions`/`function_call`, `web_search_options`, `moderation`, `logprobs: true`, built-in Responses tools, `background`, `conversation`, `prompt`, `context_management`, and `image` return `400 unsupported_value`. Unimplemented APIs (images, audio, files, uploads, batches, assistants, threads, vector stores, fine-tuning, realtime, legacy completions, evals, containers, conversations, videos) return `404`.

## Determinism and limits

- **Size limits:** For one request doppel makes at most 1,000,000 bytes of schema values, over all choices and tool calls, and spends at most 2,000,000 steps on its schemas. Beyond that it returns `400` (e.g. `minItems: 1000000000`); a rule with a `json` response or tool-call `arguments` avoids both. Embeddings: at most 6,291,456 numbers (2,048 inputs of 3,072 dimensions) and 300,000 words at 3,072 dimensions, more at fewer. Moderations: 10,000 inputs. Request bodies over 16 MB or with more than 1,000,000 JSON values return `413`. A number too large for a 64-bit float (`1e400`) returns `400`.
- IDs (`chatcmpl-doppel...`, `call_doppel...`, `resp_doppel...`, `msg_doppel...`, `fc_doppel...`, `modr-doppel...`, `X-Request-Id: req_doppel...`) use state counters; `created`, `created_at`, `date` schema values, and `Date` headers use doppel's clock (`DOPPEL_CLOCK`, or stepping clock with [`clock_step`](../config.md#a-clock-that-steps)).
- **Approximated or left out:** Synthetic text; no logprobs, annotations, or audio; `reasoning_tokens`/`cached_tokens` are 0; approximate token counts; model-specific parameter/context limits and absent `tool_choice` tool names are not enforced; streams record as assembled JSON.
