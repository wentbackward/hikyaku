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
