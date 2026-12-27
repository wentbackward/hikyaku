# Configuration reference

<!-- Generated from internal/config by "make docs". Do not edit. -->

Every setting, generated from the code that loads it. How to use them is in
[Configuration](configuration.md).

- **Setting** paths join keys with dots. `[]` stands for the entries of a list, `*` for a name you choose.
- **Default** is the value when the setting is left out. *From* names the
  setting whose value then applies. An empty text is the same as leaving the
  setting out.
- **Allowed** values and limits marked *checked* are enforced: another value
  keeps the configuration from loading.
- **Reload** says whether a reload (`SIGHUP`) applies a change. A
  configuration that changes a *restart* setting is refused until the restart.

## Top level

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `server` | block |  |  | see its settings | The gateway: where the proxy listens, who may call it, and its limits. |
| `telemetry` | block |  |  | see its settings | Metrics. |
| `journal` | block |  |  | see its settings | The journal: one structured record per request with its shape (sizes, counts, sampling parameters), written to the log and optionally to a collector. |
| `sig_message_capture` | block |  |  | yes | Records full requests and responses to files, for a limited number of requests after SIGUSR1. *Hardened build:* Has no effect: message capture is not in this build. |
| `defenders` | block |  |  | yes | Checks that stop pathological requests and responses. These are the defaults for every route. |
| `load_balancing` | block |  |  | yes | Defaults for the monitoring of groups. A group overrides them under monitoring. |
| `backends` | list of blocks, or a map from id to backend |  |  | yes | The upstream providers and servers. |
| `routes` | list of blocks, or a map from virtual_model to route |  |  | yes | The model names callers use, each with the backend and settings behind it. |
| `groups` | map of blocks |  |  | yes | Groups of backends that share the load, by name. A backend joins one with group. |

## `server`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `host` | string | `0.0.0.0` |  | restart | Address the gateway listens on. |
| `port` | integer | `4000` | 0 to 65535 | restart | TCP port of the gateway. 0 lets the system pick a free port, which the log shows. |
| `api_key` | string |  |  | yes | Key that callers must send as Authorization: Bearer. Without it the proxy does not authenticate callers. **Secret.** |
| `passthrough_unrouted` | boolean | `false` |  | yes | Send a request for an unknown model to the default backend, unchanged. When off, it is refused with 404. |
| `log_level` | integer | `0` | 0 to 4 | yes | Log detail: 0 errors, 1 requests, 2 headers, 3 the start of request bodies, 4 full message text. The environment variable LOG_LEVEL overrides it. A value outside the range counts as 0. *Hardened build:* At most 2: levels 3 and 4 are not in this build and count as 2. |
| `max_request_body_mb` | integer | `50` | 0 or more; 0 is unset | yes | Largest request body, in MiB. |
| `max_response_body_mb` | integer | `256` | 1 to 4096; 0 is unset; *checked* | yes | Largest upstream response, in MiB after decompression. A larger one is a 502, or a stream that is cut off. |
| `max_response_line_mb` | integer | `16` | 1 to 4096; 0 is unset; *checked* | yes | Longest line of a streamed response, in MiB. A longer one cuts the stream off. The default is max_response_body_mb when that is smaller. |
| `allow_plaintext` | boolean | `false` |  | yes | Allow the gateway to start without TLS. Only for a trusted network. *Hardened build:* Has no effect: the gateway always needs TLS. |
| `tls` | block |  |  | see its settings | Certificate of the gateway. TLS is on when both files are set. |
| `min_tls_version` | string | `1.2` | `1.2`, `1.3`; *checked* | restart | Lowest TLS version, for callers and for backends. *Hardened build:* The default is 1.3. |
| `transport` | block |  |  | see its settings | The pool of connections to all backends. |
| `drop_empty_content` | boolean | `false` |  | yes | Refuse a request with an empty message with 400. A tool call without text and a tool result without output are not empty. A backend and a route can override it. |

## `server.tls`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `cert` | string |  | a file | restart | PEM file with the certificate. |
| `key` | string |  | a file | restart | PEM file with the private key. |

