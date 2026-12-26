# Security

hikyaku is designed for personal or small-team use, typically behind a trusted network boundary (Tailscale, VPN, or a private subnet). This document covers the explicit trade-offs, the features that can expose prompt content, and how to strip those features at compile time for deployments that demand it.

## Threat model

Assumed:

- Operators are trusted. They supply config.yaml, backend credentials, and decide what to log.
- Clients are authenticated by a shared bearer token (`server.api_key`). Anyone with the token is assumed to be trusted to see model lists, issue requests, and — at higher log levels — have their prompts recorded.
- Network between clients and the proxy is either (a) encrypted at the wire by Tailscale/WireGuard, (b) wrapped in TLS via `server.tls`, or (c) on a private subnet that the operator controls.
- Outbound links to upstream providers use HTTPS where the `base_url` says so; the proxy uses Go's standard TLS and CA bundle for verification.

Explicitly **not** addressed:

- Per-client token rotation, quota, or ACLs. There's one shared key.
- Rate limiting at the proxy. Backends' own limits apply.
- PII review of prompts. Anything a user types may be logged or captured depending on configuration.

**Untrusted-host / memory-scanning deployments** (e.g. on-prem hardware you don't fully control, where an adversary may read process memory) are a *partial* concern of the hardened build. It minimizes the plaintext window and closes the unprivileged leak vectors, but a transforming proxy must hold decrypted requests in RAM to route them — so the actual guarantee against a privileged host requires a TEE. This is covered in detail under [Memory confidentiality](#memory-confidentiality-and-the-limits-of-an-in-process-defense); read it before assuming the hardened build alone defends against host-level memory access.

## Transport

### Between clients and the proxy

**Secure by default.** The proxy refuses to start without TLS unless `server.allow_plaintext: true` is explicitly set. You get one of:

1. **Gateway TLS** (default expectation). Set `server.tls.cert` and `server.tls.key`. The proxy serves HTTPS directly. Use with any PKI — internal CA, Let's Encrypt, Tailscale-provisioned cert, or self-signed for dev.
2. **Explicit plaintext**. `server.allow_plaintext: true` + no cert → server logs `PLAINTEXT — allow_plaintext: true` at startup and runs HTTP. Appropriate on a tailnet, VPN, or trusted private network. Not appropriate on the open internet.

If neither condition is met, startup fails with a clear message pointing at both options. This is intentional — the path of least resistance should leave no port serving plaintext.

**In the hardened build, plaintext is not an option at all.** `allow_plaintext` is ignored: the gateway refuses to start without `server.tls.cert` + `key`, and a non-loopback metrics bind likewise requires TLS. See [Hardened build](#hardened-build).

**Minimum TLS version.** `server.min_tls_version` sets the floor for both legs — `"1.3"` (default) or `"1.2"`. Only the hardened build enforces it; in the default build it has no effect and Go's own minimum (TLS 1.2) applies. Lower it to `"1.2"` only to accommodate clients or backends on lagging infrastructure — never below. This is a deliberate no-lock-in knob: hardened pins a strong default but does not strand operators who can't yet reach 1.3.

See [TLS with Tailscale](#tls-with-tailscale) for provisioning a cert on a tailnet.

### Between the proxy and upstream providers

Standard Go `net/http` transport with system CA bundle. Any backend `base_url` starting with `https://` uses TLS and verifies the server certificate (no `InsecureSkipVerify` anywhere). No additional configuration needed for Anthropic, OpenAI, or any other HTTPS-speaking backend.

**Hardened build adds two outbound guarantees:**

- **OpenAI lane must be encrypted.** Any `type: openai` backend must have an `https://` base_url; an `http://` openai backend is rejected at startup. (The ollama and anthropic lanes are not constrained — local ollama/vLLM over `http://localhost` still works.)
- **Minimum TLS version** is pinned to `server.min_tls_version` (default 1.3) on the shared outbound transport. `http://` backends are unaffected — they never perform a handshake — so this hardens any HTTPS backend without breaking local plaintext ones.

Every request the proxy makes to a backend goes through that one shared outbound transport: live requests, the load balancer's health, alive and metrics probes, the Ollama `/api/tags` model list, and the binary's startup probes. They all get the same TLS floor, the same `TransportFactory` an embedder injects, and no `HTTP_PROXY` consultation, so a backend is healthy to the balancer exactly when the proxy can reach it. Requests the proxy builds itself (`/api/tags`, startup probes) carry only the backend's own `api_key`, in its lane's header, and never follow a redirect, so the key is never replayed to a location the operator did not configure. A backend redirect on `/api/tags` reaches the caller as the backend sent it: its status and its `Location`, unchanged. Embedders reach the transport through `Server.OutboundTransport()` for backend requests of their own. A source-scan test (`outbound_transport_guard_test.go`) fails if non-test code uses Go's default client or transport, or builds an `http.Transport` anywhere but the two functions that build core's default.

### Response encoding

The proxy reads every response body it forwards (token metering, stream loop detection, capture), so it owns the encoding negotiation with the upstream rather than forwarding the client's `Accept-Encoding`:

- **Every proxied request asks for `Accept-Encoding: identity`**, whatever the client or a `headers` rule asked for. Clients receive uncompressed responses with headers that describe them.
- **An upstream that compresses anyway** (it ignored the request) is decoded before anything reads the body if the coding is `gzip`, `x-gzip` or `deflate` (zlib, or raw deflate sent under that name); `Content-Encoding` and the encoded `Content-Length` are dropped. Decoding starts on the first read, so streamed events reach the client as the upstream sends them. A body that fails to decode is a `502` when not streamed; a stream has already sent its headers, so it is cut off where decoding failed (the client sees a truncated response, and an embedder's usage event ends with `upstream_error`).
- **Any other coding** (`br`, `zstd`, several codings) is answered with `502 Bad Gateway`. Forwarding bytes the proxy cannot read would hand the client a response with no usage counted.

Why identity rather than letting the transport negotiate gzip: the choice holds for every transport (core's own or one an embedder injects through `TransportFactory`, which may not decode transparently); streamed events are not held in an upstream compressor's buffer; and no decompressor state, which keeps a window of recent plaintext the proxy cannot wipe, is created on the normal path — consistent with the hardened build's aim of a short plaintext window. The cost is uncompressed bytes on the upstream leg, which is small next to model latency for chat responses; large embedding batches are the case where it is most visible.

### Upstream credentials

A caller's credentials do not reach a backend, with one exception that must be configured ([below](#the-callers-own-login)). Before forwarding, the proxy removes every credential header from the caller's request — `Authorization`, `X-Api-Key`, `Api-Key`, `X-Goog-Api-Key`, `Proxy-Authorization` and `Cookie` — and then sets only the backend's own `api_key`, in the header its lane uses (`auth_type`; see [configuration](configuration.md#authentication)). A backend without `api_key` receives no credential header at all. The client's copy of the shared `server.api_key` is consumed at the proxy and never forwarded.

The list is a denylist of the common credential headers. Other headers that can carry a credential (`X-Auth-Token`, `X-Amz-Security-Token`, a provider's custom header) pass through unless a `headers` `remove` rule drops them.

Headers the caller names in `Connection` are hop-by-hop and are dropped, with `Connection` itself, before anything else, so a caller cannot use `Connection` to remove the backend key or a header set by a rule.

The request body is the one the proxy buffered and rewrote, sent with a `Content-Length`: no chunked transfer coding, and none of the caller's trailers (a trailer can carry a credential too).

`headers` rules run after this, so they act on the outbound request, never on caller credentials:

- **`add`** may set a credential header with a static operator value (for example a self-hosted backend's own auth header); it overrides the backend `api_key` header of the same name. `Proxy-Authorization` is the exception: it is hop-by-hop, so the reverse proxy strips it and it never reaches a backend (see below).
- **`remove`** may drop a credential header, the backend's own included.
- **`rename`** out of or into a credential header has no effect: out of one there is nothing left to move, and into one would send a caller-controlled value as an upstream credential. The config still loads; one `[config] WARNING:` line naming each backend and route with such a rule is logged on start and on every reload.
- **`add`** or **`rename`** into a hop-by-hop header (`Connection`, `Keep-Alive`, `Proxy-Authenticate`, `Proxy-Authorization`, `Proxy-Connection`, `Te`, `Trailer`, `Transfer-Encoding`, `Upgrade`) has no effect: the reverse proxy acts on those after the rules run. It strips a `Proxy-Authorization` a rule would add, and a `Connection` value (for example a caller header renamed into it) would make it remove the backend key again. The config still loads, with one `[config] WARNING:` line naming each backend and route with such a rule.

Capture files redact every credential header and `Set-Cookie`. The level-2 header log prints values only for an allowlist of protocol headers and every other header, credentials included, as its length ([what each level may contain](logging.md#what-each-level-may-contain)).

**Upgrading:** backends without `api_key` no longer receive the caller's `Authorization` or API-key header. A deployment that relied on that passthrough sets the backend's `api_key`, or sends a static credential with `headers.add`.

#### The caller's own login

A backend with `forward_caller_authorization: true` receives the caller's `Authorization` header, for clients that sign in to the provider themselves ([configuration](configuration.md#forwarding-the-callers-own-login)). It is off by default, and everything else in this section still holds. What keeps the login in one place:

- It goes only to the backend selected for that request. The setting and the address come from the same configuration, so a reload during the request cannot separate them. The proxy does not follow redirects.
- It travels over `https://`, or stays on the machine (`http://` to a loopback address).
- A request that `server.api_key` authenticated is never forwarded with its `Authorization`, also when a reload removes the key and turns the setting on while the request is read.
- It is in no log, capture file, journal entry, metric or error text of the proxy. If the backend's answer quotes it, the caller gets the answer unchanged, and the log and the capture show `[redacted]`. The proxy does not look for it in the request body: a caller that writes its login into a prompt has it treated as prompt text.
- An embedder's transport and capture filter receive the request with its headers, the login included.

With this setting the proxy itself authenticates nobody: `server.api_key` must be empty.

### TLS with Tailscale

Tailscale can issue a real (Let's Encrypt-backed) certificate for a node's MagicDNS name, which the proxy then terminates directly. **Compose does not provision this for you** — it only mounts files that already exist. The hardened build *requires* a working cert (you cannot terminate TLS at Tailscale and forward plaintext to hikyaku — hardened rejects plaintext), so the cert must be on disk and readable by the container.

1. Enable **HTTPS certificates** for the tailnet (admin console → MagicDNS + HTTPS).
2. On the host, provision the cert (writes `<fqdn>.crt` + `<fqdn>.key`):
   ```bash
   sudo tailscale cert <host>.<your-tailnet>.ts.net
   ```
3. Mount the directory and point `server.tls` at it:
   ```yaml
   # docker-compose.yml
   volumes:
     - ./certs:/certs:ro
   ```
   ```yaml
   # config.yaml
   server:
     tls:
       cert: /certs/<host>.<your-tailnet>.ts.net.crt
       key:  /certs/<host>.<your-tailnet>.ts.net.key
   ```
4. Clients connect to `https://<host>.<your-tailnet>.ts.net:4000/v1` with full certificate verification.

**Gotcha — file ownership vs. the non-root container.** The image runs as UID `65532` (`FROM scratch`, no root). `tailscale cert` writes the key root-owned `0600`, which UID `65532` cannot read → startup fails loading the key. Fix ownership on the mounted copies (keep the key `0600`, just owned by the runtime UID):

```bash
sudo chown 65532:65532 /path/to/certs/<host>.*.ts.net.crt /path/to/certs/<host>.*.ts.net.key
```

**Gotcha — renewal.** Tailscale certs are ~90-day. hikyaku loads the cert at startup and does not hot-reload it, so a renewed cert is picked up only on container restart. Re-run `tailscale cert`, re-apply ownership, and `docker compose restart hikyaku` on a schedule (or before expiry).

For a non-Tailscale tailnet, or to skip TLS termination in hikyaku entirely, the inspect build also supports `allow_plaintext: true` behind WireGuard/VPN — but that path is unavailable in the hardened build.

### Metrics endpoint

The Prometheus `/metrics` endpoint has **no authentication**. It binds to `127.0.0.1:9091` by default — localhost-only, no external access.

If you want to expose metrics off-host, three options:

1. **Keep loopback-bind and run the scraper on the same host** (or tailnet, via host networking). Simplest; no TLS needed since traffic stays on loopback.
2. **Set `telemetry.prometheus.tls.cert` + `tls.key`** and bind to your network interface. The metrics server accepts its own cert independent of the gateway's; you can use a different cert/CA if you want. HTTPS scrape at `https://host:9091/metrics`.
3. **Set `telemetry.prometheus.allow_plaintext: true`** and bind wider. Same acknowledgement pattern as the gateway — explicit opt-in required. Appropriate inside a corporate network where network policy is the security boundary.

Startup refuses to bind plaintext on a non-loopback host unless one of conditions 2 or 3 is met.

## Authentication

A single shared bearer token in `server.api_key`. Clients send `Authorization: Bearer <token>`. Comparison is constant-time (`crypto/subtle.ConstantTimeCompare`) to avoid leaking the token via response timing.

The client's `Authorization` header is consumed at the proxy and not forwarded to a backend (see [Upstream credentials](#upstream-credentials)).

If `api_key` is empty, authentication is disabled entirely — any request is accepted. Only use this on a loopback-only bind or inside a fully trusted network.

The token is static. To rotate, update config.yaml and send SIGHUP; in-flight requests finish under the old key.

## Features that can expose prompt contents

These are the features you need to know about — they exist for legitimate debugging reasons but they cause prompts to be written outside the application's process memory.

### Log level 3

`LOG_LEVEL=3` causes the proxy to log the first 80 bytes of every incoming request body to stdout. With typical chat JSON framing, that's enough to see the start of the user's message. All of stdout goes to `docker logs` and anywhere they're shipped. It also logs the first 1 KB of every upstream error body, which providers often fill with the offending input.

Levels 0-2 never log request or response content ([what each level may contain](logging.md#what-each-level-may-contain)).

### Log level 4

`LOG_LEVEL=4` logs full request and response message content — system prompts, user messages, assistant replies, reasoning traces. Response text is capped at 32KB per response but otherwise unfiltered.

### Request journal

When `journal.enabled: true`, the journal emits a structured OTel log record per request containing up to **2KB of the system prompt** and **8KB of the last user message**, regardless of log level. These land on stdout (always) and on the configured OTLP endpoint (if set).

### SIGUSR1 message capture

When `sig_message_capture.enabled: true` and `sig_message_capture.output_folder` is set, the operator can send SIGUSR1 to arm a bounded capture window. The next *N* requests are each written as one JSON file containing the full incoming body, the resolved body as sent to the backend, and the response body (or raw SSE stream). Credential headers (Authorization, API keys, cookies) are redacted; message content is preserved verbatim. Files are written mode 0600 in the configured folder.

This is a deliberate diagnostic feature — typical use is "something is broken, capture 5 requests, `docker cp` them out, inspect, move on." It's disabled by default and never writes without an explicit folder configured. See [docs/logging.md](logging.md#full-body-message-capture-sigusr1) for the full reference.

### Body size cap

Incoming request bodies are capped at `server.max_request_body_mb` (default 50 MB). Requests above the cap receive HTTP 413. This is a resource-exhaustion guard rather than a privacy control.

### Response size caps

Upstream responses are capped in **decoded** bytes, counted after a `gzip` or `deflate` body is decoded (see [response encoding](#response-encoding)), so a small compressed answer cannot make the proxy decode, hold or forward more than the cap. Decoding stops at the cap. Two keys, both in MiB and both reloadable ([configuration](configuration.md#server)):

- **`server.max_response_body_mb`** (default 256) caps one response on every lane (OpenAI, Anthropic, Ollama).
  - A non-streamed response is buffered whole (for usage metering), so one over the cap is answered with `502 Bad Gateway`, `{"error":{"message":"upstream error: upstream response exceeds server.max_response_body_mb (N bytes)","type":"proxy_error"}}`. A streamed request the upstream answers with an error status is read the same way.
  - A response whose `Content-Length` is over the cap is refused with the same `502` before its body is read, streamed or not.
  - A stream without a declared length has sent its headers, so it is passed on up to the cap and then cut off like any other upstream read error: the connection is aborted, so an HTTP/1.1 client sees the chunked body break off and an HTTP/2 client a reset stream, never a clean end. An HTTP/1.0 client, which reads until the connection closes, cannot tell an abort from the end of the body; it sees a stream that stops without its final event.
- **`server.max_response_line_mb`** (default 16, and never more than the body cap) caps one line of a streamed response: an SSE line or an Ollama NDJSON object. The stream parsers carry a line that spans reads in a buffer that grows amortized (linear in the line's length), up to this cap. A longer line ends the stream the same way; the complete lines before it are passed on. This also applies when a `stream: true` request is answered with one non-streamed JSON body (a backend that ignores the flag): the proxy reads it as a stream, so such a body over the line cap is cut off at 16 MiB by default. A long line is not skipped: the parsers meter and watch the stream, and passing on a line they did not read would forward unmetered bytes.

How the defaults were chosen: the largest legitimate non-streamed responses are embedding batches at provider limits (2048 inputs × 3072 dimensions as JSON floats, about 126 MB) and the largest streams are long completions with per-token logprobs (128k tokens with 20 alternatives each, about 180 MB); 256 MiB is above both. Stream events are a few hundred bytes; the longest legitimate lines are a tool call whose arguments arrive in one event and Ollama's final `/api/generate` object, which carries the whole context's token ids (a few MB at 128k tokens); 16 MiB is above them. Heavier logprob use (a vLLM server started with `--max-logprobs` above 20, or very long outputs with logprobs) and larger embedding batches can exceed the body default: raise `max_response_body_mb` for them.

Each cap limits one response, so the memory the non-streamed lane may hold is the body cap times the number of concurrent non-streamed requests, and a stream holds at most one line cap.

For the load balancer, a cap hit on a proxied request is the backend's failure on both paths (the 502 and the cut-off stream): one strike against its health, and its affinity pin moves ([health signals](configuration.md#health-signals)).

Two reads the proxy makes on its own behalf are capped in decoded bytes too, with fixed caps:

- The load balancer's `/metrics` scrape (16 MiB). A larger answer fails the scrape, which counts like an unreachable `/metrics` endpoint: after `health_check.unhealthy_after` failed scrapes in a row the backend is marked unhealthy, unless it has requests in flight or a real request succeeded within the last 60 seconds. At startup a failed first scrape puts the backend in health-only mode when health checks are on (`health_check.enabled` is not `false`): health probes, with the scrape retried every `retry_interval_seconds` (default 120). With health checks off, a failed first scrape is not retried ([metrics retry](configuration.md#metrics-retry)).
- The startup `/models` probe (8 MiB). A larger list is logged as `model list over N bytes, not read`.

A cap hit is counted in `hikyaku_response_too_large_total` ([metrics](metrics.md)), reported to an embedder as `UsageEvent.EndReason` `response_too_large` ([usage events](metrics.md#per-request-usage-events)), and logged at level 1 as `[<rid>] upstream response refused: <key and cap>` (or `cut off` for a stream): no response bytes, in any build.

## Faults in the proxy

A bug that makes the proxy panic ends the piece of work it happened in, not the process. Each recovered panic is logged as one `[panic] recovered in <where>: ...` line and counted in `hikyaku_panics_recovered_total{where}` ([metrics](metrics.md)). The line holds the kind of fault and the functions and lines it passed through, never the text of the panic's value or an argument, since either can quote a request. Alert on any increase: the proxy goes on, but the bug is real.

| `where` | What ends | What a caller sees |
|---|---|---|
| `request` | The request | The connection closes without a response (or in the middle of one) |
| `response_reader` | Reading or decoding a backend's response; it counts as [the backend's failure](configuration.md#health-signals) | `502`, or a stream that breaks off |
| `response` | Parsing or accounting for one response; it does not count against the backend | `502`, or a stream that breaks off; a stream is metered with the usage it carried so far |
| `usage_observer` | The embedder's usage callback | `502`, so nothing is served unmetered; a stream has already been passed on |
| `capture`, `loop_sample` | One debugging file | Nothing |
| `balancer_monitor` | One backend's monitor, which starts again after its interval (at least 5 seconds); the backend keeps its last known state meanwhile | Nothing |
| `reload` | One reload: the live configuration stays in use | Nothing |
| `listener` | The process, on purpose: without its listener it must be restarted | The connection closes |

What a request held (its place in the load balancer's count, its concurrency slot, its buffered bytes, the connection to the backend) is given back however it ends, and a stream that had begun is metered.

**Some faults cannot be contained.** The Go runtime ends the process on an unrecoverable error: a concurrent map write, a stack overflow, memory exhaustion. So does a panic on a goroutine of a library or of an embedder. These can only be prevented (the race tests run every route setting on all three API formats under concurrent requests and reloads), so run the proxy under something that restarts it: `restart: unless-stopped` in Compose, `Restart=always` in systemd, a Kubernetes Deployment. When the process ends, every open connection closes and new ones are refused until it is back; clients must retry.

## Hardened build

For deployments where any of the above features are a concern, use the hardened variant. It is published as a container image alongside the regular one on every release — pull the `-hardened`-suffixed tag:

```bash
docker pull ghcr.io/wentbackward/hikyaku:latest-hardened
# or a pinned version, e.g. ghcr.io/wentbackward/hikyaku:0.4-hardened
```

Both images are multi-arch (`linux/amd64`, `linux/arm64`), so the same tag runs on x86 and on ARM64 (NVIDIA Grace/Blackwell) hosts. A bespoke `docker-compose.yml` simply points `image:` at the `-hardened` tag.

Or build it yourself:

```bash
make build-hardened
# produces bin/hikyaku-hardened

# or directly:
go build -tags hardened -o hikyaku ./cmd/hikyaku

# or a hardened container image from the same Dockerfile:
docker build --build-arg BUILD_TAGS=hardened -t hikyaku:hardened .
```

The hardened tag **compiles out** (not just disables) the following:

| Feature | Debug build | Hardened build |
|---|---|---|
| SIGUSR1 message capture | Available when configured | Compiled out — signal handler not registered, capture package stubbed |
| LOG_LEVEL 3 (body preview) | Active at level 3+ | `Body()` is a no-op; level clamped at 2 |
| LOG_LEVEL 4 (full content) | Active at level 4 | `Content()` is a no-op; level clamped at 2 |
| Journal `system_text` | Up to 2KB per request | Empty |
| Journal `last_user_text` | Up to 8KB per request | Empty |
| Affinity-key log lines | `[lb] affinity key=…` printed as an 8-hex-digit HMAC-SHA256 prefix of the key under a per-process random key | Compiled out — prompt fingerprints never logged |

In addition to compiling out the exposure features above, the hardened build **adds** the following enforcement and memory protections:

| Control | Debug build | Hardened build |
|---|---|---|
| Inbound TLS | Optional (`allow_plaintext` escape hatch) | **Mandatory** — refuses to start without `server.tls`; `allow_plaintext` ignored |
| OpenAI-lane backend scheme | `http://` allowed | **`https://` required** for `type: openai` backends |
| Minimum TLS version | Go default (`server.min_tls_version` has no effect) | Configurable floor, default **TLS 1.3** (`server.min_tls_version: "1.2"` to support lagging clients) |
| Affinity key derivation | Unkeyed FNV-1a | **Keyed HMAC-SHA256** with a per-process random key (no precomputation/confirmation oracle) |
| Request-buffer wiping | None (GC only) | Outbound body zeroed after forward; raw inbound body wiped early |
| Process memory (Linux) | None | `mlockall` (no swap), `PR_SET_DUMPABLE=0` (no non-root ptrace), `RLIMIT_CORE=0` (no core dumps) |

The structural signals — message counts, char counts, code-fence counts, multimodal flag, routing params — remain in the journal. You keep useful telemetry; prompt content is never recorded.

Everything else is identical: routing, metrics, parameter merge, streaming, backend auth, reload behaviour.

`mlockall` requires `CAP_IPC_LOCK` (or a sufficient `RLIMIT_MEMLOCK`). If it's unavailable the binary logs a warning and continues rather than refusing to start — the assumption being that a TEE deployment (below) provides the actual memory-confidentiality guarantee.

### Memory confidentiality and the limits of an in-process defense

The hardened memory protections (buffer zeroing, `mlock`, non-dumpable, no core dumps) are **defense-in-depth, not a guarantee**. They shrink the window during which decrypted prompt content exists in RAM and close the *unprivileged* leak vectors — swap, core dumps, and non-root `ptrace`.

They do **not** stop an adversary who is already privileged on the host. With root or `CAP_SYS_PTRACE`, an attacker can read `/proc/<pid>/mem` while a request is being processed, and hikyaku — like any transforming proxy — must hold the decrypted body in memory to route, merge parameters, and inject system prompts. No in-process technique changes that.

**If your threat model includes a hostile or untrusted host, the load-bearing control is hardware memory encryption — a TEE / confidential computing environment** (e.g. NVIDIA confidential computing / nvTrust, AMD SEV-SNP, Intel TDX). Inside a TEE, even a privileged host or hypervisor cannot read the plaintext. hikyaku's role is to (a) minimize the plaintext window and (b) run cleanly inside such an environment; deploy the hardened build inside a TEE for an end-to-end confidentiality story. Additionally set `kernel.yama.ptrace_scope=2` (or higher) on the host to further restrict ptrace.

### Runtime identification

Every build prints a startup banner identifying which mode it's running in:

```
[hikyaku] hardened build (SIGUSR1 capture, log levels 3-4, and journal prompt text are stripped)
```

or, for the default debug build:

```
===============================================================================
  hikyaku DEBUG BUILD — includes features that can expose prompt contents:
    * SIGUSR1 writes full request/response bodies to disk (when enabled)
    * LOG_LEVEL=3 logs 80 bytes of request bodies
    * LOG_LEVEL=4 logs full request and response message text
    * The request journal records up to 2KB of system + 8KB of last user text

  For production use, build with:  go build -tags hardened ./cmd/hikyaku
  See docs/security.md for details.
===============================================================================
```

The banner is grep-able so operators can verify the running mode without re-reading config.

## Container hardening

- `FROM scratch` — no shell, no package manager, no libc.
- `USER 65532:65532` — runs as non-root, so a process exploit can't write `/etc` or `/root` (neither exists anyway).
- Pre-created `/capture` owned by that UID so the default capture path works inside the container without host-mount permission games.
- No writable filesystem outside `/capture` (which contains only JSON files) unless the operator mounts additional volumes.

## Dependencies

`.github/dependabot.yml` watches `go.mod`, GitHub Actions, and the Docker base image, opening weekly PRs for updates. OTel and Prometheus client libraries change frequently; merging promptly keeps CVE exposure low.

## Reporting security issues

This is a personal project. For anything sensitive, open a private security advisory on GitHub (**Security → Advisories → New draft**) rather than a public issue.
