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