## `server.transport`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `max_idle_conns` | integer | `100` | 0 or more; 0 is unset | restart | Idle connections kept open in total. |
| `max_idle_conns_per_host` | integer | `20` | 0 or more; 0 is unset | restart | Idle connections kept open per backend host. |
| `idle_conn_timeout` | integer | `120` | 0 or more; 0 is unset | restart | Seconds until an idle connection is closed. |

## `telemetry`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `prometheus` | block |  |  | see its settings | The listener for Prometheus metrics. It has no authentication. |

## `telemetry.prometheus`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `enabled` | boolean | `false` |  | restart | Serve metrics. |
| `host` | string | `127.0.0.1` |  | restart | Address the metrics listener binds to. The default is reachable from this machine only. |
| `port` | integer | `9091` | 0 to 65535 | restart | TCP port of the metrics listener. 0 lets the system pick a free port, which the log shows. |
| `path` | string | `/metrics` |  | restart | URL path of the metrics. |
| `allow_plaintext` | boolean | `false` |  | restart | Allow metrics without TLS on an address that other machines can reach. Only for a trusted network. *Hardened build:* Has no effect: such an address always needs TLS. |
| `tls` | block |  |  | see its settings | Certificate of the metrics listener, independent of server.tls. TLS is on when both files are set. |

## `telemetry.prometheus.tls`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `cert` | string |  | a file | restart | PEM file with the certificate. |
| `key` | string |  | a file | restart | PEM file with the private key. |

## `journal`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `enabled` | boolean | `false` |  | restart | Write the journal. In the default build a record includes the start of the system and user text. *Hardened build:* The records hold no prompt text. |
| `otlp_endpoint` | string |  |  | restart | OTLP/HTTP log collector that also gets the records, as host:port without a scheme. The connection has no TLS. Empty: the log only. With another form the proxy does not start while the journal is enabled. |

## `sig_message_capture`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `enabled` | boolean | `false` |  | yes | Allow capture. It also needs output_folder, and records nothing until SIGUSR1. *Hardened build:* Has no effect: message capture is not in this build. |
| `output_folder` | string |  | a folder | yes | Folder for the files, which hold prompts and answers. Without it nothing is captured. *Hardened build:* Has no effect: message capture is not in this build. |
| `max_messages` | integer | `5` | 0 to 10000; 0 is unset | yes | Requests recorded per SIGUSR1. A value above the maximum turns capture off. *Hardened build:* Has no effect: message capture is not in this build. |

## `defenders`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `loop_detection` | any |  |  | yes | Removed, and ignored. Use stream_loop_detection. |
| `zero_content_detection` | block |  |  | yes | Refuses a large request whose last user message is empty. Without this block the check is on with its defaults. |
| `stream_loop_detection` | block |  |  | yes | Ends a streamed answer that repeats itself. |

## `defenders.zero_content_detection`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `enabled` | boolean | `false` |  | yes | Turn the check on. A zero_content_detection block without it turns the check off, on a route too. |
| `min_user_content_chars` | integer | `1` | 0 or more; 0 is unset | yes | A last user message with fewer bytes of text counts as empty. One with an image, a tool result or any other part never does. |
| `min_total_input_tokens` | integer | `2000` | 0 or more; 0 is unset | yes | Estimated size of all messages, in tokens, from which the request is refused. Tool calls and tool results count; images do not. |
| `action` | string | `refuse_400` | `refuse_400`, `inject_minimal_response` | yes | What the caller gets: an error, or an empty answer in the format of the caller's API. Any other value turns the check off. |

## `defenders.stream_loop_detection`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `enabled` | boolean | `false` |  | yes | Turn stream loop detection on. |
| `channels` | block |  |  | yes | Settings per kind of text. Tool calls are never measured. |
| `samples` | block |  |  | yes | Saves the text that triggered the detector, to tune it. *Hardened build:* Has no effect: samples are not in this build. |

## `defenders.stream_loop_detection.channels`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `reasoning` | block |  |  | yes | The model's reasoning (thinking) text. |
| `content` | block |  |  | yes | The text of the answer. |

