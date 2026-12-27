# Configuration

All configuration lives in a single YAML file (default: `config.yaml`). Secrets use `${ENV_VAR}` syntax and are resolved at startup from the environment.

Every setting with its type, default, limits and reload behaviour is in the
[configuration reference](configuration-reference.md), which is generated from
the code.

A setting that does not exist (a misspelled one, for example) has no effect. The
proxy names every such setting with its line in one warning at startup and on
each reload: `settings that do not exist are ignored: server.prot (line 3)`. A
name that is not close to a setting's is shown as its length only, because it
could be a misplaced secret. Only the first YAML document of the file is read;
the proxy warns about anything after it. Inside `stream_loop_detection` an unknown setting is an
error.

### Strict mode

Set the environment variable `CONFIG_STRICT=true` to refuse what is otherwise a
warning, at startup and on each reload:

- a setting that does not exist, and anything after the first YAML document;
- a backend `id` that is used more than once (routes and groups reach only the last one);
- the name of a group or route that does not exist, in a backend's `group`, or in
  a route's `backend_group` or `auto_route`;
- an `auto_route` that leads to a route with an `auto_route` of its own.

Later versions will refuse the last three without strict mode too.

A value that is no boolean stops the start. For an embedding program there is
[an option](#embedding-the-schema-and-strict-settings).

## Server

```yaml
server:
  host: "0.0.0.0"
  port: 4000
  api_key: "${PROXY_API_KEY}"   # clients must send: Authorization: Bearer <key>
  passthrough_unrouted: false    # reject unknown models with 404 (default)
  # max_response_body_mb: 256    # cap on one upstream response, decoded bytes (MiB)
  # max_response_line_mb: 16     # cap on one line of a streamed response (MiB)
  tls:
    cert: ""                     # path to TLS certificate
    key:  ""                     # path to TLS private key
  # min_tls_version: "1.3"       # "1.2" or "1.3"; default 1.2, in the hardened build 1.3
  transport:
    max_idle_conns: 100          # total idle connections across all backends (default: 100)
    max_idle_conns_per_host: 20  # idle connections per backend (default: 20)
    idle_conn_timeout: 120       # seconds before idle connections are closed (default: 120)
```

- **`port`** — TCP port of the gateway. Default: 4000, used when the key is absent or has no value (`port:`, `port: ~`, or an unquoted `${VAR}` that is unset or empty; a quoted `"${VAR}"` that is unset is an empty string, which is a parse error). An explicit `0` binds a free port the kernel picks; the proxy logs the bound address (`listening on 0.0.0.0:41234 ...`). Meant for tests and supervisors that read the log; a deployment behind a Service or a firewall keeps a fixed port.
- **`passthrough_unrouted`** — when `false` (default), requests for unknown model names are rejected with a 404 that lists available virtual models. When `true`, unknown models are forwarded to the default backend as-is (see `default:` on backends below).
- **`min_tls_version`** — minimum TLS version for both inbound (client→proxy) and outbound (proxy→backend) connections. `"1.2"` or `"1.3"`, never below. The default is 1.2 in the default build and 1.3 in the hardened build. The log at the start names the version in force. `http://` backends are unaffected (no TLS handshake).
- **`max_response_body_mb`** — the most one upstream response may carry, in MiB of decoded bytes (after a `gzip` or `deflate` body is decoded). Over it, a non-streamed response (or one whose `Content-Length` is over it) is a `502`, and a stream is cut off at the cap. Default 256; `0` means the default; otherwise 1 to 4096.
- **`max_response_line_mb`** — the longest line of a streamed response (an SSE line or an Ollama NDJSON object), in MiB. A longer line cuts the stream off. Default 16, or the body cap when that is smaller; `0` means the default; otherwise 1 to `max_response_body_mb`. How both defaults were chosen, and what the client sees: [response size caps](security.md#response-size-caps).
- **`allow_plaintext`** (not shown) — permits starting without `server.tls` on a trusted network. Ignored by the hardened build, which always requires TLS.
- **`transport.max_idle_conns`** — total number of idle (keep-alive) connections across all backends. Default: 100.
- **`transport.max_idle_conns_per_host`** — idle connections retained per backend host. Increase this if you have few backends with high concurrency. Default: 20.
- **`transport.idle_conn_timeout`** — seconds an idle connection sits unused before being closed. Default: 120.

### TLS with Tailscale

If you're running on a Tailscale network, provision a cert for your node:

```bash
tailscale cert spark-01.your-tailnet.ts.net
```

Then in config:

```yaml
server:
  api_key: "${PROXY_API_KEY}"
  tls:
    cert: /certs/spark-01.your-tailnet.ts.net.crt
    key:  /certs/spark-01.your-tailnet.ts.net.key
```

Clients connect to `https://spark-01.your-tailnet.ts.net:4000/v1`.

> **Running the hardened image?** The cert is mandatory there, and the non-root container UID can't read a root-owned `0600` key by default — plus certs expire ~90 days. See [TLS with Tailscale](security.md#tls-with-tailscale) in the security doc for the ownership fix and renewal note.

## Backends

Each backend is an upstream LLM provider. The `type` determines auth header format and stream parsing — `openai` for OpenAI-compatible APIs, `anthropic` for Anthropic's Messages API, `ollama` for Ollama's native `/api/*` endpoints.

**Important:** The proxy does not translate between protocols. Three isolated lanes:

- OpenAI format (`/v1/chat/completions`, `/v1/completions`, `/v1/embeddings`) → `openai` backends
- Anthropic format (`/v1/messages`) → `anthropic` backends
- Ollama native (`/api/chat`, `/api/generate`, `/api/embed`, `/api/embeddings`, `/api/tags`) → `ollama` backends

Most clients (OpenWebUI, Continue, Cline, etc.) speak OpenAI format; Claude Code speaks Anthropic; tools that expect Ollama's native protocol speak Ollama.

```yaml
backends:
  - id: my-vllm
    type: openai
    base_url: "http://gpu-server:8000"
    api_key: "${VLLM_API_KEY}"
    timeout_seconds: 300          # idle timeout — cancel if no bytes for this long

  - id: anthropic
    type: anthropic
    base_url: "https://api.anthropic.com"
    api_key: "${ANTHROPIC_API_KEY}"
    skip_probe: true              # cloud APIs don't expose /v1/models

  - id: ollama
    type: ollama
    base_url: "http://localhost:11434"
    timeout_seconds: 300
```

You can also use map syntax, where the key becomes the `id`:

```yaml
backends:
  my-vllm:
    type: openai
    base_url: "http://gpu-server:8000"
    api_key: "${VLLM_API_KEY}"
    timeout_seconds: 300

  anthropic:
    type: anthropic
    base_url: "https://api.anthropic.com"
    api_key: "${ANTHROPIC_API_KEY}"
    skip_probe: true

  ollama:
    type: ollama
    base_url: "http://localhost:11434"
    timeout_seconds: 300
```

Both formats produce identical results. If you specify an explicit `id` inside the map value, it takes precedence over the map key. The `id` and `type` fields are still required in both cases.

- **`type`** — `openai`, `anthropic`, or `ollama`. Determines auth header format, stream parsing, and `enable_thinking` translation. Must match the protocol the client speaks: OpenAI format (`/v1/chat/completions`, `/v1/completions`, `/v1/embeddings`) routes to `openai` backends; Anthropic format (`/v1/messages`) routes to `anthropic` backends; Ollama-native format (`/api/chat`, `/api/generate`, `/api/embed`, `/api/embeddings`, `/api/tags`) routes to `ollama` backends.
- **`base_url`** — the full base URL for the backend. Include any version or path segments (e.g. `https://api.openai.com/v1/`, `https://api.novita.ai/openai/v1/`, `http://gpu-server:8000/v1/`, `https://token-plan.maas.aliyuncs.com/compatible-mode/v1/`).
- **`url_join`** — `openai` (default) or `rfc3986`. Controls how the request path is combined with `base_url`. See [URL composition](#url-composition) below.
- **`api_key`** — static key or OAuth token. Sent to the backend using the auth header format determined by `auth_type`. If empty, the backend receives no credential header, unless it sets `forward_caller_authorization` ([security](security.md#upstream-credentials)).
- **`forward_caller_authorization`** — `true` sends the caller's own `Authorization: Bearer` header to this backend, for clients that sign in to the provider themselves. `anthropic` backends only. Default: `false`. See [Forwarding the caller's own login](#forwarding-the-callers-own-login).
- **`auth_type`** — `bearer` or `x-api-key`. Controls which HTTP header carries the API key. Default: `bearer` for `openai` backends, `x-api-key` for `anthropic` backends. Override to `bearer` when using OAuth tokens with Anthropic.
- **`timeout_seconds`** — idle timeout per request, after the response header arrives. If no body bytes flow for this duration, the request is cancelled. It does not bound the wait for the response header: the proxy has no timeout of its own there (see [Health signals](#health-signals)). Default: 300.
- **`max_concurrency`** — maximum number of in-flight requests to this backend. When the limit is reached, new requests queue until a slot opens or the client disconnects. `0` (default) means unlimited.
- **`finish_abandoned_seconds`**, **`finish_abandoned_stream_seconds`** — how long an answer is read on after its caller left. Defaults: 300 and 2. See [When a caller leaves](#when-a-caller-leaves).
- **`skip_probe`** — skip the startup `/models` health check. Set `true` for cloud APIs.
- **`default`** — marks this backend as the fallback target for `passthrough_unrouted` requests.
- **`ports`** — expand a single backend definition into one backend per port. Use `{port}` as a placeholder in `id` and `base_url`. Accepts a single integer, a YAML list, or a `"lo-hi"` range string (inclusive). All other fields are copied to each expanded backend.

```yaml
  # Generates backends vllm-4000, vllm-4001, vllm-4002
  - id: vllm-{port}
    type: openai
    base_url: "http://127.0.0.1:{port}"
    ports: "4000-4002"
    # also: ports: 4000           # single port
    # also: ports: [4000, 4005]   # explicit list
```

### When a caller leaves

Providers report the tokens of an answer at its end. If the proxy closed the request
as soon as its caller leaves, the answer would be paid for and not counted, and a
caller who leaves just before the end of a stream would have the text for nothing. So
the proxy reads the answer on, without the caller:

```yaml
backends:
  - id: local-gpu
    type: openai
    base_url: "http://gpu-server:8000/v1/"
    finish_abandoned_seconds: 0          # default 300
    finish_abandoned_stream_seconds: 0   # default 2
```

- `finish_abandoned_seconds` is for an answer in one piece. The caller of one has seen
  nothing of it yet, and its usage cannot be told before the end.
- `finish_abandoned_stream_seconds` is for a stream. It is short because people leave
  streams all the time, and the rest would be generated for nobody. It is enough when
  the answer was about over.
- `0` closes the request to the backend at once. Choose it for a GPU of your own that
  should stop generating the moment nobody listens.

What is not read to its end is
[estimated](metrics.md#usage-of-an-answer-that-is-not-read-to-its-end) in the usage
event.

A request that is read on stays in memory, and keeps its slot of `max_concurrency`,
because the backend is still working on it. So that callers who leave cannot take a backend away from the
others, at most half of `max_concurrency` (rounded down: none for 1) is read on per
backend, and at most 64 requests in the whole process. Past that, the one whose caller
left first is cut off. A shutdown cuts off all of them.

### URL composition

The proxy combines `base_url` with the request path to produce the upstream URL. The L1 request log line (`[req]`) shows the final URL it sent, so misconfiguration is visible without changing log levels:

```
[req] [abc1234] POST /v1/chat/completions model=qwen→qwen-max backend=qwen \
  url=https://host/compatible-mode/v1/chat/completions status=200 dur=0.821s
```

Two composition modes, set per-backend via `url_join`:

#### `openai` (default)

Append-style join, the same convention the OpenAI / Anthropic SDKs use. The lane prefix (`/v1` for openai/anthropic, `/api` for ollama) is only stripped from the incoming path when `base_url` already provides it — so duplicated prefixes collapse cleanly, and bare base URLs still work.

| `base_url` path | Incoming path | Upstream path |
|---|---|---|
| `""` (host only) | `/v1/chat/completions` | `/v1/chat/completions` |
| `/v1` | `/v1/chat/completions` | `/v1/chat/completions` |
| `/v1/` | `/v1/chat/completions` | `/v1/chat/completions` |
| `/compatible-mode/v1` | `/v1/chat/completions` | `/compatible-mode/v1/chat/completions` |
| `/proxy` | `/v1/chat/completions` | `/proxy/v1/chat/completions` |

This is required for providers like Aliyun's Qwen-compatible endpoint that nest the version segment under a longer base path. The pre-v0.4.1 RFC-style resolution would silently drop the `/compatible-mode` prefix on those, producing 404s.

#### `rfc3986`

Strict [RFC 3986 §5.2.2](https://www.rfc-editor.org/rfc/rfc3986#section-5.2.2) reference resolution. The incoming `/v1/...` path is absolute, so per the spec it replaces `base_url`'s path entirely. This was the pre-v0.4.1 behaviour, preserved as an escape hatch for backends where the operator wants exactly this — for example, when `base_url`'s path component is intentionally ignored.

```yaml
- id: legacy
  type: openai
  base_url: "https://host/ignored/prefix"
  url_join: rfc3986   # /v1/chat/completions → https://host/v1/chat/completions
```

Probe and health-check paths are always treated as absolute (they replace `base_url`'s path) regardless of `url_join`.

### Ollama backends

`type: ollama` routes the following endpoints to the backend unchanged:

| Path | Purpose |
|---|---|
| `/api/chat` | chat completion (streaming by default: an omitted `stream` field streams, as Ollama itself does; send `stream: false` for one JSON object) |
| `/api/generate` | prompt completion (streaming by default, likewise) |
| `/api/embed` | embeddings (newer path) |
| `/api/embeddings` | embeddings (legacy path) |
| `/api/tags` | model list, forwarded to the first `ollama` backend |

Example:

```yaml
backends:
  - id: ollama
    type: ollama
    base_url: "http://localhost:11434"
    timeout_seconds: 300

routes:
  - virtual_model: llama3
    backend: ollama
    real_model: "llama3:8b"
    defaults:
      temperature: 0.7     # lands at body.options.temperature
      num_ctx: 8192        # ditto
    clamp:
      temperature: 0.7     # caller cannot override
```

**Nested options.** Ollama expects sampling parameters under `"options"` in the request body — `{"model": "...", "options": {"temperature": 0.7}}`, not `{"temperature": 0.7}` at the top level. Routes' `defaults` and `clamp` are declared flat (as with `openai` / `anthropic`), and the proxy handles the flatten/re-nest transparently. Precedence is the same: `defaults < caller's options < clamp`.

**No translation.** The proxy does not reshape messages, and does not translate between Ollama's `/api/chat` and OpenAI's `/v1/chat/completions` — a client speaking Ollama native can only reach `ollama` backends, and vice versa. If you point an OpenAI-speaking client at a non-TLS Ollama endpoint, configure it against Ollama's own OpenAI-compat layer (`http://host:11434/v1`) as a `type: openai` backend, at the cost of Ollama's implicit re-interpretation of temperature and system prompt.

**Metrics.** Request count, duration, active-requests gauge, TTFT (first byte of the stream), token counts and generation speed are all recorded. Token counts come from Ollama's own `prompt_eval_count` / `eval_count` — read from the response object on non-streaming requests and from the final (`done: true`) object of the NDJSON stream on streaming ones — and feed the same `llm_prompt_tokens_total` / `llm_completion_tokens_total` counters as the other lanes. The stream is observed line by line, never buffered.

### Authentication

The default auth header format matches each provider's convention:

| Backend type | Default `auth_type` | Header sent |
|---|---|---|
| `openai` | `bearer` | `Authorization: Bearer <key>` |
| `anthropic` | `x-api-key` | `x-api-key: <key>` |
| `ollama` | `bearer` | `Authorization: Bearer <key>` (if `api_key` set; Ollama itself usually doesn't require auth) |

Override `auth_type` when the default doesn't match your provider's expectations:

```yaml
  - id: custom-provider
    type: openai
    base_url: "https://api.example.com"
    api_key: "${PROVIDER_KEY}"
    auth_type: x-api-key           # send key as x-api-key instead of Bearer
```

The caller's credential headers (`Authorization`, `X-Api-Key`, `Api-Key`, `X-Goog-Api-Key`, `Proxy-Authorization`, `Cookie`) are removed before forwarding; only the backend's `api_key` is sent. If `api_key` is empty, the backend receives no credential header. To send a static credential in another header, use a `headers` `add` rule. The one exception is the caller's `Authorization`, for a backend that asks for it (next section). See [security](security.md#upstream-credentials).

### Forwarding the caller's own login

A client can be signed in to the provider itself, for example Claude Code with a claude.ai subscription. It sends that login as `Authorization: Bearer`, and the provider needs it. A backend with `forward_caller_authorization: true` receives it, unchanged:

```yaml
server:
  # no api_key: the client's Authorization header is its provider login
backends:
  - id: claude-login
    type: anthropic
    base_url: "https://api.anthropic.com"
    forward_caller_authorization: true
    skip_probe: true               # the startup probe has no login to send
```

- **Only `Authorization` is sent.** The caller's other credential headers are removed as for every backend.
- **The backend selected for the request decides**, also in a group and for an unrouted model. A backend without the setting never receives the login.
- **A request without a login is refused.** It must carry exactly one non-empty `Authorization: Bearer` value, and must not name `Authorization` in its `Connection` header. Otherwise the proxy answers `401` with an Anthropic `authentication_error`, and the backend is not called.
- **The proxy does not authenticate these callers.** `server.api_key` uses the same header, so the two cannot be combined. Restrict who can reach the proxy: a loopback bind, a private network, or a program that embeds the proxy and authenticates callers in another way.
- **The proxy's own requests carry no caller's login.** The startup probe, health probes and alive checks go out without it, with only a user and password of the `base_url`, if it has them. A provider that answers them with `401` would be marked unhealthy, so in a group set `health_check.enabled: false`.
- **In a group, an answer to one person's login does not count against the backend.** A `401` or a `429`, for example, neither takes the backend from the others nor moves the session ([the caller's own errors](#health-signals)).

A configuration is refused, at load and on reload, when a backend with this setting:

- has a `type` other than `anthropic`;
- has an `api_key`, or `server.api_key` is set;
- has a `base_url` that is not `https://` (`http://` is accepted for `localhost` and loopback addresses only);
- has a `headers` rule that adds, removes or renames a [credential header](#outbound-header-manipulation), or is reached by a route (directly or through its group) with such a rule;
- is in a group whose `affinity.key` is a credential header: the balancer would keep the login in memory after the request.

When you move clients from `server.api_key` to their own login, a client that still sends the old proxy key sends it to the provider. Treat that key as disclosed and do not use it again.

## Routes

Routes map virtual model names to backends with optional parameter profiles. Omit routes entirely to run as a pure transparent proxy.

```yaml
routes:
  - virtual_model: my-fast
    backend: my-vllm
    real_model: "Qwen/Qwen3.5-9B"
    context_length: 131072        # shown in /v1/models; default: not shown
    defaults:
      temperature: 0.7
      max_tokens: 4096
      enable_thinking: true
    clamp:
      enable_thinking: true       # caller cannot override this
```

Like backends and groups, routes support map syntax where the key becomes the `virtual_model`:

```yaml
routes:
  my-fast:
    backend: my-vllm
    real_model: "Qwen/Qwen3.5-9B"
    defaults:
      temperature: 0.7

  my-coder:
    backend: my-vllm
    real_model: "Qwen/Qwen3.5-9B"
    defaults:
      temperature: 0.2
```

An explicit `virtual_model` inside the map value overrides the map key. Both formats can be used interchangeably.

### Aliases

A route may declare `alias` — additional names that resolve to the same route, with the same backend, parameter profile, and everything else:

```yaml
routes:
  my-model:
    backend: my-vllm
    real_model: "Qwen/Qwen3.5-9B"
    alias: [my-model-1, my-model-2, "lovely/my-lovely-model"]
    defaults:
      temperature: 1.0
```

`alias` takes a YAML list (`[a, b]` or one `- name` per line) or a single name. Aliases appear in `/v1/models` alongside the canonical name and must be unique across the whole config — an alias may not collide with any `virtual_model` or another route's alias. If the route has no `real_model`, a request via an alias sends the route's canonical `virtual_model` upstream (the upstream never sees the alias). Metrics, journal, and usage events record the name the caller actually used, as with `auto_route`.

### Families of models

A route can serve every model whose name has the same beginning, so that a new model of a provider needs no new route:

```yaml
routes:
  - virtual_model: "claude-*"
    backend: anthropic
    examples: [claude-opus-5-6, claude-haiku-5-5]   # optional: shown in /v1/models
    clamp:
      max_tokens: 32000
```

- The backend gets the model name that the caller sends, unchanged. So a family has no `real_model`, `alias` or `auto_route`. Everything else works as on any route, `backend_group` included.
- The `*` stands at the end, after at least one character, and for at least one character. A name longer than 256 bytes, or with a `*` in it, belongs to no family: without `passthrough_unrouted` the caller gets a 404 that says so. The pattern itself (`claude-*`) is refused with it too.
- A route with exactly the requested name or alias always wins. Between two families the longer beginning wins (`claude-opus-*` before `claude-*`). The order in the file does not matter.
- What no route and no family matches is an unknown model: refused, or sent to the default backend with `passthrough_unrouted`.
- `auto_route` can lead to a model of a family (`claude-haiku-5-5`), not to `claude-*` itself.
- `/v1/models` lists the `examples`, never the pattern. An example that another route serves is listed once, with that route's `context_length`.
- Usage events, the journal and captures have `claude-*` as the virtual model and the caller's name as the real model. Metrics have `claude-*` as `model`. The log shows the caller's name only when it is one of the `examples`, else its length.

Callers can use every model that the backend offers under this beginning, future ones included. List single models instead when that matters, for cost say.

### Virtual models

A virtual model is a named personality layered over a real model. Multiple virtual models can point to the same underlying model with different parameter profiles:

```yaml
routes:
  - virtual_model: my-creative
    backend: my-vllm
    real_model: "Qwen/Qwen3.5-9B"
    defaults:
      temperature: 0.9
      enable_thinking: false
      max_tokens: 8192

  - virtual_model: my-coder
    backend: my-vllm
    real_model: "Qwen/Qwen3.5-9B"    # same model, different behaviour
    defaults:
      temperature: 0.2
      enable_thinking: true
      max_tokens: 16384
    clamp:
      enable_thinking: true
```

Both appear in `/v1/models`. Switching models in your client UI changes behaviour instantly.

### Parameter merge order

Parameters are applied in three layers: `defaults < caller < clamp`.

1. **Defaults** — applied if the caller doesn't specify a value. `max_tokens` and `max_completion_tokens` count as one parameter, and a caller's `thinking` or `chat_template_kwargs.enable_thinking` counts as `enable_thinking`
2. **Caller** — values from the request body (every parameter)
3. **Clamp** — always wins; caller cannot override these

### Auto-routing

Route based on message content without the client choosing a model:

```yaml
  - virtual_model: my-auto
    auto_route:
      text: my-fast               # plain text messages
      vision: my-vision           # images, video, documents
```

The proxy inspects the messages of the whole conversation. If one holds an image, a video or a document (as a content part, inside a tool result, or in the `images` of an Ollama request), it routes to the vision target. Otherwise, text. A target may not have an `auto_route` itself: such requests fail.

### `enable_thinking` translation

The proxy translates `enable_thinking` and `thinking_budget` to the correct backend format:

| Backend type | Translation |
|---|---|
| `openai` (vLLM/Qwen) | `chat_template_kwargs.enable_thinking` |
| `anthropic` | `thinking.type: "enabled"` + `thinking.budget_tokens`, or `thinking.type: "adaptive"` ([below](#thinking_form-budget-or-adaptive)); for `false`, nothing |
| `ollama` | nothing, except for a `clamp` (below) |

A `clamp` of `enable_thinking` also holds against these other names: `thinking`, `chat_template_kwargs.enable_thinking` and, for Ollama, `think`. What contradicts the clamp is removed from the request. It does not cover any other parameter by which a model may think more or less, such as `reasoning_effort` or `chat_template_kwargs.thinking`: clamp or `inject` those yourself. For Ollama, `enable_thinking: false` sends `think: false`.

On an `anthropic` backend, `clamp: {enable_thinking: false}` means that the caller cannot turn thinking on. The model's own default then applies, and some models think by default. For a model that accepts it, turn thinking off with `clamp: {enable_thinking: false, thinking: {type: disabled}}`; other models answer that with a `400`. Claude Sonnet 5.5 takes `{type: between_tools}` instead.

#### `thinking_form`: budget or adaptive

Anthropic models take thinking in one of two forms, and most refuse the other with a `400`. The route says which one `enable_thinking: true` is sent in:

| `thinking_form` | Sent | For |
|---|---|---|
| `budget` (default) | `thinking: {type: enabled, budget_tokens: <thinking_budget>}` and `temperature: 1` | models up to Claude 4.5, such as Claude Haiku 4.5 |
| `adaptive` | `thinking: {type: adaptive}`, without `temperature`, `top_p` and `top_k` | Claude 4.6 and later |

As of December 2026, Claude Opus 4.6 and Sonnet 4.6 still take a budget, but Anthropic calls it deprecated; later models refuse it. See [Anthropic's documentation](https://platform.claude.com/docs/en/build-with-claude/adaptive-thinking) for the current list. The proxy does not guess the form from the model's name.

An adaptive model decides itself how much it thinks, so `thinking_budget` is not sent to it. Set the effort instead:

```yaml
  - virtual_model: "claude-*"
    backend: anthropic
    thinking_form: adaptive
    defaults:
      enable_thinking: true
    inject:
      output_config: {effort: high}

  - virtual_model: "claude-haiku-4-*"   # and each other model up to Claude 4.5, see below
    backend: anthropic
    defaults:
      enable_thinking: true
      thinking_budget: 4000        # optional; at least 1024, and less than max_tokens
```

Here `claude-*` sends the adaptive form to every model without a route of its own. Models up to Claude 4.5 refuse it, so each one that your callers use needs a route with the form `budget`, such as `"claude-opus-4-5-*"` and `"claude-sonnet-4-5-*"`. The `*` stands for at least one character: the names without a date, `claude-opus-4-5` and `claude-sonnet-4-5`, need routes too.

**Without a `thinking_budget`,** the form `budget` sends 8000 tokens, or less so that 1024 tokens of `max_tokens` are left for the answer. Anthropic takes no budget under 1024, so a request with a `max_tokens` under 2048 cannot think:

- When `enable_thinking: true` is only the route's default, the request is sent without thinking. Small requests, for a title say, still work.
- When the route clamps or injects it, or the caller asks for it, the answer is a `400` that says so.

A `thinking_budget` that is set is sent as it is.

**A caller's own `thinking`** is sent unchanged when the route has `enable_thinking` in its `defaults` or not at all. Against a clamp:

| `clamp` | Caller's `thinking` |
|---|---|
| `enable_thinking: false` | removed, in every form that turns thinking on |
| `enable_thinking: true` | replaced by the route's form and budget, whether it was more or less. With `thinking_form: adaptive`, a caller's `{type: adaptive}` stays. A caller's top-level `thinking_budget` still sets the budget: clamp `thinking_budget` too to limit it |
| `thinking_budget: N` alone | a larger `budget_tokens` is lowered to N. Adaptive thinking has no budget and is not limited: clamp `enable_thinking` too, or limit `max_tokens` |

### Per-route system prompt and body injection

Two route-level operations let operators absorb vendor-specific quirks without baking them into the proxy core:

- **`system_prompt`** mutates the system message before the request leaves the proxy. Useful for backends that signal mode through prompt content (Gemma4's `<|think|>` token, house-style instructions).
- **`inject`** deep-merges a config-supplied object into the request body. Useful for vendor-specific kwargs that aren't standard sampling params (Kimi's `chat_template_kwargs.thinking_mode`, OpenAI's `reasoning_effort`).

Both run *before* the `enable_thinking` translation, so an `inject` of `chat_template_kwargs` composes cleanly with whatever the translation adds.

```yaml
routes:
  - virtual_model: gresh-gemma-think
    backend: vllm-gemma
    real_model: gemma-4-27b
    system_prompt:
      prepend: "<|think|>\n"        # exactly one of prepend/append/replace
      # append: "\n\nReply tersely."
      # replace: "Strict mode: code only."

  - virtual_model: gresh-kimi-deep
    backend: vllm-kimi
    real_model: kimi-k2.6
    inject:
      chat_template_kwargs:
        thinking_mode: "deep"
        preserve_thinking: true
      reasoning_effort: "high"
```

**`system_prompt` semantics**

- Exactly zero or one of `prepend`, `append`, `replace` may be set. Multiple = config fails to load.
- Applies to chat-style endpoints only:
  - OpenAI / Ollama: targets the content of the first message in `messages[]` with `role=system`. If no system message exists, one is created at index 0.
  - Anthropic: targets the top-level `body.system`.
- If the system prompt is an array of content blocks, `prepend` / `append` add a `{"type":"text","text":...}` block at the appropriate end; `replace` swaps to a string.
- Skipped silently on completion / embedding / tags endpoints (no system concept).
- Strings are literal — no templating, no env-var expansion, no interpolation. Keep it boring on purpose.

**`inject` semantics**

- Deep merge: maps merge per-leaf-key with the route's value winning; arrays and scalars replace wholesale.
- `stream` works too, like in `defaults` and `clamp`: the backend is then asked for a stream or for a single object, whatever the caller sent. A `model` replaces the model name that is sent, in usage events and metrics as well.
- No type checking — this is the deliberate escape hatch for arbitrary JSON shapes the proxy doesn't model.
- Runs *after* `defaults` / `clamp` and *before* `translateParams`, so injecting `chat_template_kwargs.preserve_thinking` and using `enable_thinking: true` together yields a single merged kwargs map at the backend.
- For Ollama backends, injected keys except `stream` and `model` are folded into `body.options` along with the rest of the sampling params.

Every request gets its own copy of the values in `defaults`, `clamp` and `inject`, maps and lists included. What the proxy adds to one request (`enable_thinking`, `stream_options.include_usage`, a `system_prompt`) never reaches another request or the loaded configuration.

**`defaults` / `clamp` vs `inject`**

`defaults` and `clamp` set top-level parameters (and run first). `inject` is for everything else (and runs after). For sampling keys, prefer `clamp`. For non-sampling keys, use `inject`. There's no enforcement preventing overlap; injecting the same sampling key the route also clamps will resolve to the inject value (route still wins, just via a different mechanism).

### Outbound header manipulation

Routes and backends can each declare a `headers:` block that mutates the HTTP headers sent to the upstream. Three operations: `add`, `remove`, `rename`. Applied per request in the order **rename → remove → add**, after the proxy has removed the caller's credential headers and set the backend's `api_key` (see [Credential headers](#credential-headers) below).

```yaml
backends:
  - id: corporate-llm
    type: openai
    base_url: "https://internal.corp/llm"
    headers:
      add:
        X-Corp-Auth: "${CORP_TOKEN}"        # static, applied to every request to this backend
        X-Service-Account: "hikyaku"

routes:
  - virtual_model: gresh-internal
    backend: corporate-llm
    real_model: corp-llama
    headers:
      remove:
        - X-Forwarded-For                   # don't leak caller IP
        - User-Agent
      add:
        X-Tenant-Id: "${TENANT_ID}"
      rename:
        X-Client-Trace: X-Upstream-Trace    # pass a caller header on under the name the upstream expects
```

**Scopes and precedence**

- **Backend** `headers` apply to every request to that backend (typical use: static infrastructure headers like a corporate auth token).
- **Route** `headers` apply on top of backend's, after them, so route wins on per-name conflict (typical use: per-virtual-model tenant tags).

**Operation semantics**

- **`add`** — `name: value` pairs. Overwrites any existing value at that name. Values support `${ENV_VAR}` expansion at config load.
- **`remove`** — list of header names to drop. Header names are case-insensitive (`x-forwarded-for` and `X-Forwarded-For` are equivalent).
- **`rename`** — `old: new` pairs. Copies all values from `old` to `new`, then deletes `old`. If `new` already exists, it's replaced. Multi-valued headers preserve all values.

**Order of operations within one block**

`rename → remove → add`. A rename runs on what the caller sent, then remove and add shape the result; add always has the last word.

**Credential headers**

`Authorization`, `X-Api-Key`, `Api-Key`, `X-Goog-Api-Key`, `Proxy-Authorization` and `Cookie` are credential headers. The caller's are removed before the rules run, and the backend's `api_key` is set before them:

- `add` may set a credential header to a static value (for example `X-Corp-Auth` or `Authorization` for a self-hosted backend); it replaces the `api_key` header of the same name. `Proxy-Authorization` is the exception: it is hop-by-hop and never reaches a backend (see below).
- `remove` may drop one, the backend's own included.
- A `rename` out of or into a credential header has no effect: a caller value never reaches a backend as, or from, a credential. The config still loads, and one `[config] WARNING:` line naming each backend and route with such a rule is logged on start and on every reload. A config that renamed `Authorization` to keep the caller's token for audit no longer forwards it.

See [security](security.md#upstream-credentials).

**Hop-by-hop headers are not configurable**

`Connection`, `Keep-Alive`, `Proxy-Authenticate`, `Proxy-Authorization`, `Proxy-Connection`, `Te`, `Trailer`, `Transfer-Encoding` and `Upgrade` describe one connection, and the reverse proxy acts on them after the rules run: it strips `Proxy-Authenticate` and `Proxy-Authorization`, so a static value never reaches a backend, and a `Connection` value would make it remove the headers it names, the backend key included. A rule that adds one, or renames another header into one, has no effect. The config still loads, and one `[config] WARNING:` line naming each backend and route with such a rule is logged on start and on every reload. `remove` and a rename away from one work as usual.

**`Accept-Encoding` is not configurable**

The proxy reads every response body (usage metering, stream loop detection, capture), so it owns the upstream encoding negotiation: every proxied request asks the upstream for `Accept-Encoding: identity`, set after the header rules. The caller's `Accept-Encoding` is not forwarded, and a rule that adds or renames into `Accept-Encoding` has no effect: the config still loads, and one `[config] WARNING:` line naming each backend and route with such a rule is logged on start and on every reload. Clients receive uncompressed responses. See [security](security.md#response-encoding) for how an upstream that compresses anyway is handled.

**Quirk: `X-Forwarded-For` removal**

`httputil.ReverseProxy` auto-appends the client IP to `X-Forwarded-For` after the request leaves the proxy's hands. The standard library's documented opt-out is to set the slot to nil, which the proxy does internally when you list `X-Forwarded-For` under `remove`. Operators just need to add it to `remove` like any other header — the special handling is invisible.

## Load Balancing

When a route needs to distribute traffic across multiple backends, define a **group** and assign backends to it. Routes reference the group via `backend_group:` instead of `backend:`.

### Top-level `load_balancing`

Global defaults for monitoring and recovery behavior. Per-group overrides are applied on top.
Alive probes are configured per-group (see below) and are disabled by default.

```yaml
load_balancing:
  metrics:
    startup_retries: 3           # attempts after a failed first one ...
    startup_backoff_seconds: 5   # ... and the seconds between them
    retry_interval_seconds: 120  # then one attempt every so often
    scrape_timeout_seconds: 3
  flow_tracking:                 # how long failures and timeouts count against a backend
    window_mode: multiplier      # multiplier | fixed
    window_multiplier: 2.0       # times the backend's timeout_seconds
    window_fixed_seconds: 300    # with window_mode: fixed
  recovery:
    retry_delay_seconds: 30
    ramp_up_seconds: 60
```

### Groups

```yaml
groups:
  coder-cluster:
    strategy: sticky_least_loaded  # default; also: least_loaded, round_robin, single
    affinity:
      key: session                 # default; also: first_user_message, header:X-Session-ID, none
      max_content_bytes: 0         # default: 0, the whole message
      ttl_seconds: 3600            # default: 3600
      max_entries: 10000           # default: 10000
    overload:
      max_concurrency: 0           # 0 = unlimited; per-backend in-flight cap
    health_check:
      path: /v1/models             # default
      interval_seconds: 10         # default
      timeout_seconds: 5           # default
      unhealthy_after: 3           # default
    metrics_scrape:
      enabled: auto                # auto | true | false
      interval_seconds: 5
      path: /metrics
      stale_threshold_seconds: 30
    monitoring:                    # per-group override of global load_balancing
      recovery:
        retry_delay_seconds: 60
```

### Strategies

- **`sticky_least_loaded`** (default) — pins a session to a backend by affinity key, falling back to least-loaded when the pinned target is overloaded or unavailable. Maximizes KV-cache hit rate for multi-turn conversations.
- **`least_loaded`** — always picks the backend with the lowest composite load score: its effective in-flight load, KV-cache pressure and flow-quality penalties, divided by its weight (see *Quality & capacity* under [Health signals](#health-signals)). No stickiness.
- **`round_robin`** — cycles through backends in the order of the configuration. Simple, uniform distribution.
- **`single`** — always uses the first backend in the group that is healthy. Equivalent to a single-backend route.

### Affinity keys

- **`session`** (default) — takes the session that the client names, otherwise the first user message as below. Claude Code names it in `X-Claude-Code-Session-Id`, and a subagent, which has a conversation of its own, in `X-Claude-Code-Agent-Id`. Only a hash of the two is kept.
- **`first_user_message`** — always hashes the text of the first user message. It stays the same in all turns of a session, unless the client shortens its history. Two sessions with the same first message share a backend. `max_content_bytes` limits the hash to the beginning of the message; do not set it for clients that begin every session with the same project text.
- **`header:NAME`** — uses the value of the named HTTP header as the affinity key, for other clients that send a session ID. A request without the header has no affinity.
- **`none`** — no affinity. Every request is distributed independently.

### Backend assignment

Add `group:` to a backend to join it to a named group:

```yaml
backends:
  - id: vllm-1
    type: openai
    base_url: "http://10.0.0.1:8000/v1/"
    group: coder-cluster
  - id: vllm-2
    type: openai
    base_url: "http://10.0.0.2:8000/v1/"
    group: coder-cluster
```

### Route configuration

Use `backend_group:` instead of `backend:` to route through a group:

```yaml
routes:
  - virtual_model: coder
    backend_group: coder-cluster
    real_model: qwen2.5-32b-instruct
```

`backend:` and `backend_group:` are mutually exclusive — a route must specify exactly one.

### Health and recovery model

The proxy uses multiple independent signals to determine backend health. Operators can tune or disable each signal independently.

#### Health signals

**Ground-truth: real request outcomes.** Every proxied request feeds the health state directly:
- **Success (200)** → resets the failure counter, recovers an unhealthy backend immediately. Any other status counts as a failure for the counter, except the caller's own errors (next point); only 5xx (and a group's `failover_on_status_codes`) also moves the affinity pin
- **The caller's own errors** → count neither for nor against the backend, streamed or not, so one caller cannot take it away from the others:

  | Status | Backend with its own `api_key`, or none | Caller's own login ([`forward_caller_authorization`](#forwarding-the-callers-own-login)) |
  |---|---|---|
  | `400`, `413`, `422` | caller's error | caller's error |
  | `401`, `403` | failure: the key is wrong for everybody | caller's error |
  | `404` | failure: the model is missing for everybody | caller's error |
  | `429` | failure: the shared limit is used up, or the backend is overloaded | caller's error: a personal limit |

  A caller's error on the caller's own login does not move the affinity pin either, also when `failover_on_status_codes` lists the status: moving a pin keeps all callers off the backend for 10 seconds
- **Failure (5xx)** → increments the consecutive failure counter; after 3 strikes the backend is marked unhealthy and evicted from the pool
- **Connection errors** (refused, reset, EOF) → same treatment as 5xx, plus immediate pin invalidation
- **A response over a [response size cap](security.md#response-size-caps)** (a 502, or a stream cut off at the cap) → counts as a failure and moves the affinity pin. One oversized response is one strike; any success resets the count.
- **A stream that fails mid-way** → a streamed 200 that ends with an upstream read error before its clean end (a connection reset, a truncated body, a TLS or decoding error, or a [panic](security.md#faults-in-the-proxy) while the backend's bytes are read or decoded) counts as a failure and moves the affinity pin, on every streamed lane (OpenAI and Anthropic SSE, Ollama NDJSON): the same errors are connection errors before the response header, and a cut-off stream is a failed response however far it got. A stream ended by [stream loop detection](#stream-loop-detection) is not one: that is the proxy's own decision on content the backend served, so it counts as a success.
- **A client that goes away** (it disconnects or cancels the request, before the response header, while a non-streamed body is read, or mid-stream) → not the backend's doing: the failure counter is untouched and the pin stays, on every lane. If the answer is [read on](#when-a-caller-leaves), what the backend does then counts as if the client had stayed: read to its end it is a success, and a reset is a failure. What the proxy itself cuts off counts as nothing.
- **A request that ends on a fault of the proxy itself** ([a recovered panic](security.md#faults-in-the-proxy) anywhere else, such as in the proxy's own stream parser) → not the backend's doing either: the failure counter is untouched and the pin stays.
- **Timeouts** → ignored for health purposes, on every lane. Before the response header, the outbound transport's dial and TLS-handshake timeouts (10 s each on core's default transport; a `TransportFactory` transport brings its own); after it, the backend's `timeout_seconds` idle timeout, while a non-streamed body is read or mid-stream. `timeout_seconds` starts at the response header: the wait for the header itself has no proxy-side timeout, so a backend that accepts the connection and never answers holds the request until the client gives up. A timeout means the backend is busy (long generation), not broken. The timeout itself is the throttle.

Timeouts leave the failure counter alone, but they are not invisible: each is recorded in the backend's flow stats, which raises its timeout-rate penalty in the composite load score that `least_loaded` and `sticky_least_loaded` pick by (see *Quality & capacity* below), so under those strategies a backend that keeps timing out is picked less often without being marked unhealthy. `single` and `round_robin` do not use the score. Client disconnects and faults in the proxy itself are not recorded there either: they say nothing about the backend.

This is the primary health signal. A backend that serves messages is alive, regardless of what any probe says.

Every probe below (health, alive, metrics scrape) uses the proxy's shared outbound transport — the same TLS floor and the same `TransportFactory`-supplied transport as live requests, with `HTTP_PROXY` not consulted, as for live traffic — so a backend that needs a client certificate, a private CA or a pin on the live leg is probed with that same material.

**Health probes (GET).** Periodic GET requests to a configurable path (default: `models`, resolving to `{base_url}models`). Lightweight — no tokens consumed, no KV cache pressure. Marks backends unhealthy after `health_check.unhealthy_after` consecutive failures (default: 3). Can be disabled entirely with `health_check.enabled: false`.

**Alive probes (OR-based, per-group).** More invasive checks that validate the full inference pipeline. Configured per-group under `groups.<name>.monitoring.alive`. Disabled by default — must be explicitly enabled. Two probe types:
- `lightweight_chat` — sends a minimal chat completion (`max_tokens: 1`) to exercise the full pipeline
- `http_get` — GET to an arbitrary path (e.g., `/health`)

Either probe succeeding means the backend is alive. Disabled by default; configure `enabled: true` and define probes per-group.

**Quality & capacity.** Rolling window of flow stats (TTFT, error rate, stall rate) and scraped metrics (KV cache %, running/queued requests). These feed the composite load score that `least_loaded` and `sticky_least_loaded` pick by — they influence *which* backend gets picked, not *whether* it's healthy.

#### Innocent until proven guilty

If a backend has active requests (`InFlight > 0`), it is exempt from probe-based demotion. The backend is doing real work — it is alive by definition. Probe failures during busy periods are ignored. This prevents false-positive demotions during long generations where the backend is CPU-bound and drops probe connections.

#### Failover and pin migration

When a pinned backend fails, the affinity pin is invalidated so the next request migrates to a healthy peer:
- **Connection errors** → pin invalidated, backend excluded from selection for 10s cooldown
- **5xx responses** → pin invalidated, backend excluded from selection for 10s cooldown
- **A stream that fails mid-way or is cut off at a response cap** → pin invalidated, backend excluded from selection for 10s cooldown
- **Timeouts** → pin NOT invalidated (backend busy, not dead)
- **Client disconnects** → pin NOT invalidated, before the response header or after it

During the cooldown window, the failing backend is excluded from new affinity pins. Existing traffic on other backends is unaffected.

#### Graduated recovery

With `sticky_least_loaded`, a backend that recovers (a check or a request succeeds on it) enters a ramp-up phase (`ramp_up_seconds`, default 60s). During ramp-up:
- Existing affinity pins to this backend are honored
- New affinity pins are declined while another backend can take them — the backend only receives traffic from existing sessions
- This gives the backend time to warm its KV cache without absorbing new sessions prematurely

A `retry_delay_seconds` (default 30s) prevents hammering a dead backend with rapid re-probes.

#### Zero-probe mode

Both probe systems can be disabled entirely:

```yaml
groups:
  my-group:
    monitoring:
      alive:
        enabled: true                  # disabled by default
        interval_seconds: 60
        probes:
          - type: lightweight_chat
            timeout_seconds: 5
          - type: http_get
            path: health
            timeout_seconds: 5
```

With no probes (default), health is driven solely by real request outcomes. A lightweight **passive recovery** loop runs instead: after a cooldown period (configured via `recovery.retry_delay_seconds`, default 30s), unhealthy backends are flipped back to healthy and given a chance with real traffic. If those requests succeed, the backend stays; if they fail (3 strikes), it goes back to unhealthy.

This mode is suitable for backends that don't expose `/health` or `/models`, or where operators want to avoid synthetic traffic entirely.

#### Configuration reference

```yaml
load_balancing:                        # global defaults (alive is per-group)
  metrics:
    retry_interval_seconds: 120
    scrape_timeout_seconds: 3
  recovery:
    retry_delay_seconds: 30            # cooldown before retrying unhealthy backends
    ramp_up_seconds: 60                # ramp-up phase after recovery

groups:
  my-group:
    health_check:
      enabled: true                    # true | false (default: true)
      path: models                     # relative path, resolved against base_url
      interval_seconds: 10
      timeout_seconds: 5               # increased from 2s to tolerate load
      unhealthy_after: 3               # consecutive failures before marking down
    monitoring:
      alive:
        enabled: true                  # disabled by default
        interval_seconds: 60
        probes:
          - type: lightweight_chat     # POST /v1/chat/completions, max_tokens=1
            timeout_seconds: 5
          - type: http_get             # GET {base_url}/health
            path: health
            timeout_seconds: 5
```

#### Defenders

Defenders are configured at the top level (not under `server:`) — see
[Request defenders](#request-defenders).

#### Metrics retry

If `/metrics` is unavailable at startup, the proxy falls back to health-only mode and retries `/metrics`: `startup_retries` times (default 3), `startup_backoff_seconds` apart (default 5), and then every `retry_interval_seconds` (default 120). This needs health checks on: with `health_check.enabled: false`, a failed first scrape is not retried. When it becomes available, the proxy transitions to scraping, every `metrics_scrape.interval_seconds` — no restart required.

### Request defenders

Checks that stop pathological requests or responses before they waste
tokens. Each has a global default and a per-route override:

```yaml
defenders:                      # global defaults
  zero_content_detection:
    enabled: true
    min_user_content_chars: 1     # default: refuse only an empty message
    min_total_input_tokens: 2000
    action: refuse_400
  stream_loop_detection:
    enabled: true
    channels:
      reasoning: {mode: shadow}   # calibrate first; see Stream loop detection

routes:
  - virtual_model: coder
    backend_group: coder-cluster
    real_model: Qwen/Qwen3.6-27B-AWQ-INT4
    defenders:                  # per-route override
      zero_content_detection:
        enabled: false
```

- **Zero-content detection** (pre-routing) — refuses a large request whose
  last user message has nothing in it, before it costs tokens. On unless
  disabled. An image, a document, a tool result or any other part that is
  not text counts as content. A higher `min_user_content_chars` also refuses
  short answers such as "yes" in a long conversation. The refusal is a 400 in
  the error format of the caller's API, with the header
  `X-hikyaku-defender: zero_content_blocked`. Each one is a line in the log
  (request id, model and sizes, never content) and counts in
  `hikyaku_zero_content_blocked_total` ([metrics](metrics.md)).
- **Stream loop detection** (response side) — ends a streamed response
  whose output has degenerated into repetition. Off unless enabled. See
  below.

The request-repeat `loop_detection` defender has been **removed**: it
counted identical request bodies across requests and never fired on a
real loop, which happens inside one streamed response. A config that
still sets `defenders.loop_detection` (globally, per route or per
backend) keeps loading; the key is ignored and the proxy logs one
`[config] DEPRECATED: loop_detection …` line on start and on every
reload. Delete the key and use `stream_loop_detection`. The old
defender was on by default, so its removal applies to configs without
the key too.

#### Stream loop detection

A model can degenerate inside one streamed response and repeat
near-identical phrases for minutes, holding a backend slot the whole
time. The proxy measures how well recent output compresses:
`ratio = len(deflate(window)) / len(window)` over non-overlapping
windows of `window_chars` characters (Unicode code points). Repetitive
text compresses well even when no two lines match, so a low ratio means
a loop. Healthy prose measures about 0.45–0.60; a loop falls toward 0.1.

**Rollout — start in shadow.** The thresholds come from limited data, so
enable the defender with every channel in `shadow` first (the example
below does), watch `hikyaku_stream_ratio` per route and channel for a
week, set `threshold` below the healthy p1 with a margin, and only then
switch `reasoning` to `abort`. Keep `content` in `shadow` until its data
says it is safe — code, JSON and tables compress well when healthy. If a
channel's `mode` is omitted, its default applies: `abort` for
`reasoning`, `shadow` for `content`.

```yaml
defenders:
  stream_loop_detection:
    enabled: true              # default false: the whole defender is off
    channels:
      reasoning:               # thinking / reasoning text
        mode: shadow           # abort | shadow | off — step 1 of the rollout (default when omitted: abort)
        window_chars: 2000     # 1–32768 code points per window
        warmup_windows: 1      # first windows are not measured
        threshold: 0.40        # a window below this is "low" (0 < t < 1)
        consecutive_windows: 1 # trip after this many low windows in a row
        hard_threshold: 0.30   # trip on one window below this (<= threshold)
      content:                 # the answer text
        mode: shadow
        window_chars: 2000
        warmup_windows: 1
        threshold: 0.30        # lower: healthy code/JSON compresses well
        consecutive_windows: 2
        hard_threshold: 0.20
    samples:                   # optional, global only; default build only
      folder: /var/lib/hikyaku/loop-samples
      max_samples: 100

routes:
  - virtual_model: coder
    backend: gpu-01
    defenders:
      stream_loop_detection:   # per-route override, field by field
        channels:
          reasoning:
            mode: abort        # step 3: this route's data said abort is safe
```

Apart from the reasoning `mode`, the values shown for the channels are
the defaults that apply once `enabled: true`. Resolution is per field: route, then global, then
default — a route block that omits `enabled` inherits it, and
`enabled: false` on a route turns the defender off there.

**Channels.** Measured per response choice, never mixing choices:

| Channel | OpenAI lane | Anthropic lane | Ollama lane |
|---|---|---|---|
| `reasoning` | `delta.reasoning_content` / `delta.reasoning` | `thinking_delta` | `message.thinking`, `thinking` |
| `content` | `delta.content`, `text` (`/v1/completions`) | `text_delta` | `message.content`, `response` |

Tool-call arguments are **never** measured: they are JSON or file
contents that compress well by nature. Non-streamed responses are not
measured (the tokens are already spent).

**Modes.**

- `abort` — on a trip the proxy stops forwarding after the event that
  tripped, closes the upstream request (vLLM aborts a request whose
  client disconnects, freeing the slot at once), and ends the client's
  stream with an error in the lane's own format:
  - OpenAI: a final chunk with `finish_reason: "error"` and
    `"error": {"type": "degenerate_output", "message": "...",
    "channel": "reasoning", "ratio": 0.37}`, then `data: [DONE]`.
  - Anthropic: `event: error` with
    `{"type": "error", "error": {"type": "degenerate_output", ...}}`.
  - Ollama: a final `{"error": "...", "error_type": "degenerate_output",
    "channel": ..., "ratio": ...}` line.

  The proxy does not retry and does not inject any message: the client
  already received part of the output, so retrying is the client's job
  (a retry usually hits the warm prefix cache).
- `shadow` — measure, count and log; the stream is untouched.
- `off` — the channel is not measured.

A channel trips at most once per choice per stream; in shadow mode it
keeps recording ratios afterwards.

**Encoding.** Every stream the guard reads is plain text: the proxy asks
the upstream for an uncompressed answer and decodes gzip or deflate
before the guard (see [response encoding](security.md#response-encoding)).
SSE `data:` fields are read with or without the space after the colon.

**Accounting.** An aborted stream never receives the upstream's final
usage chunk, so its token counts are partial or zero; they are never
estimated. Embedders see `UsageEvent.EndReason = "stream_loop_abort"`
and `UsageEvent.LoopChannel` (see [metrics](metrics.md#per-request-usage-events)).

**Trip log.** One line per trip, never with response text:

```
stream_loop_trip route=coder backend=gpu-01 channel=reasoning mode=abort trigger=threshold ratio=0.370 threshold=0.400 window=4 chars_seen=8000 choice=0 request_id=1a2b3c4d upstream_id=chatcmpl-abc
```

**Samples.** To judge whether trips are real loops, set
`samples.folder`: each trip (either mode) saves the tripping window and
its measurements as one JSON file (mode `0600`) in that folder, until
the folder holds `max_samples` sample files (default 100, maximum
10000; files from earlier runs count). There is no default folder —
nothing is written unless you set one. This captures response text, so
it exists only in the default build: the `hardened` build compiles the
writer out, accepts the setting, and logs that it is ignored.

**Validation.** The config fails to load on an unknown key inside the
block, a mode other than `abort|shadow|off`, a threshold outside (0, 1),
`hard_threshold` above `threshold` (checked on each route's resolved
values), `window_chars` outside 1–32768, `consecutive_windows < 1`,
`warmup_windows < 0`, `samples` on a route, or the block on a backend.

Metrics: [Stream loop detection](metrics.md#stream-loop-detection).
Design and measurements:
[design/stream-loop-detection.md](design/stream-loop-detection.md).

## Telemetry

```yaml
telemetry:
  prometheus:
    enabled: true
    host: "127.0.0.1"          # bind address; loopback-only by default
    port: 9091
    path: /metrics
    allow_plaintext: false     # required to bind non-loopback without TLS
    tls:
      cert: ""                 # independent of server.tls
      key:  ""
```

- **`enabled`** — serve Prometheus metrics. Disable to skip the metrics server entirely.
- **`host`** — bind address. Defaults to `127.0.0.1` (localhost only) because `/metrics` has no authentication. To scrape from another host, set to `0.0.0.0` (or a specific interface) *and* either configure TLS or set `allow_plaintext: true`.
- **`port`** — TCP port. Default: 9091, used when the key is absent or has no value. An explicit `0` binds a free port the kernel picks; the proxy logs it (`metrics on 127.0.0.1:41235/metrics`). The listen policy does not depend on the port, so an ephemeral metrics listener needs the same TLS or loopback bind as a fixed one.
- **`path`** — URL path. Default: `/metrics`.
- **`allow_plaintext`** — explicit acknowledgement that binding a non-loopback host without TLS is intended. Required on trusted networks (Tailscale, corporate LAN) where link-layer encryption is your boundary. Startup refuses to bind plaintext on a non-loopback host without this.
- **`tls.cert`** / **`tls.key`** — paths to a PEM cert and key for HTTPS metrics. Independent of `server.tls` — the metrics endpoint can use a different cert/CA if you want. When set, the metrics server serves HTTPS.

See [Metrics](metrics.md) for the full metrics reference.

### Migrating from older configs

Before v0.2.17 the metrics server bound to `0.0.0.0:9091` implicitly. Current versions default to `127.0.0.1`. If your scraper suddenly can't reach `/metrics`, restore network exposure with:

```yaml
telemetry:
  prometheus:
    host: "0.0.0.0"
    allow_plaintext: true      # if you're on a trusted network (Tailscale etc.)
```

…or configure `tls.cert` + `tls.key` for HTTPS. Unlike most config, `telemetry.prometheus.*` is restart-only: the metrics server is built once at startup, and a SIGHUP with a changed value is refused (see [Reloading the config](#reloading-the-config)). Restart the container with `docker compose up -d --force-recreate` to apply.

## Journal

```yaml
journal:
  enabled: true
  otlp_endpoint: ""              # optional — e.g. "otel-collector:4318", no scheme
```

See [Logging](logging.md) for details.

## Endpoints

The proxy serves the following endpoints, all using the same reverse-proxy pipeline:

| Endpoint | Protocol | Routes to |
|---|---|---|
| `/v1/chat/completions` | OpenAI | `openai`-type backends |
| `/v1/completions` | OpenAI | `openai`-type backends (code completion / FIM) |
| `/v1/embeddings` | OpenAI | `openai`-type backends (embedding models) |
| `/v1/messages` | Anthropic | `anthropic`-type backends |
| `/v1/models` | OpenAI | Lists virtual models from routes, each with the `context_length` its route sets |
| `/health` | — | Health check (unauthenticated) |

Each endpoint forwards requests in the client's format — no protocol translation. A request to `/v1/chat/completions` must route to an `openai`-type backend; `/v1/messages` must route to an `anthropic`-type backend.

`/v1/chat/completions`, `/v1/completions`, and `/v1/embeddings` share the same reverse-proxy pipeline — all get metrics, idle timeout, and logging. `/v1/completions` and `/v1/embeddings` force their respective backend paths.

## Reloading the config

`SIGHUP` re-reads the config file and applies it as a whole, or not at all. Requests already routed finish on the config they started with; a request reaching routing after the swap uses the new one.

**Restart-only fields.** The listeners, their certificates, the outbound connection pool and TLS floor, and the journal exporter are built once at startup, so a reload cannot apply a change to their settings. They are listed in [settings that need a restart](configuration-reference.md#settings-that-need-a-restart).

A config file that changes any of them is **refused as a whole**: the proxy logs `config reload rejected: config changes fields a reload cannot apply (restart to change them): <fields>` and keeps running the previous config, including its routes and backends. Values are compared after defaults, so spelling out a default (`port: 4000`) is not a change, while `port: 0` (an ephemeral port) differs from the default and from any fixed port. Restart the process to apply such a change. The comparison is always against the config the process started with, so no sequence of reloads can move a startup-only field.

Everything else is reloadable: `routes`, `backends`, `groups`, `load_balancing`, `defenders`, `sig_message_capture` (the capture handle is rebuilt and an armed window is cleared), `server.api_key`, `server.passthrough_unrouted`, `server.log_level`, `server.max_request_body_mb`, `server.max_response_body_mb` and `server.max_response_line_mb` (read per request from the request's generation, so a request in flight keeps the caps it started with), `server.drop_empty_content`, and `server.allow_plaintext` (a listen-policy input: re-checked on every reload, so a config that fails the policy is refused too). A config that fails to load is refused the same way. Each reload also re-probes the backends.

Per-backend `max_concurrency` limits belong to the config that set them: a request holds a slot of the config it was routed with, so a reload starts the new config with fresh limits while requests still running finish under the old ones.

`server.log_level` (or `LOG_LEVEL`) sets the process-wide level on each reload, and each request is also capped at the level of the config it was routed with: the lower of the two applies. A request routed with a config at level 0 never logs its headers or body, even if a later reload raised the level while it was running.

### Embedding: the schema and strict settings

`hikyaku.ConfigSchema()` returns the description of every setting of this build, from which the [configuration reference](configuration-reference.md) is made: per setting its path, type, description, default, limits, allowed values, whether it is required, a secret or a reference to something else in the config, and whether a reload applies it. It marshals to JSON, for a program that shows a form or checks an edit. Three points for such a program:

- `Enforced` says whether the loader refuses a value outside `Values`, `Min`, `Max` or `Ref`. Where it is false, the setting's description says what such a value does.
- `Rules` holds the rules between settings as text, each with the settings it is about. Only `ParseConfig` (and `ValidateListenPolicy`, for the listeners) checks them: a value the schema allows can still be refused. A rule with `StrictOnly` is a warning outside strict mode.
- `Version` changes when anything in the schema does. `Hardened` names the build, and `Setting.Hardened` says what differs there.

`hikyaku.LoadConfig`, `ParseConfig` and `ParseConfigWithLookup` take `hikyaku.WithStrictSettings()`: a config with a setting that does not exist is then refused with a `*hikyaku.UnknownSettingsError`, whose `Settings` lists the path and line of each one. It refuses everything that [strict mode](#strict-mode) does. Without it the config loads, and `Config.UnknownSettings()` returns the same list. Log the error through `hikyaku.SafeErr`: a misplaced secret could be one of the names.

### Embedding: checked reloads and generation admission

An embedding program reads config YAML it holds in memory with `hikyaku.ParseConfig(raw)`, which runs exactly the load pipeline (`${VAR}` expansion from the process environment, defaults, validation). `hikyaku.ParseConfigWithLookup(raw, lookup)` is the same pipeline with each `${NAME}` resolved by `lookup(NAME)` instead of the process environment, which it never reads: an embedder that validates YAML for a router whose environment is not its own passes that environment as `lookup`. Expansion is a single pass (a looked-up value is not expanded again), a name `lookup` returns `""` for expands to `""` as an unset variable does, and a nil `lookup` is an error. `ParseConfigWithLookup(raw, os.Getenv)` returns the same config as `ParseConfig(raw)`; `ParseConfig` and `LoadConfig` always use the process environment.

An embedding program applies a config with `Server.ApplyConfig(cfg, opts...)`, which runs exactly the SIGHUP checks: a restart-only change is refused with a `*hikyaku.NonReloadableError` whose `Fields` lists the YAML paths of the [settings that need a restart](configuration-reference.md#settings-that-need-a-restart) (`hikyaku.NonReloadableFields()` returns the whole list, `hikyaku.NonReloadableChanges(live, next)` the fields `next` would change, so an editor can say "restart required" before applying; pass `Server.Config()` or the config given to `New` as `live`, which agree on these fields), and the listen policy is enforced with the embedder's options. A refused config changes nothing. `Server.Reload` is deprecated: it refuses (and logs) a restart-only change the same way, but skips the listen policy.

A `TransportFactory` is called once, in `New`, with generation 1's config; core never passes it a later one. Any field the factory reads is therefore restart-only in effect, and `ApplyConfig` cannot refuse a change to it because core does not know which fields a factory reads. An embedder that wants such a field to reload reconfigures its transport in place on each apply.

Each applied config is a new **generation**: the config passed to `New` is generation 1 and every successful `ApplyConfig` publishes the next, even for an unchanged config. `Server.Generation()` returns the live one; `Generation.ID()` is its sequence number and `Generation.Config()` the exact `*Config` pointer passed to `New` or `ApplyConfig`, so an embedder can tie a generation to what it derived from that config (a digest, say) with no race against a concurrent apply.

`hikyaku.WithGenerationAdmission(f)` installs a per-request fence for an embedder that binds the running config into its identity (an attested certificate carrying a config digest, for example). For every request that reaches routing on an endpoint that contacts an upstream (`/v1/chat/completions`, `/v1/completions`, `/v1/embeddings`, `/v1/messages`, `/api/chat`, `/api/generate`, `/api/embed`, `/api/embeddings`, `/api/tags`), and for `/v1/models` (whose answer is the generation's route names), core:

1. reads the whole request body,
2. loads the generation the request will be served by, once,
3. calls `f(ctx, gen)` with the inbound request context,
4. and only if `f` returns nil goes on to request logging, balancer selection, concurrency limits, journal export, capture and the backend connection, all with that same generation. The live state is never re-loaded for the request, even if a reload lands while `f` runs.

The request's log lines are capped at the generation's configured level as well as the process-wide one (see above).

A host that holds a client's upload, reloads, then releases the body therefore cannot get the request served by a config the hook did not see. A non-nil error ends the request with no upstream contact: `503` with the message `request not admitted` in the error format of the caller's API (for Ollama `{"error":"request not admitted"}`), or the status of a `*hikyaku.AdmissionError` in the error chain (400–599). The error text is logged, never sent to the client. `/health` does not call the hook; neither do requests that end before routing (wrong method, unreadable or invalid body, or a body over `max_request_body_mb`, which is read from the live config before the body arrives). The hook runs on the request path and must be cheap.

### Embedding: where a request goes

`Generation.Decide(r, body)` answers what the proxy does with a request: the model name the caller sent, the route it leads to (by its `virtual_model`, also for an alias), the route that `auto_route` picks, the model name for the backend, the backend or the group, the protocol, and whether the answer is a stream after the route's `defaults`, `clamp` and `inject`. The proxy serves requests with the same function, so an embedder that checks a request first need not copy the rules. It leaves the body as it is and is made to be called once per request. The proxy does not reuse the result, so each call costs one more parse of the body: some milliseconds for each MiB. `ErrUnknownModel`, `ErrInvalidBody`, `ErrNotRouted` and `ErrNoBackend` say that the proxy refuses the request.

- **Same configuration.** Call it on `Server.Generation()`, keep the generation's `ID()` in the request context, and refuse another one in `WithGenerationAdmission`: a reload can come in between.
- **Access rules need `Route`, `Target` and `Model`.** For a family, `Route` is `claude-*` for every model, those that do not exist yet included, and `Model` is the caller's own text. For an alias or an `auto_route`, `Model` alone does not say what is reached. Treat `Model` as foreign text wherever you log, store or show it, and so `RealModel` when `Family` is true or `Route` is empty.

## Environment variables

Any `${VAR_NAME}` in the config file is expanded from the environment at load time. Unset variables expand to empty strings. (An embedding program can supply its own variables instead; see [Embedding](#embedding-checked-reloads-and-generation-admission).)

```yaml
api_key: "${MY_SECRET}"          # resolved from environment
```
