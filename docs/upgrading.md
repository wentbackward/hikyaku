# Upgrading

What changes for a configuration that already loads. Every old configuration
still loads.

## After v0.5.13

- **TLS 1.3 is now the minimum in the default build too.** `server.min_tls_version`
  was enforced by the hardened build only. A client or an `https://` backend that
  speaks TLS 1.2 at most no longer connects: set `server.min_tls_version: "1.2"`.
  It applies to the gateway, the metrics listener and all backends, and needs a
  restart. For programs that embed the proxy: `ClientTLSConfig` never returns nil
  any more.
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
  `base_url` with a path scraping starts at once, not after the first retry.
- **New warnings, which will become errors.** A backend `id` that is used more than
  once, and the name of a group or route that does not exist, are named in the log
  at the start. A later version will refuse them. `CONFIG_STRICT=true` does so now
  ([strict mode](configuration.md#strict-mode)).