## `defenders.stream_loop_detection.channels.reasoning`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `mode` | string | `abort` | `abort`, `shadow`, `off`; *checked* | yes | abort ends the stream and frees the backend, shadow only measures and logs, off does not measure. |
| `window_chars` | integer | `2000` | 1 to 32768; *checked* | yes | Characters per measured window. |
| `warmup_windows` | integer | `1` | 0 or more; *checked* | yes | Windows at the start of a stream that are not measured. |
| `threshold` | number | `0.4` | 0 to 1 (not themselves); *checked* | yes | Compression ratio below which a window counts as repetitive. |
| `consecutive_windows` | integer | `1` | 1 or more; *checked* | yes | Repetitive windows in a row that trigger the detector. |
| `hard_threshold` | number | `0.3` | 0 to 1 (not themselves); *checked* | yes | Compression ratio below which one window triggers the detector. |

## `defenders.stream_loop_detection.channels.content`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `mode` | string | `shadow` | `abort`, `shadow`, `off`; *checked* | yes | abort ends the stream and frees the backend, shadow only measures and logs, off does not measure. |
| `window_chars` | integer | `2000` | 1 to 32768; *checked* | yes | Characters per measured window. |
| `warmup_windows` | integer | `1` | 0 or more; *checked* | yes | Windows at the start of a stream that are not measured. |
| `threshold` | number | `0.3` | 0 to 1 (not themselves); *checked* | yes | Compression ratio below which a window counts as repetitive. |
| `consecutive_windows` | integer | `2` | 1 or more; *checked* | yes | Repetitive windows in a row that trigger the detector. |
| `hard_threshold` | number | `0.2` | 0 to 1 (not themselves); *checked* | yes | Compression ratio below which one window triggers the detector. |

## `defenders.stream_loop_detection.samples`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `folder` | string |  | a folder | yes | Folder for the samples, which hold answer text. Without it nothing is saved. *Hardened build:* Has no effect: samples are not in this build. |
| `max_samples` | integer | `100` | 0 to 10000; *checked* | yes | Most sample files kept in the folder. *Hardened build:* Has no effect: samples are not in this build. |

## `load_balancing`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `metrics` | block |  |  | yes | Reading the backends' own metrics. |
| `flow_tracking` | block |  |  | yes | The time window in which failed requests and timeouts count against a backend when the least loaded one is chosen. |
| `recovery` | block |  |  | yes | How a failed backend comes back. |

## `load_balancing.metrics`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `startup_retries` | integer | `3` | 0 or more; 0 is unset | yes | Attempts to read a backend's metrics, after a first one at startup that failed, before retry_interval_seconds counts. |
| `startup_backoff_seconds` | integer | `5` | 0 or more; 0 is unset | yes | Seconds between those attempts. |
| `retry_interval_seconds` | integer | `120` | 0 or more; 0 is unset | yes | Seconds between the attempts after those, for as long as the metrics cannot be read. There are attempts only while health_check is on. |
| `scrape_timeout_seconds` | integer | `3` | 0 or more; 0 is unset | yes | Timeout in seconds of those attempts and of the reads after one succeeds. |

## `load_balancing.flow_tracking`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `window_mode` | string | `multiplier` | `multiplier`, `fixed` | yes | Length of the window: multiplier for a multiple of the backend's timeout_seconds, fixed for window_fixed_seconds. Any other value counts as multiplier. |
| `window_multiplier` | number | `2` | 0 or more; 0 is unset | yes | The window as a multiple of timeout_seconds, at most a year. |
| `window_fixed_seconds` | integer | `300` | 0 or more; 0 is unset | yes | The window in seconds, in the mode fixed. At most a year. |

## `load_balancing.recovery`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `retry_delay_seconds` | integer | `30` | 0 or more; 0 is unset | yes | Seconds before an unhealthy backend is tried again. |
| `ramp_up_seconds` | integer | `60` | 0 or more; 0 is unset | yes | Seconds after its recovery in which a backend gets no new sessions while another one can take them. Used by sticky_least_loaded. |

