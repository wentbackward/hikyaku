# Upgrading

What changes for a configuration that already loads. Every old configuration still
loads, with two exceptions: the path of a probe that is not a path (*After v0.5.15*),
and a route with a `*` in a `virtual_model` or an `alias`, such as `"qwen*"` with a
`real_model` (*After v0.5.14*).

## After v0.5.15

- **An answer is read on after its caller left**
  ([how](configuration.md#when-a-caller-leaves)): for up to 2 seconds if it is a
  stream, and up to 300 if not. The request to the backend was closed at once, so the
  provider's usage, which comes last, was lost. A backend therefore works a little
  longer on answers that nobody waits for, in slots of its `max_concurrency`. For the
  old behaviour, on a GPU of your own for example, set
  `finish_abandoned_seconds: 0` and `finish_abandoned_stream_seconds: 0` on the
  backend.
- **There is a usage event for every request that was sent to a backend.** Concerns
  embedders. There was none when the caller left before the answer or while an answer
  in one piece was read, nor when the backend broke off or its answer could not be
  read. The new end reasons are `client_gone_before_answer`, `upstream_timeout` and
  `undecodable`; the last two were `upstream_error`. `Status` is 0 when no response
  header came.
- **What the provider did not report is estimated**, in new fields of the usage event
  ([which](metrics.md#usage-of-an-answer-that-is-not-read-to-its-end)). The token
  counts there were, and the metrics, are still the provider's own.
- **Embedders: call `Server.EndAbandoned` on shutdown**, for example with
  `http.Server.RegisterOnShutdown`. Otherwise a shutdown waits for answers that are
  read on. A deadline of the request's context, or a cause given to
  `context.WithCancelCause`, still ends a request at once. A plain cancel cannot be
  told from a caller who left.
- **Callers who leave no longer make a backend look slow.** Each counted as a timeout
  for `least_loaded` and `sticky_least_loaded`, so a backend with impatient callers was
  chosen less often. The same goes for faults of the proxy itself.
- **The path of a probe must be a path.** Concerns `health_check.path`,
  `metrics_scrape.path` and `monitoring.alive.probes[].path` of a group. One that does
  not parse, such as `@other-host:9100/x`, or that names a host, such as
  `http://other-host:9100/metrics`, is now refused: the proxy does not start, and a
  reload keeps the old configuration.
  - A full address worked before: the probe went to that host, without the login in
    `base_url`. Nothing replaces this. Serve the health or metrics path at the host and
    port of `base_url`, for example through a reverse proxy there, or turn that check
    off.
  - A path that does not parse was put behind `base_url` as text, so the probe, with the
    user and password in `base_url`, could go to another host.
  - Paths such as `/health`, `models` and `/metrics?format=text` work as before.
- **A login in a `base_url` is in no answer and no log line**
  ([what the log has](logging.md#what-each-level-may-contain)). `/api/tags` answered
  with the user name, or a token without a password, when the backend was down. An
  address with an `@` behind its host, or without its `https://`, is now logged as its
  length only. Escape a `/`,
  `?` or `#` in a password as `%2F`, `%3F` or `%23`.
- **Every request line in the log has `end=`**, not only those of streams.

## After v0.5.14

First what may need a change in your configuration or your tools, then what works
now and did not before.

- **A `*` in a model name now stands for a family of models**
  ([how](configuration.md#families-of-models)). It was a character like others.
  Concerns routes with a `*` in a `virtual_model` or an `alias`: it is refused
  anywhere but at the end of a `virtual_model`, and there with a `real_model`, an
  `alias` or an `auto_route`. Rename such a route, or make it a family.
- **Sessions of coding clients spread over a group.** Concerns groups without an
  `affinity.key`, and those with `key: first_user_message` and no
  `max_content_bytes` (or 0). Sessions were told apart by the first 2048 bytes of
  the first message, which for coding clients are often the same in every session,
  so all went to one backend. The new default `key: session` uses the session ID
  that Claude Code sends, and for other clients the whole first message.
  `first_user_message` reads the whole message too.
  - The provider's prompt cache is used less at first, so input tokens cost more for
    a while: each backend builds its own cache of the beginning that sessions share.
  - A client without a session ID that changes its first message after byte 2048
    between turns now changes the backend too.
  - To keep the old behaviour, set
    `affinity: {key: first_user_message, max_content_bytes: 2048}`.
- **The metric label `model` is `(unrouted)` for a request without a route.** Concerns
  dashboards and alerts, if `passthrough_unrouted` is on. The label was the name the
  caller sent, so one caller could create any number of time series. For the figures
  of a model, give it a route or a family. Usage events still have the name.
- **The proxy's own errors have the format of the caller's API.** Concerns programs
  that read errors on `/v1/messages` or `/api/*`: all errors had the OpenAI format,
  and now Anthropic and Ollama clients can show the message. Read the status instead
  of `error.type` `proxy_error`. The statuses and the OpenAI format are the same,
  except that a request body `null` gets a 400, not a 404. `inject_minimal_response`
  answers in the caller's format too, as a stream if one was asked for.
- **The log at levels 0 to 2 has less of what the caller sends.** Concerns tools that
  read the log. Values of `anthropic-beta`, `Accept` and similar headers, header names
  and clients (`User-Agent`) appear only when the proxy or your configuration knows
  them; of the others the log has the number or the length, and so it does of an
  object in a parameter ([details](logging.md#what-each-level-may-contain)). To see a
  header of your own by name, use it in a `headers` rule.
- **A `stream` that is not `true`, `false` or `null` gets a 400.** Concerns clients
  that send `"true"` or `1`: a tolerant backend streamed for them without having been
  asked for its token counts. `null` counts as not given, so the route's `defaults`
  and the endpoint's own default apply. `stream` or `stream_options` in other letters
  (`Stream`) is dropped, and so is `stream` in Ollama's `options`.
- **`thinking_budget` in a route's `defaults` or `clamp` works.** It was ignored.
  Check that yours is at least 1024 and less than `max_tokens`: Anthropic refuses
  other values. A clamp also lowers a larger `budget_tokens` in a caller's own
  `thinking`.
- **`enable_thinking: true` works without a `thinking_budget` on Anthropic.** The
  caller's whole `max_tokens` was the budget, which Anthropic always refuses. Now it
  is 8000, or less to leave 1024 tokens for the answer. With a `max_tokens` under 2048
  there is no thinking; if the route clamps or injects it, or the caller asks for it,
  the proxy answers with a `400`.
- **Models after Claude 4.6 need `thinking_form: adaptive` on their route**
  ([how](configuration.md#thinking_form-budget-or-adaptive)) if `enable_thinking` is
  used: they refuse a thinking budget. Without the new setting they answer with a
  `400`, as before.
- **Tokens are counted by the form of the answer, not of the request.** An answer in
  the other form than was asked for, such as a stream after `stream: false`, had no
  tokens counted. Neither had usage in a stream's last line without a line end, or an
  answer that begins with a byte order mark. So the counts can rise.
  - Such a stream is also watched for loops and passed on as it comes. The exception
    is an Ollama stream that nobody asked for and that is not labeled as one
    (`application/x-ndjson`), for example as JSON: its tokens are counted, but it is
    held whole, up to `max_response_body_mb`, and not watched.
  - One JSON object in answer to `stream: true` is limited by `max_response_body_mb`
    (256), no longer by `max_response_line_mb` (16), and a copy is held until its end.
  - Two rare Ollama answers are no longer counted. Both are one object that nobody
    asked to stream, wrongly labeled `application/x-ndjson`: one with more than 4096
    blanks after its `{`, and one in a single line over `max_response_line_mb`, which
    is also cut off.
  - For programs that embed the proxy: `UsageEvent.Streamed` says what the answer was,
    `Decision.Stream` what was asked for. The request journal's `streaming` is still
    what was asked for.
- **`stream` in a route's `defaults`, `clamp` or `inject` works fully.** The backend
  got it, but tokens were not counted and stream loop detection did not run. For
  Ollama it had no effect. Now such a route turns streaming on or off, and the caller
  gets the form of answer that the route sets.
- **`stream_options` is removed from an OpenAI request without a stream,** where
  OpenAI refuses it. So a route can turn streaming off for clients that send it.
- **A `model` in a route's `inject`** is now the real model in usage events and
  metrics too. For Ollama it was put under `options`, and the request had no model.
- **Embeddings are never read as a stream,** also when the caller sends
  `stream: true`.
- **`drop_empty_content` lets tool use pass.** With it on, an OpenAI or Ollama
  assistant message with `tool_calls` and no text was refused, and so was a `tool`
  message without output. If your provider rejects them, the caller gets the
  provider's error.

## After v0.5.13

- **The empty-message filter no longer refuses normal requests.** The filter
  `zero_content_detection`, which is on by default, took every message whose
  `content` is a list for empty. In a conversation of some length it answered
  clients that send lists, such as Claude Code, with `400 request blocked: minimal
  user content in a large payload`. Now text in lists counts, and an image, a tool
  result or any other part is content.
  - `min_user_content_chars` is 1 unless set (it was 10), so "yes" is accepted. If
    your file sets it, short answers in a long conversation are still refused:
    remove the line or set 1.
  - The size of the request now includes lists, tool calls and tool results, so an
    empty message can be refused where it was not before.
  - The error has a new text and the format of the caller's API. Refusals are
    logged and counted in `hikyaku_zero_content_blocked_total`.
- **`drop_empty_content` reads lists.** With it on, every message with a list was
  refused, whatever was in it. Its error has the format of the caller's API too.
- **`auto_route` finds images in more places.** A request with an image inside a tool
  result, or in the `images` of an Ollama request, went to the `text` route; it now
  goes to `vision`.
- **A route's `system_prompt` also applies to an OpenAI system message whose
  content is a list.** Such a message was sent on unchanged.
- **The request journal counts an Anthropic `system` sent as a list, tool calls and
  tool results.** `system_chars`, `total_chars` and `est_tokens` rise for clients
  that send them, and `system_text` (default build only) is filled. At log level 4
  such a system prompt is logged as well.
- **A `clamp` of `enable_thinking` holds under other names too.** A caller's `thinking`
  (on all backends) or `think` (Ollama) that contradicts the clamp is removed; it
  was sent on. For Ollama, `clamp: {enable_thinking: false}` now sends
  `think: false`. On an `anthropic` backend the
  [model's default](configuration.md#enable_thinking-translation) then applies.
- **A very long `timeout_seconds` means what it says.** A number of seconds too
  large for the proxy (about 292 years) became a negative time, which ended
  answers at once.
- **A caller's own error no longer counts against a backend in a group.** Every
  status but 200 did, and three in a row took the backend from all callers. Now a
  `400`, `413` or `422` counts neither way, and with `forward_caller_authorization`
  neither do `401`, `403`, `404` and `429`; those then move no session either, also
  when `failover_on_status_codes` lists them. With the backend's own `api_key` they
  count as before ([table](configuration.md#health-signals)).
- **`server.min_tls_version` now works in the default build too.** Only the
  hardened build enforced it. A file that says `"1.3"` now really refuses clients
  and `https://` backends that speak TLS 1.2 at most; if you need them, set `"1.2"`
  or remove the setting. It applies to the gateway, the metrics listener and all
  backends. Without the setting nothing changes: the minimum is 1.2 in the default
  build and 1.3 in the hardened build. The log at the start names it. For programs
  that embed the proxy, in the default build: `ClientTLSConfig` no longer returns
  nil, and `Config.MinTLS` returns 1.2, not 1.3, when the setting is not there.
- **`defaults` on a route always yield to the caller.** For a parameter outside
  `temperature`, `top_p`, `top_k`, `max_tokens`, `max_completion_tokens`,
  `presence_penalty`, `frequency_penalty`, `seed`, `stop`, `enable_thinking` and
  `thinking_budget` (for `min_p`, say), the route's default replaced the caller's
  value. A default for `max_tokens` also replaced a caller's
  `max_completion_tokens`, and one for `enable_thinking` the caller's own
  `thinking`. To keep a value fixed, move it to `clamp`.
- **A `clamp` of `max_completion_tokens` also holds against a caller's
  `max_tokens`**, which was sent instead of it.
- **A backend that recovers ramps up.** With `sticky_least_loaded` it gets no new
  session for `ramp_up_seconds` (default 60) while another backend can take them.
  Any health, metrics or alive check used to end this at once. When the whole group
  recovers together, sessions stay with the backend they get.
- **`single` and `round_robin` follow the order of the backends in the file.** They
  took them in a random order, so `single` did not stay with one backend.
- **Metrics scraping keeps to its settings.** `metrics_scrape.interval_seconds`
  applies also when the metrics come up later (it was 5 seconds then), and
  `stale_threshold_seconds` also for `least_loaded` (it was 30). The first read
  uses `scrape_timeout_seconds` and the same address as the later ones, so for a
  `base_url` with a path scraping starts at once, not after the first retry. The
  first read is part of the start and of each reload, one backend after another:
  each backend that does not answer delays them by up to `scrape_timeout_seconds`
  (it was 3 seconds, which is still the default).
- **New warnings, which will become errors.** A backend `id` that is used more than
  once, the name of a group or route that does not exist, and an `auto_route` that
  leads to another `auto_route` are named in the log at the start. A later
  version will refuse them. `CONFIG_STRICT=true` does so now
  ([strict mode](configuration.md#strict-mode)).
- **Success and timeout rates of a backend cover only the `flow_tracking` window.**
  They covered everything since the start of the proxy; now the window, by default
  twice the backend's `timeout_seconds` (10 minutes). So an old failure stops
  counting against a backend when `least_loaded` or `sticky_least_loaded` looks for
  the least loaded one, and a new one weighs more on a proxy that has run for long.
  The score is computed as before. A window over a year is cut to a year, with a
  warning.
- **More settings work that had no effect.** Check them if your file has them:
  - `context_length` of a route is shown in `/v1/models`;
  - `monitoring.alive.unhealthy_after` counts for alive checks (without it
    `health_check.unhealthy_after` counts, as before);
  - `startup_retries` and `startup_backoff_seconds` add attempts to read the
    metrics soon after the start: 3, at 5 seconds, unless set.
- **Settings that still have no effect are named in a warning**:
  `overload.stale_metrics_action`, and `defenders` on a backend.
