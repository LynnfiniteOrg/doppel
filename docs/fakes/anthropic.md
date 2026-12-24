# Fake Anthropic API

| | |
|---|---|
| Config | `fakes.anthropic`: optional `rules` and `models` (ids for `GET /v1/models`). `{}` runs defaults. |
| Variables | `DOPPEL_FAKE_ANTHROPIC_URL` (base URL), `DOPPEL_FAKE_ANTHROPIC_API_KEY` (any non-empty key works). |
| Real hosts | `api.anthropic.com` over HTTPS ([real host names](../config.md#real-host-names)). `"real_hosts": false` disables it. |
| Recordings | Service `anthropic`. Address `doppel-fake-anthropic`. Streams record as assembled message. |
| State | `fakes/anthropic.json`: counters and rule hit counts. |
| Diff | `calls` (`service: "anthropic"`, `kind: "request"`, `method`, `path`, e.g. `/v1/messages`). |

`"fakes": {"anthropic": {}}` runs an offline fake of Anthropic's Messages, token counting, and Models APIs. Any non-empty `model` string is accepted. For recorded real model output, use [generic HTTP record/replay](http.md).

Stock SDKs reach `https://api.anthropic.com` unmodified. To configure explicitly (`"real_hosts": false` or clients [routing can't reach](../config.md#what-routing-cant-reach)):

```json
"env": {
  "ANTHROPIC_BASE_URL": "${DOPPEL_FAKE_ANTHROPIC_URL}",
  "ANTHROPIC_API_KEY": "${DOPPEL_FAKE_ANTHROPIC_API_KEY}"
}
```

Requests require `x-api-key` or `Authorization: Bearer <key>` (`401 authentication_error` stray otherwise) and `anthropic-version` (`400 invalid_request_error` if missing). `anthropic-beta` values are ignored except `thinking-binding-controls-2026-08-01` (required for `thinking.block_binding`).

## API versions

| Request content | `2023-06-01` (and unrecognized versions) | `2026-10-21` |
|---|---|---|
| `temperature`, `top_p`, `top_k` on Messages | Accepted (`temperature` in `0`–`1`). | `400` if present, even at defaults. |
| Direct `document` in assistant message | Unsupported-content `400`. | Version validation `400` listing locations. |
| Non-empty `citations` on user text | Accepted on supported text blocks. | `400` (including in `search_result`/`tool_result`). |

Content checks also apply to `count_tokens`; nested `document`s bypass the version check, though non-text blocks still fail unsupported-content validation on both versions.

## Defaults and rules

Synthesis and token counts follow the [OpenAI fake defaults](openai.md#defaults): plain requests return `doppel reply <hash> to "<last user message>"` (or `... after <tool> returned "<result>"`); `output_config.format` (or `output_format`) `json_schema` returns a schema-valid JSON text block; `tool_choice` `{"type": "any"}` (first tool) or `{"type": "tool", "name": "..."}` emits `tool_use` with synthesized `input` (`auto`/`none` emit text); `max_tokens` (`stop_reason: "max_tokens"`) and `stop_sequences` (`stop_reason: "stop_sequence"`) truncate text. `count_tokens` returns the exact `input_tokens`.

**Strict schemas:** `output_config.format`, `output_format` and tools with `strict: true` take only the [schemas Claude's API supports](https://platform.claude.com/docs/en/build-with-claude/structured-outputs/schema-rules). Others return `400 invalid_request_error`, before any rule is tried, with the place, the reason and the page with the rule. Refused: objects without `additionalProperties: false`, recursion through `$defs` or `definitions`, `oneOf`, `not`, `anyOf` beside keywords such as `type`, conflicting `allOf`, number limits (`minimum`, ...), array limits other than `minItems` `0` or `1`, unlisted formats, lookarounds, backreferences and `\b` in `pattern`, and more than 256 strict tools. Models after Claude 5.5 also refuse keywords that aren't JSON Schema (`nullable`, `x-order`). Claude 5.5 and earlier allow at most 20 strict tools, 24 optional parameters and 16 parameters with union types. The age comes from the model's name; other names get neither set. Definitions that nothing refers to, `count_tokens` and tools without `strict` aren't checked.

[Rules](openai.md#rules) work the same way (`endpoint`: `"messages"` or omitted), matching `model`, `user`, `system` (`system` param + mid-conversation `system` messages), `tool`, and `tool_result`, answering `text` (and/or `tool_calls` -> `tool_use`), `json`, `refusal` (`stop_reason: "refusal"`, `stop_details`), `error` (`rate_limit_error` 429, `overloaded_error` 529, `api_error` 5xx), `stop`, or `file`, with `times`:

```json
"fakes": {"anthropic": {"rules": [
  {"match": {"tool_result": {"name": "find_flights"}}, "response": {"file": "llm/itinerary.json"}},
  {"match": {"tool": "find_flights", "user": "fly"}, "response": {"text": "Let me look.", "tool_calls": [{"name": "find_flights", "arguments": {"to": "LIS"}}]}},
  {"match": {"user": "overloaded"}, "times": 1, "response": {"error": {"status": 529}}}
]}}
```

`thinking` (`adaptive`, `enabled` with `budget_tokens` >= 1024 and < `max_tokens`, `disabled`, `between_tools`) and `output_config.effort` are accepted and answered **without thinking blocks**; incoming `thinking`/`redacted_thinking` blocks are ignored.

## Endpoints and errors

| Endpoint | Behavior |
|---|---|
| `POST /v1/messages` | `model`, `max_tokens` (>= 1), `messages` (`user`, `assistant`, `system`), `system`, custom `tools` (`input_schema`, name `^[a-zA-Z0-9_-]{1,128}$`), `tool_choice`, `stop_sequences`, `thinking`, `output_config` (`effort`, `format`, `task_budget`), `output_format`, `metadata`. SSE streams `message_start`, `content_block_start`/`delta`/`stop`, `ping`, `message_delta`, `message_stop`. |
| `POST /v1/messages/count_tokens` | Returns `{"input_tokens": n}` for `model`, `messages`, `system`, `tools`, `tool_choice`, `thinking`, `output_config`, `output_format`, `cache_control`, `speed`. |
| `GET /v1/models`, `/v1/models/{model_id}` | Lists `models` (or defaults `claude-fable-5-2`, `claude-opus-5-5`, `claude-sonnet-5-5`, `claude-haiku-5-5`, `claude-opus-5`, `claude-sonnet-5`, `claude-haiku-4-5`) with `limit`/`after_id`/`before_id`, and returns any model id (`created_at` from doppel's clock). |

- **Ignored:** `service_tier`, `cache_control`, `inference_geo`, `speed`, `fallbacks`, `fallback_credit_token`, `diagnostics`, `metadata` (cache usage fields are `0`).
- **Shape rules (`400`):** `tool_use` only in `assistant`, `tool_result` only in `user` before other content and answering all `tool_use` IDs from the immediately preceding message; consecutive same-role messages allowed.
- **Errors (`{"type": "error", "error": {"type", "message"}, "request_id"}` + `request-id` header):** Unknown fields, bad types, missing required headers/fields, non-text blocks, server/Anthropic tools, `container`, `mcp_servers`, `context_management`, `compaction`, and `thread` return `400`. Unknown routes (batches, files, skills, `/v1/complete`, Managed Agents, Admin API) return `404 not_found_error`.

## Determinism and limits

- **Size limits:** The same as in the [OpenAI fake](openai.md#determinism-and-limits), for schemas in `output_config.format` and tools, request bodies (`413 request_too_large`) and numbers.
- IDs (`msg_doppel...`, `toolu_doppel...`, `request-id: req_doppel...`) use state counters; `created_at`, `date` schema values, and `Date` headers use doppel's clock (`DOPPEL_CLOCK`, or stepping clock with [`clock_step`](../config.md#a-clock-that-steps)).
- **Approximated or left out:** Synthetic replies only; no thinking blocks emitted; approximate token counts (0 cache tokens); assistant prefills generate a fresh reply; model-specific capability rules and absent `tool_choice` tool names are not enforced; streams record as assembled JSON; batches, files, citations, server tools, MCP, Managed Agents, compaction/context editing, and threads are out of scope.