## `backends[]`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `id` | string | *required* |  | yes | Name of the backend, used by routes and shown in logs and metrics. It needs {port} when ports is set. |
| `type` | string | *required* | `openai`, `anthropic`, `ollama`; *checked* | yes | Protocol the backend speaks. Callers of the same protocol reach it; the proxy does not translate. |
| `base_url` | string | *required* |  | yes | Address of the backend, with any version or path segments. It needs {port} when ports is set. **May hold a login** (user:password@). *Hardened build:* An openai backend needs https://. |
| `url_join` | string | `openai` | `openai`, `rfc3986`; *checked* | yes | How a request's path is added to base_url: openai appends it, without repeating the prefix; rfc3986 replaces the path of base_url. |
| `api_key` | string |  |  | yes | Key or token sent to the backend. Without it the backend gets no credential. **Secret.** |
| `auth_type` | string | x-api-key for an anthropic backend, bearer for the others | `bearer`, `x-api-key` | yes | Header that carries api_key: Authorization: Bearer, or x-api-key. Any other value counts as bearer. |
| `forward_caller_authorization` | boolean | `false` |  | yes | Send the caller's own Authorization header to this backend, for clients that sign in to the provider themselves. |
| `group` | string |  | a group | yes | Group the backend belongs to. |
| `timeout_seconds` | integer | `300` | 0 or more; 0 is unset | yes | Seconds without a byte of the answer, once it has begun, after which the request is ended. |
| `max_concurrency` | integer | `0` | 0 or more | yes | Most requests at the same time; further ones wait. 0 is no limit. |
| `finish_abandoned_seconds` | integer | `300` | 0 or more; *checked* | yes | Seconds an answer that is no stream is read on after its caller left, so that its tokens are counted. 0 closes the request at once and estimates them. |
| `finish_abandoned_stream_seconds` | integer | `2` | 0 or more; *checked* | yes | The same for a stream. |
| `skip_probe` | boolean | `false` |  | yes | Skip the request to /models at startup and on reload, for providers that do not offer it. |
| `default` | boolean | `false` |  | yes | The backend for unknown models when server.passthrough_unrouted is on. Without one it is the first backend. |
| `ports` | list of integer, or one port, or a range "4000-4002" |  | 1 to 65535 | yes | Turns this entry into one backend per port, with {port} in id and base_url replaced. |
| `headers` | block |  |  | yes | Changes to the headers of every request to this backend: rename, then remove, then add. |
| `drop_empty_content` | boolean | from `server.drop_empty_content` |  | yes | Refuse a request with an empty message with 400. A tool call without text and a tool result without output are not empty. |
| `defenders` | block |  |  | yes | Has no effect: set defenders for all routes or on a route. |

## `backends[].headers`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `add` | map of string |  |  | yes | Headers to set, by name. They replace a header of the same name, the one with api_key included. Accept-Encoding and headers that belong to one connection (Connection, Transfer-Encoding and so on) are ignored. **Secret.** |
| `remove` | list of string |  |  | yes | Names of headers to drop. |
| `rename` | map of string |  |  | yes | New names of headers, by their old one. A credential header is neither renamed nor the new name; Accept-Encoding and headers that belong to one connection cannot be the new name. |

## `backends[].defenders`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `loop_detection` | any |  |  | yes | Removed, and ignored. Use stream_loop_detection. |
| `zero_content_detection` | block |  |  | yes | Refuses a large request whose last user message is empty. |

## `backends[].defenders.zero_content_detection`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `enabled` | boolean | `false` |  | yes | Turn the check on. A zero_content_detection block without it turns the check off, on a route too. |
| `min_user_content_chars` | integer |  | 0 or more | yes | A last user message with fewer bytes of text counts as empty. One with an image, a tool result or any other part never does. |
| `min_total_input_tokens` | integer |  | 0 or more | yes | Estimated size of all messages, in tokens, from which the request is refused. Tool calls and tool results count; images do not. |
| `action` | string |  | `refuse_400`, `inject_minimal_response` | yes | What the caller gets: an error, or an empty answer in the format of the caller's API. Any other value turns the check off. |

