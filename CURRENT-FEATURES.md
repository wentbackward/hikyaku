# hikyaku — Current Features

## Core Proxy
- **Single URL abstraction** — clients point at one endpoint; hikyaku routes to any backend
- **Multi-protocol** — OpenAI (`/v1/chat/completions`, `/v1/completions`, `/v1/embeddings`), Anthropic (`/v1/messages`), Ollama native (`/api/chat`, `/api/generate`, `/api/embed`, `/api/tags`)
- **Protocol isolation** — no translation between protocols. Each lane isolated to its backend type
- **SSE passthrough** — zero-copy streaming, metrics parsed from byte stream without buffering
- **Two URL-join modes** — `openai` (default, append-style, OpenAI-SDK convention, supports nested base paths like Aliyun's `/compatible-mode/v1`) or `rfc3986` (strict reference resolution per [RFC 3986 §5.2.2](https://www.rfc-editor.org/rfc/rfc3986#section-5.2.2))

## Routing & Virtual Models
- **Virtual models** — same underlying model, multiple names with different parameter profiles
- **Route aliases** — `alias: [a, b]` gives one route multiple resolvable names, listed in `/v1/models`
- **Families of models** — `virtual_model: "claude-*"` serves every model with that beginning; exact names win, then the longest beginning
- **Three-layer param merge** — `defaults < caller < clamp`
- **Auto-routing** — inspect request body to pick text vs vision sub-route
- **Passthrough unrouted** — forward unknown model names to default backend
- **System prompt ops** — prepend/append/replace on system message per route
- **Body injection** — deep-merge arbitrary JSON into request body per route
- **Header manipulation** — add/remove/rename outbound headers per route and per backend

## Load Balancing
- **Four strategies** — `sticky_least_loaded`, `least_loaded`, `round_robin`, `single`
- **Hash-based tiebreak** — deterministic even distribution across backends using affinity key hash
- **Config syntax** — list and map formats supported, mixed-format detection with clear errors

## Health & Recovery
- **Per-group alive probes** — configured under `groups.<name>.monitoring.alive`, disabled by default. OR-based probes (lightweight_chat or HTTP GET).
- **Ground-truth health** — real request outcomes drive health state (3 strikes → unhealthy); a caller's own error (a malformed request, or a refused or limited login of their own) is no strike
- **Oscillation prevention** — probe failures ignored if a real request succeeded within 60s (`LastSuccessAt`)
- **Innocent until proven guilty** — backends with in-flight requests immune to probe demotion
- **Graduated recovery** — ramp-up phase on recovery, affinity-aware (no new pins during warm-up)
- **Failover migration** — pin invalidated on connection error or 5xx, backend excluded for 10s cooldown
- **Timeout tolerance** — timeouts don't trigger cooldown or health penalty (backend busy, not dead). Applies to both streaming and non-streaming paths.
- **Last-resort routing** — when all backends unhealthy, force-include first backend rather than 503
- **Passive recovery** — when all probes disabled, periodic re-admission after cooldown
- **Probe knobs** — `health_check.enabled` and `alive.enabled` (true/false), fully zero-probe capable

## Observability
- **OpenTelemetry + Prometheus** — TTFT, duration, token counts, active requests, generation speed
- **New gauges** — `hikyaku_active_requests`, `hikyaku_affinity_cache_entries`, `hikyaku_request_body_bytes_buffered`
- **Request journal** — structured log of every request (configurable depth)
- **SIGUSR1 capture** — bounded window capturing full request/response bodies to disk
- **Log levels 0-4** — from silent to full content inspection

## Defenders
- **Stream loop detection** — ends a streamed response that has degenerated into repetition (deflate compression ratio per window, per reasoning/content channel), closing the upstream request to free the backend; shadow mode for calibration. Off by default. The old request-repeat `loop_detection` is removed (key accepted, ignored, deprecation logged)
- **Zero-content detection** — refuses a large request whose last user message is empty; images, tool results and other parts count as content
- **Drop empty content** — refuses (400) any request containing messages with nil/empty content (a list counts as empty when it has only empty text). This includes an assistant message with `tool_calls` and no text, and a `tool` message without output, which some providers reject: turn it on only for clients that do not send them. Does not strip or mutate. Opt-in (`server.drop_empty_content: true`). Refusal: "empty messages are blocked by your administrator"

## Security
- **TLS enforcement** — refuses to start without TLS unless explicitly opted in (inspect); mandatory in hardened
- **Configurable TLS floor** — `server.min_tls_version` (`1.2` or `1.3`; default `1.2` in the default build, `1.3` in hardened); enforced inbound + outbound
- **Constant-time auth** — bearer token comparison
- **No credential passthrough** — caller `Authorization`, API-key headers, `Proxy-Authorization`, `Cookie` and trailers are stripped before forwarding; only the backend's own `api_key` is sent ([security](docs/security.md#upstream-credentials))
- **Caller's own provider login** — opt-in per `anthropic` backend (`forward_caller_authorization`): the caller's `Authorization` is sent to that backend only; a request without one is a 401 ([details](docs/configuration.md#forwarding-the-callers-own-login))
- **Secret resolution** — `${ENV_VAR}` syntax, never stored in config
- **Decoded response caps** — `server.max_response_body_mb` (256 MiB) per response and `server.max_response_line_mb` (16 MiB) per stream line, counted after gzip/deflate decoding: a decompression bomb is a 502, or a cut-off stream once headers are out ([security](docs/security.md#response-size-caps))
- **Keyed affinity fingerprints** — HMAC-SHA256 with a per-process random key (hardened); affinity logs gated
- **Request-buffer zeroing** — resolved outbound body wiped after forward (all builds); raw inbound body wiped early (hardened)
- **Non-root container** — `FROM scratch`, USER 65532, no shell, no libc (~7MB)
- **Hardened build** — `-tags hardened`: published as `:…-hardened` images. Compiles out capture/verbose logging/prompt text AND enforces TLS both legs (https-only openai lane), keyed affinity hashing, and Linux process hardening (mlock, non-dumpable, no core dumps)
- **TEE-deployable** — hardened build minimizes the plaintext window so it can run inside a confidential-computing VM (SEV-SNP/TDX/Grace-Blackwell) for memory confidentiality against a privileged host
- **Per-backend auth** — api_key, tls_client_cert, bearer_token

## Operations
- **Hot reload** — SIGHUP updates config, log level, probes without restart; a config that changes a restart-only field (listen address, TLS files, metrics listener, journal) is refused as a whole and the running config kept ([details](docs/configuration.md#reloading-the-config))
- **Unknown settings are reported** — a setting that does not exist is named with its line in a warning; `CONFIG_STRICT=true` refuses such a config, and one with a backend id used twice or an unknown group or route ([strict mode](docs/configuration.md#strict-mode))
- **Config schema** — a machine-readable description of every setting, for embedders; the [configuration reference](docs/configuration-reference.md) is generated from it
- **Per-backend concurrency limits** — semaphore-based, config-driven
- **Per-backend timeouts** — independent timeout per backend
- **Config map syntax** — YAML map keys auto-become `id`/`virtual_model`
