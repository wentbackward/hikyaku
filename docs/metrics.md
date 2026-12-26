# Metrics reference

All metrics are exported via OpenTelemetry with a Prometheus exporter. Default endpoint: `http://localhost:9091/metrics`.

| Metric | Type | Labels | Description |
|---|---|---|---|
| `llm_request_duration_seconds` | Histogram | `backend`, `model`, `status` | End-to-end request duration |
| `llm_time_to_first_token_seconds` | Histogram | `backend`, `model` | Time from request start to first streamed content token |
| `llm_prompt_tokens_total` | Counter | `backend`, `model` | Cumulative prompt/input tokens (a streamed Anthropic response adds its final, cumulative `input_tokens`; see [Token counters](#token-counters)) |
| `llm_completion_tokens_total` | Counter | `backend`, `model` | Cumulative completion/output tokens |
| `llm_active_requests` | Gauge | `backend`, `model` | Requests currently in flight |
| `llm_requests_total` | Counter | `backend`, `model`, `status` | Total requests by backend, model, and HTTP status |
| `llm_generation_tokens_per_second` | Gauge | `backend`, `model` | Output token generation speed for the last completed request |
| `llm_think_content_ratio` | Histogram | `backend`, `model` | Fraction of response that is thinking/reasoning vs content |
| `llm_prompt_tokens_per_request` | Histogram | `backend`, `model` | Prompt token count per request |
| `hikyaku_active_requests` | Gauge | — | Total requests in flight across all backends |
| `hikyaku_affinity_cache_entries` | Gauge | — | Number of cached affinity pins |
| `hikyaku_request_body_bytes_buffered` | Gauge | — | Bytes held in proxy buffers awaiting responses |
| `hikyaku_stream_ratio` | Histogram | `route`, `backend`, `channel` | Stream loop detection: deflate ratio of each measured output window |
| `hikyaku_stream_loop_trips_total` | Counter | `route`, `backend`, `channel`, `mode` | Stream loop detection trips |
| `hikyaku_response_too_large_total` | Counter | `backend`, `model`, `limit` | Upstream responses refused or cut off at a [decoded response cap](security.md#response-size-caps); `limit` is `body` (`server.max_response_body_mb`) or `line` (`server.max_response_line_mb`) |
| `hikyaku_zero_content_blocked_total` | Counter | `route` | Large requests stopped by [zero-content detection](configuration.md#request-defenders) because their last user message is empty |
| `hikyaku_panics_recovered_total` | Counter | `where` | Panics the proxy recovered from, by the piece of work they ended ([values](security.md#faults-in-the-proxy)). Any increase is a bug to report |

`model` is the real model; for a [family of models](configuration.md#families-of-models) it is the pattern, such as `claude-*`, and for a request without a route
(`passthrough_unrouted`) it is `(unrouted)`. A name that a caller chooses is never a
label; usage events have it.

## Token counters

`llm_prompt_tokens_total`, `llm_completion_tokens_total` and
`llm_prompt_tokens_per_request` carry the provider's own counts, taken from the
response (or, for streams, from the final usage-bearing event or object):

| Backend type | Prompt / input | Completion / output |
|---|---|---|
| `openai` | `usage.prompt_tokens` | `usage.completion_tokens` |
| `anthropic` | `usage.input_tokens` | `usage.output_tokens` |
| `ollama` | `prompt_eval_count` | `eval_count` (chat, generate and embed lanes) |

The prompt-cache classes are deliberately **not** exported to Prometheus:
`llm_prompt_tokens_total` keeps its documented meaning (the provider's own
prompt field, as in the table) rather than silently changing to a figure
that mixes differently-priced classes. That field means different things
per lane: Anthropic's `input_tokens` **excludes** prompt-cache traffic,
while OpenAI-lane `prompt_tokens` (OpenAI, Moonshot) **includes** it.

The per-class figures are delivered per request to an embedder through the
`WithUsageObserver` seam, where they can be priced and aggregated per
principal. There every lane means the same thing, so total input is
`PromptTokens + CacheReadTokens + CacheWriteTokens`:

| `UsageEvent` field | `anthropic` | `openai` | `ollama` |
|---|---|---|---|
| `PromptTokens` (uncached input) | `input_tokens` | `prompt_tokens` minus both cache classes (never below 0) | `prompt_eval_count` |
| `CacheReadTokens` | `cache_read_input_tokens` | `prompt_tokens_details.cached_tokens`; when that key is absent or null, top-level `cached_tokens` (Moonshot) | 0 |
| `CacheWriteTokens` (every cache lifetime) | `cache_creation_input_tokens` | `prompt_tokens_details.cache_write_tokens` (Moonshot) | 0 |
| `CacheWrite5mTokens` (informational, already inside `CacheWriteTokens`) | `cache_creation.ephemeral_5m_input_tokens` | `Msh-Usage-Cache-Write-Tokens-5m` response header (Moonshot) | 0 |
| `CacheWrite1hTokens` (informational, already inside `CacheWriteTokens`) | `cache_creation.ephemeral_1h_input_tokens` | `Msh-Usage-Cache-Write-Tokens-1h` response header (Moonshot) | 0 |
| `CompletionTokens` | `output_tokens` | `completion_tokens` | `eval_count` |
| `ReasoningTokens` (informational, already inside `CompletionTokens`) | 0 | `completion_tokens_details.reasoning_tokens` | 0 |
| `WebSearchRequests` (server-side web search calls, billed per call) | `server_tool_use.web_search_requests` | 0 | 0 |

The two cache-write tiers split `CacheWriteTokens` by cache lifetime, which
providers price differently; do not add them to it. Their sum never exceeds
`CacheWriteTokens`: a reported split that would, or one with no total to
split, is dropped (both 0). A remainder is cache write whose lifetime the
provider did not report. A tier header counts only when it is a plain
decimal integer within int64 (repeated values must agree; they are never
summed).

Streamed Anthropic responses carry the input classes in `message_start` and
again, **cumulatively**, in `message_delta`. The final `message_delta` can
report more input than `message_start` (a turn with server-side tools, such
as web search) or divide the same prompt differently: some
Anthropic-compatible providers count the whole prompt as `input_tokens` in
`message_start` and move the cached part to `cache_read_input_tokens` at the
end. So core meters the last reported value of each input class (input,
cache read, cache write), higher or lower, as Anthropic's SDKs do: a class a
usage object reports replaces the earlier value, `0` included, and a class
it omits (or sends as `null`) keeps it. A usage object with no positive
input class is a placeholder and changes none of them. `output_tokens`
(from the `message_delta` events) and the web search count are plain
running counters, so their largest value is final. The cache-write split
stays within its total: a total reported with a positive `cache_creation`
split replaces both; otherwise the earlier split is kept, unless the total
fell below it (then it is dropped).
`llm_prompt_tokens_total` gets the same final `input_tokens`. A stream cut
before `message_stop` (client disconnect, upstream error, loop abort, or an
upstream that just stops) reports the usage it carried so far, so
`message_start`'s input is never lost; its `EndReason` says the counts may
be partial. The OpenAI lane likewise reports a usage chunk that arrived
before the cut.

Streamed OpenAI-lane responses carry these in the final usage chunk
(`"choices": []`), which core requests with `stream_options.include_usage`.
When a chunk (or a non-streamed response) has no top-level `usage`, core
reads `choices[0].usage` instead, where Moonshot's older streams put the
final usage on the `finish_reason` chunk. Usage reported in both places is
counted once.

Counts are read from the plain response body on every lane, whatever
`Accept-Encoding` the client sent: the proxy asks the upstream for an
uncompressed answer, and a compressed answer is decoded first or refused
with a 502, never passed on uncounted (see
[response encoding](security.md#response-encoding)).

## Per-request usage events

An embedder registered with `WithUsageObserver` receives one `UsageEvent`
per request. Besides the token classes it carries `EndReason`, because a
streamed response's `Status` is 200 however it ended and a stream cut off
before its final usage chunk has partial or zero counts (core never
estimates them):

| `EndReason` | Meaning |
|---|---|
| `complete` | The upstream response was read to its end (every non-streamed response that was forwarded) |
| `client_disconnect` | The client went away before the stream ended |
| `upstream_error` | Reading the upstream stream failed (reset, truncated body, idle timeout, a [panic](security.md#faults-in-the-proxy) while it was read or parsed) |
| `stream_loop_abort` | Stream loop detection ended the stream; `LoopChannel` is `reasoning` or `content` |
| `response_too_large` | The response went over a [decoded response cap](security.md#response-size-caps). Refused with a `502` (no stream asked for, or a declared length over the cap): no token counts. Cut off mid-stream: the counts it carried so far |

`Streamed` is the form of the answer, which is what the counts are read by. A
provider can answer in the other form than it was asked for. The start of the body
decides, whatever its `Content-Type` says. For Ollama, one object in one line can be
either. It counts as a stream if one was asked for, or if it is labeled as one
(`application/x-ndjson`).

`AnsweredModel` is the model the upstream names in its answer, streamed or
not, on every lane; empty when it names none. It is the provider's text, cut to
256 bytes (`hikyaku.MaxAnsweredModelBytes`), and may differ from the model that
was asked for. Core uses it in no log line, metric or label: check it against a
list of known names before you do.

An observer that panics does not cause unmetered responses to be served: a
non-streamed response is withheld and answered with a `502`. A stream has
already been passed on when its event fires, so there the loss is logged and
counted in `hikyaku_panics_recovered_total{where="usage_observer"}`.

## Stream loop detection

Recorded only for streamed responses on routes where
`defenders.stream_loop_detection` is enabled
([configuration](configuration.md#stream-loop-detection)).

- `hikyaku_stream_ratio` — one observation per measured window (warmup
  windows excluded): `len(deflate(window)) / len(window)`. Lower is more
  repetitive. This is the calibration data for the thresholds: watch it
  per route and channel in shadow mode before enabling `abort`.
- `hikyaku_stream_loop_trips_total` — one per trip (at most one per
  channel per choice per stream). `mode` is `abort` (the stream was
  ended and the upstream request closed) or `shadow` (logged only).

No metric carries response text.

## Labels

- **`backend`** — the backend ID from config (e.g. `my-vllm`, `anthropic`)
- **`model`** — the real model name sent upstream (e.g. `Qwen/Qwen3.5-9B`), the
  pattern of a family, or `(unrouted)`
- **`status`** — HTTP status code or `error` for upstream failures (the 502 path: no response was sent, or a non-streamed body could not be read). A streamed response keeps the `200` it started with however it ended: a stream that failed mid-way, was cut off at a cap or lost its client is counted in `llm_requests_total` and `llm_request_duration_seconds` under `status="200"`. Its end reason is the `UsageEvent`'s `EndReason` and the `end=` field of its level-1 request log line; whether it counted against the backend is in [Health signals](configuration.md#health-signals).
- **`route`** — the route's `virtual_model` (never an alias); `(unrouted)`
  for passthrough requests
- **`channel`** — `reasoning` or `content`
- **`mode`** — `abort` or `shadow`

## Histogram buckets

| Metric | Buckets |
|---|---|
| `llm_request_duration_seconds` | 0.5, 1, 2, 5, 10, 30, 60, 120, 300 |
| `llm_time_to_first_token_seconds` | 0.5, 1, 2, 5, 10, 20, 30, 45, 60, 90, 120, 180, 300 |
| `llm_think_content_ratio` | 0.0 – 1.0 in 0.1 increments |
| `llm_prompt_tokens_per_request` | 128, 256, 512, 1K, 2K, 4K, 8K, 16K, 32K, 64K, 128K |
| `hikyaku_stream_ratio` | 0.10 – 0.70 in 0.05 increments |

## Grafana

Add a Prometheus data source pointing at `http://hikyaku:9091` (or wherever your metrics endpoint is). All metrics use the `llm_` prefix for easy discovery.