## `routes[]`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `virtual_model` | string | *required* |  | yes | The model name callers use. A * at its end makes the route serve a family of models: every name with that beginning that no other route has. |
| `alias` | list of string, or one name |  |  | yes | Further names for the same route. |
| `backend` | string |  | a backend; *checked* | yes | Backend that serves the route. |
| `backend_group` | string |  | a group | yes | Group that serves the route, instead of one backend. |
| `examples` | list of string |  |  | yes | For a family: model names of it that /v1/models shows. |
| `real_model` | string | virtual_model |  | yes | Model name sent to the backend. A family has none: the name the caller sends is used. |
| `context_length` | integer | `0` | 0 or more | yes | Context length in tokens that /v1/models shows for the route. 0 shows none. |
| `defaults` | map of any value |  |  | yes | Request parameters used when the caller does not send them. |
| `clamp` | map of any value |  |  | yes | Request parameters that replace what the caller sends. |
| `thinking_form` | string | `budget` | `budget`, `adaptive`; *checked* | yes | How enable_thinking: true is sent to an anthropic backend: as a number of tokens (thinking_budget), or adaptive for models that decide themselves how much they think and refuse a budget. |
| `auto_route` | block |  |  | yes | Picks one of two other routes by the content of the request. This route's other settings are then not used. |
| `system_prompt` | block |  |  | yes | Changes the system prompt. |
| `inject` | map of any value |  |  | yes | Merged into the request body, replacing what is there; for parameters that defaults and clamp do not cover. |
| `headers` | block |  |  | yes | Changes to the request headers, made after those of the backend. |
| `drop_empty_content` | boolean | from `backends[].drop_empty_content` |  | yes | Refuse a request with an empty message with 400. A tool call without text and a tool result without output are not empty. |
| `defenders` | block |  |  | yes | Overrides of the global defenders. |

## `routes[].auto_route`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `text` | string | *required* | a route | yes | Route for requests with text only. |
| `vision` | string | *required* | a route | yes | Route for requests with an image, a video or a document. |

## `routes[].system_prompt`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `prepend` | string |  |  | yes | Text put before the system prompt. |
| `append` | string |  |  | yes | Text put after the system prompt. |
| `replace` | string |  |  | yes | Text that replaces the system prompt. |

## `routes[].headers`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `add` | map of string |  |  | yes | Headers to set, by name. They replace a header of the same name, the one with api_key included. Accept-Encoding and headers that belong to one connection (Connection, Transfer-Encoding and so on) are ignored. **Secret.** |
| `remove` | list of string |  |  | yes | Names of headers to drop. |
| `rename` | map of string |  |  | yes | New names of headers, by their old one. A credential header is neither renamed nor the new name; Accept-Encoding and headers that belong to one connection cannot be the new name. |

## `routes[].defenders`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `loop_detection` | any |  |  | yes | Removed, and ignored. Use stream_loop_detection. |
| `zero_content_detection` | block |  |  | yes | Refuses a large request whose last user message is empty. |
| `stream_loop_detection` | block |  |  | yes | Ends a streamed answer that repeats itself. Each setting left out keeps its global value. |

## `routes[].defenders.zero_content_detection`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `enabled` | boolean | `false` |  | yes | Turn the check on. A zero_content_detection block without it turns the check off, on a route too. |
| `min_user_content_chars` | integer | from `defenders.zero_content_detection.min_user_content_chars` | 0 or more; 0 is unset | yes | A last user message with fewer bytes of text counts as empty. One with an image, a tool result or any other part never does. |
| `min_total_input_tokens` | integer | from `defenders.zero_content_detection.min_total_input_tokens` | 0 or more; 0 is unset | yes | Estimated size of all messages, in tokens, from which the request is refused. Tool calls and tool results count; images do not. |
| `action` | string | from `defenders.zero_content_detection.action` | `refuse_400`, `inject_minimal_response` | yes | What the caller gets: an error, or an empty answer in the format of the caller's API. Any other value turns the check off. |

