//go:build !hardened

package main

import (
	"crypto/tls"
	"log"

	"github.com/wentbackward/hikyaku/internal/config"
)

// logSecurityPosture prints a short posture line for inspect builds. Inspect
// builds prioritize observability over confidentiality (capture, full-content
// logging, http backends all permitted), so this is informational only. The
// hardened build logs its minimum TLS version in its own posture lines.
func logSecurityPosture(cfg *config.Config) {
	tlsState := "plaintext-allowed"
	if cfg.Server.TLS.Cert != "" && cfg.Server.TLS.Key != "" {
		tlsState = "TLS configured"
	}
	log.Printf("[hikyaku] security posture: INSPECT build (observability features available; %s)", tlsState)
	log.Printf("[hikyaku] minimum %s, for clients and https backends (server.min_tls_version)", tls.VersionName(cfg.MinTLS()))
}