## `routes[].defenders.stream_loop_detection`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `enabled` | boolean | from `defenders.stream_loop_detection.enabled` |  | yes | Turn stream loop detection on. |
| `channels` | block |  |  | yes | Settings per kind of text. Tool calls are never measured. |

## `routes[].defenders.stream_loop_detection.channels`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `reasoning` | block |  |  | yes | The model's reasoning (thinking) text. |
| `content` | block |  |  | yes | The text of the answer. |

## `routes[].defenders.stream_loop_detection.channels.reasoning`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `mode` | string | from `defenders.stream_loop_detection.channels.reasoning.mode` | `abort`, `shadow`, `off`; *checked* | yes | abort ends the stream and frees the backend, shadow only measures and logs, off does not measure. |
| `window_chars` | integer | from `defenders.stream_loop_detection.channels.reasoning.window_chars` | 1 to 32768; *checked* | yes | Characters per measured window. |
| `warmup_windows` | integer | from `defenders.stream_loop_detection.channels.reasoning.warmup_windows` | 0 or more; *checked* | yes | Windows at the start of a stream that are not measured. |
| `threshold` | number | from `defenders.stream_loop_detection.channels.reasoning.threshold` | 0 to 1 (not themselves); *checked* | yes | Compression ratio below which a window counts as repetitive. |
| `consecutive_windows` | integer | from `defenders.stream_loop_detection.channels.reasoning.consecutive_windows` | 1 or more; *checked* | yes | Repetitive windows in a row that trigger the detector. |
| `hard_threshold` | number | from `defenders.stream_loop_detection.channels.reasoning.hard_threshold` | 0 to 1 (not themselves); *checked* | yes | Compression ratio below which one window triggers the detector. |

## `routes[].defenders.stream_loop_detection.channels.content`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `mode` | string | from `defenders.stream_loop_detection.channels.content.mode` | `abort`, `shadow`, `off`; *checked* | yes | abort ends the stream and frees the backend, shadow only measures and logs, off does not measure. |
| `window_chars` | integer | from `defenders.stream_loop_detection.channels.content.window_chars` | 1 to 32768; *checked* | yes | Characters per measured window. |
| `warmup_windows` | integer | from `defenders.stream_loop_detection.channels.content.warmup_windows` | 0 or more; *checked* | yes | Windows at the start of a stream that are not measured. |
| `threshold` | number | from `defenders.stream_loop_detection.channels.content.threshold` | 0 to 1 (not themselves); *checked* | yes | Compression ratio below which a window counts as repetitive. |
| `consecutive_windows` | integer | from `defenders.stream_loop_detection.channels.content.consecutive_windows` | 1 or more; *checked* | yes | Repetitive windows in a row that trigger the detector. |
| `hard_threshold` | number | from `defenders.stream_loop_detection.channels.content.hard_threshold` | 0 to 1 (not themselves); *checked* | yes | Compression ratio below which one window triggers the detector. |

## `groups.*`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `strategy` | string | `sticky_least_loaded` | `sticky_least_loaded`, `least_loaded`, `round_robin`, `single` | yes | How a backend is picked: sticky_least_loaded keeps a session on one backend, least_loaded picks the least busy, round_robin takes turns, single uses one. Any other value counts as round_robin. |
| `affinity` | block |  |  | yes | What makes requests one session. Used by sticky_least_loaded. |
| `overload` | block |  |  | yes | When a session leaves a busy backend. Used by sticky_least_loaded. |
| `health_check` | block |  |  | yes | Regular requests that check whether a backend answers. |
| `metrics_scrape` | block |  |  | yes | Reads the backends' own metrics (vLLM, SGLang) to judge their load. |
| `monitoring` | block |  |  | yes | Overrides of load_balancing for this group, and alive checks. |
| `failover_on_status_codes` | list of integer |  | 100 to 599 | yes | Status codes, besides 5xx, after which sessions move to another backend. A caller's own error on their own login (forward_caller_authorization) moves none. |

## `groups.*.affinity`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `key` | string | `session` | `session`, `first_user_message`, `header:<NAME>`, `none` | yes | What identifies a session. session: the session and agent id that Claude Code sends, otherwise the first user message. first_user_message: always that. header:<NAME>: the value of a header. none: nothing. |
| `max_content_bytes` | integer | `0` | 0 or more | yes | Bytes of the first user message that are used. 0 is the whole message. |
| `ttl_seconds` | integer | `3600` | 0 or more; 0 is unset | yes | Seconds after its last request that a session is remembered. |
| `max_entries` | integer | `10000` | 0 or more; 0 is unset | yes | Most sessions remembered. |

## `groups.*.overload`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `max_concurrency` | integer | `0` | 0 or more | yes | Requests at the same time from which a backend counts as busy. 0 is no limit. |
| `kv_cache_pct` | number | `0` | 0 to 1 | yes | Share of its KV cache in use, from 0 to 1, from which a backend counts as busy. 0 turns it off. Needs metrics_scrape. |
| `stale_metrics_action` | string | `pin` | `pin`, `bail` | yes | Has no effect: metrics older than stale_threshold_seconds are never used. |

## `groups.*.health_check`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `enabled` | string | `true` | `true`, `false` | yes | Written as true or false. false turns the checks off. |
| `path` | string | `models` |  | yes | Path to request, resolved against base_url. |
| `interval_seconds` | integer | `10` | 0 or more; 0 is unset | yes | Seconds between checks. |
| `timeout_seconds` | integer | `5` | 0 or more; 0 is unset | yes | Timeout of a check in seconds. |
| `unhealthy_after` | integer | `3` | 0 or more; 0 is unset | yes | Failed checks in a row after which a backend is unhealthy. |

## `groups.*.metrics_scrape`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `enabled` | string | `false` | `true`, `false`, `auto` | yes | Written as true or false. auto is the same as true: when the metrics cannot be read, health checks are used and the metrics tried again. Any other value counts as false. |
| `interval_seconds` | integer | `5` | 0 or more; 0 is unset | yes | Seconds between reads. |
| `path` | string | `/metrics` |  | yes | Path of the metrics on the backend. |
| `stale_threshold_seconds` | integer | `30` | 0 or more; 0 is unset | yes | Seconds after which metrics that were read are no longer used. |

## `groups.*.monitoring`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `alive` | block |  |  | yes | Extra checks that a backend works. It is alive when any of the probes succeeds. |
| `metrics` | block |  |  | yes | Reading the backends' own metrics. |
| `flow_tracking` | block |  |  | yes | The time window in which failed requests and timeouts count against a backend when the least loaded one is chosen. |
| `recovery` | block |  |  | yes | How a failed backend comes back. |

## `groups.*.monitoring.alive`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `enabled` | string | `true` | `true`, `false` | yes | Written as true or false. false keeps the probes but does not run them. |
| `interval_seconds` | integer | `60` | 0 or more; 0 is unset | yes | Seconds between checks. |
| `unhealthy_after` | integer | from `groups.*.health_check.unhealthy_after` | 0 or more; 0 is unset | yes | Failed checks in a row after which a backend is unhealthy. |
| `probes` | list of blocks |  |  | yes | The checks to run. Without any, there are no alive checks. |

## `groups.*.monitoring.alive.probes[]`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `type` | string |  | `lightweight_chat`, `http_get` | yes | lightweight_chat asks for a one-token answer, http_get requests a page. A probe of another type never succeeds. |
| `path` | string | chat/completions for lightweight_chat, health for http_get |  | yes | Path of the probe, resolved against base_url. |
| `timeout_seconds` | integer | `5` | 0 to 10; 0 is unset | yes | Timeout in seconds, at most 10. |

## `groups.*.monitoring.metrics`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `startup_retries` | integer | from `load_balancing.metrics.startup_retries` | 0 or more; 0 is unset | yes | Attempts to read a backend's metrics, after a first one at startup that failed, before retry_interval_seconds counts. |
| `startup_backoff_seconds` | integer | from `load_balancing.metrics.startup_backoff_seconds` | 0 or more; 0 is unset | yes | Seconds between those attempts. |
| `retry_interval_seconds` | integer | from `load_balancing.metrics.retry_interval_seconds` | 0 or more; 0 is unset | yes | Seconds between the attempts after those, for as long as the metrics cannot be read. There are attempts only while health_check is on. |
| `scrape_timeout_seconds` | integer | from `load_balancing.metrics.scrape_timeout_seconds` | 0 or more; 0 is unset | yes | Timeout in seconds of those attempts and of the reads after one succeeds. |

## `groups.*.monitoring.flow_tracking`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `window_mode` | string | from `load_balancing.flow_tracking.window_mode` | `multiplier`, `fixed` | yes | Length of the window: multiplier for a multiple of the backend's timeout_seconds, fixed for window_fixed_seconds. Any other value counts as multiplier. |
| `window_multiplier` | number | from `load_balancing.flow_tracking.window_multiplier` | 0 or more; 0 is unset | yes | The window as a multiple of timeout_seconds, at most a year. |
| `window_fixed_seconds` | integer | from `load_balancing.flow_tracking.window_fixed_seconds` | 0 or more; 0 is unset | yes | The window in seconds, in the mode fixed. At most a year. |

## `groups.*.monitoring.recovery`

| Setting | Type | Default | Allowed | Reload | Meaning |
|---|---|---|---|---|---|
| `retry_delay_seconds` | integer | from `load_balancing.recovery.retry_delay_seconds` | 0 or more; 0 is unset | yes | Seconds before an unhealthy backend is tried again. |
| `ramp_up_seconds` | integer | from `load_balancing.recovery.ramp_up_seconds` | 0 or more; 0 is unset | yes | Seconds after its recovery in which a backend gets no new sessions while another one can take them. Used by sticky_least_loaded. |

## Settings that need a restart

They are read once at startup.

- `server.host`
- `server.port`
- `server.tls.cert`
- `server.tls.key`
- `server.min_tls_version`
- `server.transport.max_idle_conns`
- `server.transport.max_idle_conns_per_host`
- `server.transport.idle_conn_timeout`
- `telemetry.prometheus.enabled`
- `telemetry.prometheus.host`
- `telemetry.prometheus.port`
- `telemetry.prometheus.path`
- `telemetry.prometheus.allow_plaintext`
- `telemetry.prometheus.tls.cert`
- `telemetry.prometheus.tls.key`
- `journal.enabled`
- `journal.otlp_endpoint`

## Rules between settings

The proxy refuses a configuration that breaks one of these.

- At most one backend is the default.
- A name is used once, as a virtual_model or as an alias.
- A virtual_model has at most one *, at its end and after at least one character. Such a route has no alias, real_model or auto_route, and its examples belong to the family. Other routes have no examples, and an alias has no *.
- A route has backend or backend_group, not both. It may have neither only with auto_route.
- At most one of prepend, append and replace is set.
- With ports, id and base_url both contain {port}.
- max_response_line_mb is at most max_response_body_mb.
- hard_threshold is at most threshold, in the values a route ends up with.
- A backend with forward_caller_authorization is of type anthropic, has no api_key, and has an https:// base_url (http:// only for this machine). server.api_key is not set. No headers rule of the backend, or of a route that reaches it, touches a credential header, and affinity.key of its group is not one.
- The path of a probe is a path, such as /health or models, and names no scheme and no host.
- The gateway needs server.tls.cert and server.tls.key, or allow_plaintext. A program that embeds the proxy can supply the certificate itself.
- Metrics on an address that other machines can reach need tls.cert and tls.key, or allow_plaintext.

The hardened build adds:

- The gateway needs server.tls.cert and server.tls.key. A program that embeds the proxy can supply the certificate itself.
- Metrics on an address that other machines can reach need tls.cert and tls.key.
- An openai backend has an https:// base_url.

It warns when one of these is broken, and refuses the configuration in [strict mode](configuration.md#strict-mode):

- A backend id is used once. Routes and groups reach only the last backend with an id.
- The group of a backend, the backend_group of a route and the routes of auto_route exist, and those have no auto_route of their own.
